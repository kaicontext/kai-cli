package main

import (
	"context"
	"errors"
	"strconv"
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

// rcBatchRequests runs the draft's batches against a provider that fails
// every call and returns the request texts, in the order they were sent.
func rcBatchRequests(t *testing.T, ctx context.Context, draft string, extra []rcSource) []string {
	t.Helper()
	var mu sync.Mutex
	var texts []string
	p := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		mu.Lock()
		texts = append(texts, rcRequestText(req))
		mu.Unlock()
		return provider.Response{}, errors.New("not answered")
	}}
	_, _ = rcChallengeBatchesRaw(ctx, p, "test", draft, rcCDSources, extra, nil, nil)
	return texts
}

var rcABExtra = []rcSource{
	rcRowSource("+++ b/a.go\n+chunk for a"),
	rcRowSource("+++ b/b.go\n+chunk for b"),
}

// With KAI_REVIEW_FACTCHECK_WARM=off each batch gets only its own evidence,
// as before the warm-up.
func TestFactcheckWarmOffKeepsPerBatchEvidence(t *testing.T) {
	defer func(n int, w bool) { rcChallengeBatchSize, rcFactcheckWarm = n, w }(rcChallengeBatchSize, rcFactcheckWarm)
	rcChallengeBatchSize, rcFactcheckWarm = 1, false
	texts := rcBatchRequests(t, context.Background(), rcTestReview("a.go:1 — the first defect", "b.go:1 — the second defect"), rcABExtra)
	if len(texts) != 2 {
		t.Fatalf("requests = %d, want one per batch", len(texts))
	}
	for _, text := range texts {
		if strings.Contains(text, "chunk for a") == strings.Contains(text, "chunk for b") {
			t.Fatalf("want exactly the batch's own chunk:\n%s", text)
		}
	}
}

// One-allegation retries send the same evidence as the calls before them, so
// they reuse it from the cache: in batches, and after a single failed call.
func TestRetriedSinglesReuseTheSharedEvidence(t *testing.T) {
	defer func(n int) { rcChallengeBatchSize = n }(rcChallengeBatchSize)
	for _, size := range []int{2, 5} {
		rcChallengeBatchSize = size
		draft := rcTestReview("a.go:1 — defect a1", "a.go:2 — defect a2", "b.go:1 — defect b1", "b.go:2 — defect b2")
		texts := rcBatchRequests(t, context.Background(), draft, rcABExtra)
		singles := 0
		// Up to the prose's end: a sub-draft rejoins it with its own spacing.
		prefix := strings.TrimSpace(texts[0][:strings.Index(texts[0], rcReviewDataMarker)])
		for _, text := range texts {
			i := strings.Index(text, rcReviewDataMarker)
			if strings.TrimSpace(text[:i]) != prefix {
				t.Fatalf("size %d: a call's evidence differs from the first call's:\n%s", size, text)
			}
			// The prompt repeats each allegation, so count distinct ones.
			named := 0
			for _, d := range []string{"defect a1", "defect a2", "defect b1", "defect b2"} {
				if strings.Contains(text[i:], d) {
					named++
				}
			}
			if named == 1 {
				singles++
			}
		}
		if singles != 4 || !strings.Contains(prefix, "chunk for a") || !strings.Contains(prefix, "chunk for b") {
			t.Fatalf("size %d: singles = %d, want 4 carrying both files' chunks", size, singles)
		}
	}
}

// The warm-up is skipped when the review's deadline cannot fit the extra
// round it may add, and when there is nothing to warm for.
// A call takes up to 3 minutes, 5 with repository lookups; 2 batches need two
// rounds and 6 need three.
func TestWarmBatchesRespectsTheDeadline(t *testing.T) {
	plain, grounded := context.Background(), rcWithRepo(context.Background(), &rcRepo{})
	for _, c := range []struct {
		base context.Context
		n    int
		left time.Duration
		want bool
	}{
		{plain, 1, time.Hour, false},
		{plain, 2, 7 * time.Minute, true},
		{plain, 2, 5 * time.Minute, false},
		{plain, 6, 10 * time.Minute, true},
		{plain, 6, 8 * time.Minute, false},
		{grounded, 2, 11 * time.Minute, true},
		{grounded, 2, 9 * time.Minute, false},
		{grounded, 6, 16 * time.Minute, true},
		{grounded, 6, 14 * time.Minute, false},
	} {
		ctx, cancel := context.WithTimeout(c.base, c.left)
		if got := rcWarmBatches(ctx, c.n); got != c.want {
			t.Errorf("repo=%v n=%d left=%v: warm = %v, want %v", rcRepoFrom(c.base) != nil, c.n, c.left, got, c.want)
		}
		cancel()
	}
	if !rcWarmBatches(context.Background(), 2) {
		t.Error("no deadline: want warm")
	}
}

// The kill switch is read from KAI_REVIEW_FACTCHECK_WARM; only "off" turns
// the warm-up off.
func TestFactcheckWarmEnv(t *testing.T) {
	for v, want := range map[string]bool{"": true, "on": true, "off": false, " OFF ": false} {
		t.Setenv("KAI_REVIEW_FACTCHECK_WARM", v)
		if got := rcFactcheckWarmFromEnv(); got != want {
			t.Errorf("KAI_REVIEW_FACTCHECK_WARM=%q: warm = %v, want %v", v, got, want)
		}
	}
}

// After the warm batch, the rest run rcChallengeBatchParallel at a time.
func TestBatchesAfterTheWarmOneRunSideBySide(t *testing.T) {
	defer func(n int) { rcChallengeBatchSize = n }(rcChallengeBatchSize)
	rcChallengeBatchSize = 1
	var mu sync.Mutex
	running, peak := 0, 0
	full := make(chan struct{})
	p := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		if strings.Contains(rcRequestText(req), "defect 1") {
			return provider.Response{}, errors.New("not answered")
		}
		mu.Lock()
		running++
		if running > peak {
			peak = running
		}
		if running == rcChallengeBatchParallel {
			close(full)
		}
		mu.Unlock()
		// Each call holds its slot until every slot is taken, so a narrower
		// fan-out never reaches the peak and the test fails on the timeout.
		select {
		case <-full:
		case <-time.After(2 * time.Second):
		}
		mu.Lock()
		running--
		mu.Unlock()
		return provider.Response{}, errors.New("not answered")
	}}
	var issues []string
	for i := 1; i <= 1+rcChallengeBatchParallel; i++ {
		issues = append(issues, "a.go:"+strconv.Itoa(i)+" — defect "+strconv.Itoa(i))
	}
	_, _ = rcChallengeBatchesRaw(context.Background(), p, "test", rcTestReview(issues...), rcCDSources, nil, nil, nil)
	if peak != rcChallengeBatchParallel {
		t.Fatalf("peak concurrency after the warm batch = %d, want %d", peak, rcChallengeBatchParallel)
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
