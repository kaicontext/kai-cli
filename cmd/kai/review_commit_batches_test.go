package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaicontext/kai-engine/provider"
)

// The first batch runs alone, so the evidence every batch shares is in the
// provider's prompt cache before the others are sent; the verdicts are the
// same as when the batches ran together.
func TestFirstBatchFinishesBeforeTheOthersStart(t *testing.T) {
	defer func(n int) { rcChallengeBatchSize = n }(rcChallengeBatchSize)
	rcChallengeBatchSize = 1
	var mu sync.Mutex
	var events []string
	p := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		which := "other"
		if strings.Contains(rcRequestText(req), "- "+rcFalseCDIssue+"\n") {
			which = "first"
		}
		mu.Lock()
		events = append(events, "start "+which)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		events = append(events, "end "+which)
		mu.Unlock()
		return rcSubmit(t, rcAnswerFor(req)), nil
	}}
	got, err := rcChallengeReview(context.Background(), p, "test", rcTestReview(rcCDIssues...), rcCDSources, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 4 || events[0] != "start first" || events[1] != "end first" {
		t.Fatalf("events = %v, want the first batch to finish before any other starts", events)
	}
	statuses := map[string]string{}
	for _, a := range got.Allegations {
		statuses[a.Issue] = a.Status
	}
	if statuses[rcFalseCDIssue] != rcStatusRefuted || statuses[rcEscapeIssue] != rcStatusSupported {
		t.Fatalf("verdicts changed: %+v", statuses)
	}
}

// Batches about different files get the same evidence, extras included, so
// their prompts agree byte for byte up to the batch's own allegations.
func TestBatchesShareOneEvidencePrefix(t *testing.T) {
	defer func(n int) { rcChallengeBatchSize = n }(rcChallengeBatchSize)
	rcChallengeBatchSize = 1
	extra := []rcSource{
		rcRowSource("+++ b/a.go\n+chunk for a"),
		rcRowSource("+++ b/c.go\n+chunk nobody names"),
		rcRowSource("+++ b/b.go\n+chunk for b"),
	}
	var mu sync.Mutex
	var reqs []provider.Request
	p := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		mu.Lock()
		reqs = append(reqs, req)
		mu.Unlock()
		return provider.Response{}, errors.New("not answered")
	}}
	draft := rcTestReview("a.go:1 — the first defect", "b.go:1 — the second defect")
	_, _ = rcChallengeBatchesRaw(context.Background(), p, "test", draft, rcCDSources, extra, nil, nil)
	// A failed one-allegation batch is not re-checked and a plain error is not
	// backed off, so each batch sends exactly one request.
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want one per batch", len(reqs))
	}
	var prefixes []string
	for _, req := range reqs {
		text := rcRequestText(req)
		i := strings.Index(text, rcReviewDataMarker)
		if i < 0 {
			t.Fatalf("no coda in the request: %s", text)
		}
		prefixes = append(prefixes, text[:i])
	}
	if prefixes[0] != prefixes[1] || reqs[0].System != reqs[1].System {
		t.Fatalf("the batches' prompts diverge before their allegations:\n%s\n---\n%s", prefixes[0], prefixes[1])
	}
	if !strings.Contains(prefixes[0], "chunk for a") || !strings.Contains(prefixes[0], "chunk for b") || strings.Contains(prefixes[0], "chunk nobody names") {
		t.Fatalf("shared evidence should carry every named file's chunk and no other:\n%s", prefixes[0])
	}
}

// When the named files' extras do not all fit, nothing is shared and each
// batch selects its own, as before.
func TestSharedEvidenceFallsBackWhenItDoesNotFit(t *testing.T) {
	big := rcRowSource("+++ b/b.go\n" + strings.Repeat("x", rcEvidenceLimit*3/4))
	small := rcRowSource("+++ b/a.go\n+chunk for a")
	issues := []string{"a.go:1 — the first defect", "b.go:1 — the second defect"}
	for _, extra := range [][]rcSource{{small, big}, {big, small}} {
		base, rest := rcSharedEvidence(rcCDSources, extra, issues)
		if len(base) != len(rcCDSources) || len(rest) != 2 {
			t.Fatalf("base %d, rest %d: want the inputs back unchanged", len(base), len(rest))
		}
	}
	base, rest := rcSharedEvidence(rcCDSources, []rcSource{small}, issues)
	if len(base) != len(rcCDSources)+1 || rest != nil {
		t.Fatalf("base %d, rest %v: want the fitting extra folded into the shared evidence", len(base), rest)
	}
}
