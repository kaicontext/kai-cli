package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
			if !strings.Contains(feedback, "A missing check is no reason to change a verdict you already gave.") {
				t.Errorf("feedback does not say to keep the verdicts already given:\n%s", feedback)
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

// rcReviewWithCorrection checks a draft of rcCDIssues and rcTestDecision with a
// model that answers first, and then second when asked for a correction.
func rcReviewWithCorrection(t *testing.T, first, second rcChallengeAnswer) *rcChallengeResult {
	t.Helper()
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
	return result
}

// rcAnswerWithDecision refutes the first issue and supports the second and the
// decision, all on valid evidence.
func rcAnswerWithDecision() rcChallengeAnswer {
	answer := rcCDChecks()
	answer.Decisions = []rcDecisionCheck{{Decision: rcTestDecision, Verdict: "supported", Reason: "the diff prefixes cd", Evidence: []rcCheckEvidence{{Source: 1, LineStart: 1, LineEnd: 1}}}}
	return answer
}

// A correction settles the item it was asked about and nothing else. Whatever
// it does to a valid verdict, the confirmed defect and the decision stay
// published as the first answer gave them.
func TestCorrectionChangesOnlyWhatWasSentBack(t *testing.T) {
	invalidCitation := []rcCheckEvidence{{Source: 1, LineStart: 1, LineEnd: 99}}
	for _, sentBack := range []struct {
		name   string
		break_ func(*rcChallengeAnswer)
	}{
		{"missing check", func(first *rcChallengeAnswer) { first.Checks = first.Checks[1:] }},
		{"invalid citation", func(first *rcChallengeAnswer) { first.Checks[0].Evidence = invalidCitation }},
		{"contradicted refutation", func(first *rcChallengeAnswer) { first.Checks[0].Reason = "This is a defect." }},
	} {
		for _, correction := range []struct {
			name   string
			change func(*rcChallengeAnswer)
		}{
			{"refutes the rest", func(second *rcChallengeAnswer) {
				second.Checks[1].Verdict, second.Decisions[0].Verdict = "refuted", "refuted"
			}},
			{"leaves the rest unverified", func(second *rcChallengeAnswer) {
				second.Checks[1].Verdict, second.Decisions[0].Verdict = "unverified", "unverified"
			}},
			{"cites nothing real for the rest", func(second *rcChallengeAnswer) {
				second.Checks[1].Evidence, second.Decisions[0].Evidence = invalidCitation, invalidCitation
			}},
			{"omits the rest", func(second *rcChallengeAnswer) {
				second.Checks, second.Decisions = second.Checks[:1], nil
			}},
		} {
			t.Run(sentBack.name+", correction "+correction.name, func(t *testing.T) {
				first, second := rcAnswerWithDecision(), rcAnswerWithDecision()
				sentBack.break_(&first)
				second.Checks[0].Reason = "corrected"
				correction.change(&second)
				result := rcReviewWithCorrection(t, first, second)
				if corrected := result.Allegations[0]; corrected.Status != rcStatusRefuted || corrected.Reason != "corrected" {
					t.Errorf("the item sent back was not corrected: %+v", corrected)
				}
				if kept := result.Allegations[1]; kept.Status != rcStatusSupported || !strings.Contains(findingsSection(result.Review), "### "+rcEscapeIssue) {
					t.Errorf("a confirmed defect was lost: %+v\n%s", kept, result.Review)
				}
				if kept := result.Decisions[0]; kept.Status != rcStatusSupported || !strings.Contains(result.Review, "## Decisions (need your call)\n- "+rcTestDecision) {
					t.Errorf("a confirmed decision was lost: %+v\n%s", kept, result.Review)
				}
			})
		}
	}
}

// "Duplicate of issue N" only says that issue N carries the defect, so an issue
// and its duplicate are settled by the same answer: with one verdict from each,
// both could be refuted and the defect lost.
func TestCorrectionSettlesDuplicatesTogether(t *testing.T) {
	supported := rcAllegationResult{Status: rcStatusSupported, Reason: "the sources show it"}
	refuted := rcAllegationResult{Status: rcStatusRefuted, Reason: "the trigger is hypothetical"}
	missing := rcAllegationResult{Status: rcStatusUnresolved, unassessed: true}
	badlyCited := rcAllegationResult{Status: rcStatusUnresolved, Reason: "citation 1 could not be resolved", invalidCitation: true}
	duplicateOf := func(number int) rcAllegationResult {
		return rcAllegationResult{Status: rcStatusRefuted, Reason: fmt.Sprintf("Duplicate of issue %d: the same missing check.", number)}
	}
	for _, tc := range []struct {
		name            string
		first, second   []rcAllegationResult
		wantFromSecond  []bool
		wantPublishable int // the issue that must carry the defect, from 1
	}{
		{
			name:  "the correction swaps an issue and its duplicate",
			first: []rcAllegationResult{badlyCited, duplicateOf(1)}, second: []rcAllegationResult{duplicateOf(2), supported},
			wantFromSecond: []bool{true, true}, wantPublishable: 2,
		},
		{
			name:  "the correction refutes the issue but not its duplicate",
			first: []rcAllegationResult{missing, duplicateOf(1)}, second: []rcAllegationResult{refuted, supported},
			wantFromSecond: []bool{true, true}, wantPublishable: 2,
		},
		{
			name:  "a chain of duplicates, against the order of the issues",
			first: []rcAllegationResult{duplicateOf(2), duplicateOf(3), missing}, second: []rcAllegationResult{supported, refuted, refuted},
			wantFromSecond: []bool{true, true, true}, wantPublishable: 1,
		},
		{
			name:  "the correction moves the defect to an issue refuted at first",
			first: []rcAllegationResult{missing, refuted}, second: []rcAllegationResult{duplicateOf(2), supported},
			wantFromSecond: []bool{true, true}, wantPublishable: 2,
		},
		{
			name:  "a confirmed defect is not reopened by its duplicate",
			first: []rcAllegationResult{missing, supported}, second: []rcAllegationResult{duplicateOf(2), refuted},
			wantFromSecond: []bool{true, false}, wantPublishable: 2,
		},
		{
			name:  "a duplicate of an issue that was not sent back",
			first: []rcAllegationResult{missing, supported, duplicateOf(2)}, second: []rcAllegationResult{refuted, supported, supported},
			wantFromSecond: []bool{true, false, false}, wantPublishable: 2,
		},
		{
			name:  "a refutation that was not sent back, now called a repeat of an unchecked issue",
			first: []rcAllegationResult{missing, refuted, refuted}, second: []rcAllegationResult{supported, duplicateOf(3), missing},
			wantFromSecond: []bool{true, false, false}, wantPublishable: 1,
		},
		{
			name:  "a confirmed issue whose reason names an unchecked one",
			first: []rcAllegationResult{missing, refuted}, second: []rcAllegationResult{{Status: rcStatusSupported, Reason: duplicateOf(2).Reason}, missing},
			wantFromSecond: []bool{true, false}, wantPublishable: 1,
		},
		{
			name:  "a repeat of an issue the correction also refuted",
			first: []rcAllegationResult{missing, refuted, supported}, second: []rcAllegationResult{duplicateOf(2), refuted, supported},
			wantFromSecond: []bool{true, true, false}, wantPublishable: 3,
		},
		{
			name:  "the correction confirms the issue and leaves out its duplicate",
			first: []rcAllegationResult{missing, duplicateOf(1)}, second: []rcAllegationResult{supported, missing},
			wantFromSecond: []bool{true, false}, wantPublishable: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := &rcChallengeResult{Allegations: tc.first, match: finding.MatchPartial, proposed: 3}
			corrected := &rcChallengeResult{Allegations: tc.second, match: finding.MatchPartial, proposed: 3}
			result := rcApplyCorrection(original, corrected, nil)
			for i, got := range result.Allegations {
				want := tc.first[i]
				if tc.wantFromSecond[i] {
					want = tc.second[i]
				}
				if got.Status != want.Status || got.Reason != want.Reason {
					t.Errorf("issue %d is %s (%s), want %s (%s)", i+1, got.Status, got.Reason, want.Status, want.Reason)
				}
			}
			if got := result.Allegations[tc.wantPublishable-1].Status; got != rcStatusSupported {
				t.Errorf("the defect was lost: issue %d is %s", tc.wantPublishable, got)
			}
		})
	}
}

// A correction cannot clear an issue as a repeat of one it did not check. The
// issue stays listed as open, which also caps the readiness, unless the first
// answer confirmed the issue it repeats.
func TestCorrectionKeepsRepeatsOfUncheckedIssuesOpen(t *testing.T) {
	checks := rcCDChecks().Checks
	refutedAs := func(check rcIssueCheck, reason string) rcIssueCheck {
		check.Verdict, check.Reason = "refuted", reason
		return check
	}
	for _, tc := range []struct {
		name          string
		firstOnIssue2 rcIssueCheck
		wantStatus    string
		wantReadiness finding.Readiness
	}{
		{"issue 2 was refuted as a repeat of issue 1", refutedAs(checks[1], "Duplicate of issue 1: the same quoting."), rcStatusUnresolved, 4},
		{"issue 2 was refuted for its own reason", refutedAs(checks[1], "The caller only passes literal paths."), rcStatusUnresolved, 4},
		{"issue 2 was confirmed", checks[1], rcStatusRefuted, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := rcAnswerWithDecision(), rcAnswerWithDecision()
			for _, answer := range []*rcChallengeAnswer{&first, &second} {
				answer.IntentMatch, answer.MergeReady = "verified", 5
				answer.Decisions[0].Verdict = "refuted" // an open decision would cap the readiness too
			}
			first.Checks = []rcIssueCheck{tc.firstOnIssue2}
			second.Checks = []rcIssueCheck{refutedAs(checks[0], "Duplicate of issue 2: the same quoting.")}

			result := rcReviewWithCorrection(t, first, second)
			if repeat := result.Allegations[0]; repeat.Status != tc.wantStatus {
				t.Errorf("the repeat is %s (%s), want %s", repeat.Status, repeat.Reason, tc.wantStatus)
			}
			listedOpen := strings.Contains(couldNotVerifySection(result.Review), rcCDIssues[0])
			if wantOpen := tc.wantStatus == rcStatusUnresolved; listedOpen != wantOpen {
				t.Errorf("listed as open = %v, want %v:\n%s", listedOpen, wantOpen, result.Review)
			}
			if _, _, _, _, readiness, _ := rcParseReviewOutput(result.Review); readiness != tc.wantReadiness {
				t.Errorf("readiness = %d, want %d", readiness, tc.wantReadiness)
			}
		})
	}
}

// A decision with an invalid citation is sent back like an allegation, and the
// correction's verdict on it counts.
func TestCorrectionSettlesADecisionSentBack(t *testing.T) {
	first := rcAnswerWithDecision()
	first.Decisions[0].Evidence = []rcCheckEvidence{{Source: 1, LineStart: 1, LineEnd: 99}}
	result := rcReviewWithCorrection(t, first, rcAnswerWithDecision())
	if decision := result.Decisions[0]; decision.Status != rcStatusSupported {
		t.Fatalf("the decision sent back was not corrected: %+v", decision)
	}
}

// The review built from both answers says what either one covered, and is no
// more favourable than either, whichever of them that is.
func TestCorrectionCombinesCoverageAndVerdict(t *testing.T) {
	favourable, unfavourable := rcAnswerWithDecision(), rcAnswerWithDecision()
	favourable.IntentMatch, favourable.MergeReady = "verified", 3
	favourable.Scope, favourable.Limitations = []string{"both sources", "the diff"}, nil
	unfavourable.IntentMatch, unfavourable.MergeReady = "diverges", 2
	unfavourable.Scope, unfavourable.Limitations = []string{"both sources"}, []string{"did not open the PTY backend"}

	for _, tc := range []struct {
		name          string
		first, second rcChallengeAnswer
	}{
		{"first answer less favourable", unfavourable, favourable},
		{"correction less favourable", favourable, unfavourable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.first.Checks = tc.first.Checks[1:]
			result := rcReviewWithCorrection(t, tc.first, tc.second)
			if result.match != finding.MatchDiverges || result.proposed != 2 {
				t.Errorf("intent %s, readiness %d; want diverges, 2", result.match, result.proposed)
			}
			for _, want := range []string{"## Scope\n- both sources\n- the diff\n\n", "## Limitations\n- did not open the PTY backend\n"} {
				if !strings.Contains(result.Review, want) {
					t.Errorf("the review does not say %q:\n%s", want, result.Review)
				}
			}
		})
	}
}

// An answer without checks has nothing behind its intent and readiness, so they
// count only when the other answer has no checks either. What it says it did
// not cover is still reported.
func TestCorrectionIgnoresTheVerdictOfAnAnswerWithoutChecks(t *testing.T) {
	const limitation = "did not open the PTY backend"
	answerWith := func(checkCount int, match string, readiness int) rcChallengeAnswer {
		answer := rcAnswerWithDecision()
		answer.Checks = answer.Checks[:checkCount]
		answer.IntentMatch, answer.MergeReady = match, readiness
		if checkCount == 0 {
			answer.Limitations = []string{limitation}
		}
		return answer
	}
	for _, tc := range []struct {
		name          string
		first, second rcChallengeAnswer
		wantMatch     finding.Match
		wantReadiness finding.Readiness
	}{
		{"no checks, then all", answerWith(0, "diverges", 1), answerWith(2, "partial", 3), finding.MatchPartial, 3},
		{"one check, then none", answerWith(1, "partial", 3), answerWith(0, "diverges", 1), finding.MatchPartial, 3},
		{"no checks twice, the first less favourable", answerWith(0, "diverges", 1), answerWith(0, "partial", 3), finding.MatchDiverges, 1},
		{"no checks twice, the second less favourable", answerWith(0, "partial", 3), answerWith(0, "diverges", 1), finding.MatchDiverges, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := rcReviewWithCorrection(t, tc.first, tc.second)
			if result.match != tc.wantMatch || result.proposed != tc.wantReadiness {
				t.Errorf("intent %s, readiness %d; want %s, %d", result.match, result.proposed, tc.wantMatch, tc.wantReadiness)
			}
			if !strings.Contains(result.Review, "## Limitations\n- "+limitation+"\n") {
				t.Errorf("the review does not say what the answer without checks left uncovered:\n%s", result.Review)
			}
		})
	}
}
