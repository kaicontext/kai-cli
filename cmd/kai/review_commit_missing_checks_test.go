package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/kaicontext/kai-engine/finding"
	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"
)

// rcChecksBounds reads the bounds a submit_review schema, as serialized for the
// provider, puts on the number of checks.
func rcChecksBounds(t *testing.T, request provider.Request) (minItems, maxItems int) {
	t.Helper()
	for _, tool := range request.Tools {
		if tool.Name != "submit_review" {
			continue
		}
		encoded, err := json.Marshal(tool.Parameters["checks"])
		if err != nil {
			t.Fatal(err)
		}
		bounds := struct{ MinItems, MaxItems *int }{}
		if err := json.Unmarshal(encoded, &bounds); err != nil {
			t.Fatal(err)
		}
		if bounds.MinItems == nil || bounds.MaxItems == nil {
			t.Fatalf("checks has no bounds: %s", encoded)
		}
		return *bounds.MinItems, *bounds.MaxItems
	}
	t.Fatal("submit_review was not offered")
	return 0, 0
}

// An answer that skips allegations, even all of them, is sent back once for the
// checks it left out. The verdicts it did give survive whatever comes back, and
// only an allegation still without a check stays unresolved.
func TestMissingChecksAreRequestedOnce(t *testing.T) {
	const refuted, supported, unresolved = rcStatusRefuted, rcStatusSupported, rcStatusUnresolved
	allChecks := rcCDChecks().Checks
	for _, tc := range []struct {
		name          string
		first, second []rcIssueCheck
		secondErr     error
		wantMissing   []string
		wantStatuses  [2]string
	}{
		{name: "no checks, then all", first: []rcIssueCheck{}, second: allChecks, wantMissing: rcCDIssues, wantStatuses: [2]string{refuted, supported}},
		{name: "one missing, then all", first: allChecks[:1], second: allChecks, wantMissing: rcCDIssues[1:], wantStatuses: [2]string{refuted, supported}},
		{name: "one missing, then only that one", first: allChecks[:1], second: allChecks[1:], wantMissing: rcCDIssues[1:], wantStatuses: [2]string{refuted, supported}},
		{name: "one missing, then none", first: allChecks[1:], second: []rcIssueCheck{}, wantMissing: rcCDIssues[:1], wantStatuses: [2]string{unresolved, supported}},
		{name: "no checks, twice", first: []rcIssueCheck{}, second: []rcIssueCheck{}, wantMissing: rcCDIssues, wantStatuses: [2]string{unresolved, unresolved}},
		{name: "correction fails", first: allChecks[1:], secondErr: errors.New("provider down"), wantMissing: rcCDIssues[:1], wantStatuses: [2]string{unresolved, supported}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests []provider.Request
			challenger := rcChallengeProvider{send: func(_ context.Context, request provider.Request) (provider.Response, error) {
				requests = append(requests, request)
				answer := rcCDChecks()
				answer.Checks = tc.first
				if len(requests) > 1 {
					if tc.secondErr != nil {
						return provider.Response{}, tc.secondErr
					}
					answer.Checks = tc.second
				}
				return rcSubmit(t, answer), nil
			}}
			result, err := rcChallengeReview(context.Background(), challenger, "test", rcTestReview(rcCDIssues...), rcCDSources, nil)
			if err != nil {
				t.Fatalf("a missing check withheld the review: %v", err)
			}
			if len(requests) != 2 {
				t.Fatalf("made %d calls, want the check and one correction", len(requests))
			}
			for i, request := range requests {
				if minItems, maxItems := rcChecksBounds(t, request); minItems != len(rcCDIssues) || maxItems != len(rcCDIssues) {
					t.Errorf("call %d asked for %d to %d checks, want exactly %d", i+1, minItems, maxItems, len(rcCDIssues))
				}
			}
			correctionMessages := requests[1].Messages
			feedback := correctionMessages[len(correctionMessages)-1].Parts[0].(message.ToolResult).Content
			if got := strings.Count(feedback, "challenge check missing"); got != len(tc.wantMissing) {
				t.Errorf("feedback names %d missing checks, want %d:\n%s", got, len(tc.wantMissing), feedback)
			}
			for _, issue := range tc.wantMissing {
				if !strings.Contains(feedback, issue) {
					t.Errorf("feedback does not name the missing issue %q:\n%s", issue, feedback)
				}
			}
			for i, want := range tc.wantStatuses {
				allegation := result.Allegations[i]
				if allegation.ID != i+1 || allegation.Issue != rcCDIssues[i] || allegation.Status != want {
					t.Errorf("allegation %d = %+v, want issue %q %s", i+1, allegation, rcCDIssues[i], want)
				}
			}
			published := strings.Contains(findingsSection(result.Review), "### "+rcEscapeIssue)
			if wantPublished := tc.wantStatuses[1] == supported; published != wantPublished {
				t.Errorf("supported finding published = %v, want %v:\n%s", published, wantPublished, result.Review)
			}
		})
	}
}

// Each batch asks for as many checks as it holds issues, not as many as the
// draft does.
func TestChecksBoundsFollowTheBatch(t *testing.T) {
	defer func(size int) { rcChallengeBatchSize = size }(rcChallengeBatchSize)
	rcChallengeBatchSize = 1
	var mu sync.Mutex // batches are checked side by side
	var requests []provider.Request
	challenger := rcChallengeProvider{send: func(_ context.Context, request provider.Request) (provider.Response, error) {
		mu.Lock()
		requests = append(requests, request)
		mu.Unlock()
		return rcSubmit(t, rcAnswerFor(request)), nil
	}}
	if _, err := rcChallengeReview(context.Background(), challenger, "test", rcTestReview(rcCDIssues...), rcCDSources, nil); err != nil {
		t.Fatal(err)
	}
	if len(requests) != len(rcCDIssues) {
		t.Fatalf("made %d calls, want one per batch (%d)", len(requests), len(rcCDIssues))
	}
	for _, request := range requests {
		if minItems, maxItems := rcChecksBounds(t, request); minItems != 1 || maxItems != 1 {
			t.Errorf("a batch of one issue asked for %d to %d checks", minItems, maxItems)
		}
	}
}

// A correction that sends only the missing check omits the decisions too. Their
// verdicts are kept, and the review is no more favourable than either answer.
func TestCorrectionKeepsOmittedDecisionVerdicts(t *testing.T) {
	first := rcCDChecks()
	first.Checks = first.Checks[:1]
	first.IntentMatch, first.MergeReady = "diverges", 2
	first.Decisions = []rcDecisionCheck{{Decision: rcTestDecision, Verdict: "supported", Reason: "the diff prefixes cd", Evidence: []rcCheckEvidence{{Source: 1, LineStart: 1, LineEnd: 1}}}}
	second := rcCDChecks()
	second.Checks = second.Checks[1:]
	second.IntentMatch, second.MergeReady = "verified", 5

	calls := 0
	challenger := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		calls++
		if calls == 1 {
			return rcSubmit(t, first), nil
		}
		return rcSubmit(t, second), nil
	}}
	draft := rcSubDraft("Review within the supplied scope.", rcCDIssues, []string{rcTestDecision})
	result, err := rcChallengeReview(context.Background(), challenger, "test", draft, rcCDSources, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("made %d calls, want the check and one correction", calls)
	}
	if len(result.Decisions) != 1 || result.Decisions[0].Status != rcStatusSupported {
		t.Fatalf("the decision's verdict was lost: %+v", result.Decisions)
	}
	if result.match != finding.MatchDiverges || result.proposed != 2 {
		t.Errorf("intent %s, readiness %d; want the less favourable diverges, 2", result.match, result.proposed)
	}
	if !strings.Contains(result.Review, "## Decisions (need your call)\n- "+rcTestDecision) || !strings.Contains(findingsSection(result.Review), "### "+rcEscapeIssue) {
		t.Errorf("the review does not hold both answers' verdicts:\n%s", result.Review)
	}
}
