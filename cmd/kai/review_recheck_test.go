package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/kaicontext/kai-engine/provider"
)

func TestSaveCheckInputIsOffByDefault(t *testing.T) {
	t.Setenv("KAI_REVIEW_SAVE_CHECK_INPUT", "")
	if rcSaveCheckInputOn() {
		t.Fatal("check input saved with the setting unset")
	}
	t.Setenv("KAI_REVIEW_SAVE_CHECK_INPUT", "1")
	if !rcSaveCheckInputOn() {
		t.Fatal("check input not saved with KAI_REVIEW_SAVE_CHECK_INPUT=1")
	}
}

// A saved input survives the bundle's JSON, and a recheck sends the check the
// same draft and evidence on the saved model and effort, reports each run's
// verdicts beside the original, and counts an allegation whose verdict changed
// between runs as one flip.
func TestRecheckRunsTheSavedInputAndCountsFlips(t *testing.T) {
	defer func(p *rcReviewProfile) { rcActiveProfile = p }(rcActiveProfile)
	draft := rcTestReview(rcCDIssues...)
	in := rcNewCheckInput(context.Background(), "check-model", draft, rcCDSources, nil, false, nil)
	in.Effort = "medium"
	saved := &rcChallengeResult{
		Allegations: []rcAllegationResult{
			{ID: 1, Issue: rcFalseCDIssue, Status: rcStatusRefuted, Reason: "A successful cd changes shell state for both lines."},
			// Withheld by the selection step: the check itself supported it.
			{ID: 2, Issue: rcEscapeIssue, Status: rcStatusRefuted, Reason: rcSelectionSkipPrefix + "raised by one proposal only"},
		},
		CheckInput: in,
	}
	b, err := json.Marshal(struct {
		Challenge *rcChallengeResult `json:"challenge"`
	}{saved})
	if err != nil {
		t.Fatal(err)
	}
	var rec rcRecheckRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Challenge.CheckInput == nil || rec.Challenge.CheckInput.Draft != draft || len(rec.Challenge.CheckInput.Sources) != len(rcCDSources) {
		t.Fatalf("check input lost in the bundle: %+v", rec.Challenge.CheckInput)
	}

	var mu sync.Mutex
	calls := 0
	p := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		if req.Model != "check-model" || req.ReasoningEffort != "medium" {
			t.Errorf("check ran on %q effort %q, want the saved check-model, medium", req.Model, req.ReasoningEffort)
		}
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		answer := rcAnswerFor(req)
		if n == 2 {
			// The second run supports what the first refuted.
			answer.Checks[0].Verdict, answer.Checks[0].Finding = "supported", "Later lines run elsewhere."
		}
		return rcSubmit(t, answer), nil
	}}
	out := rcRecheck(context.Background(), p, &rec, in.Model, in.Effort, 3, false, rcTraceSetting{})
	if len(out.Runs) != 3 || calls != 3 {
		t.Fatalf("runs = %d, calls = %d, want 3 each", len(out.Runs), calls)
	}
	if out.Original[1].Status != rcStatusSupported {
		t.Fatalf("a defect the selection step withheld should count as supported by the check: %+v", out.Original[1])
	}
	for i, r := range out.Runs {
		if r.Error != "" || len(r.Allegations) != 2 {
			t.Fatalf("run %d: %+v", i, r)
		}
	}
	if out.Runs[1].Allegations[0].Status != rcStatusSupported || out.Runs[0].Allegations[0].Status != rcStatusRefuted {
		t.Fatalf("verdicts not reported per run: %+v", out.Runs)
	}
	if out.Flipped != 1 {
		t.Fatalf("flipped = %d, want 1", out.Flipped)
	}
}

func TestRecheckCountsNoFlipForAFailedRun(t *testing.T) {
	orig := []rcRecheckVerdict{{ID: 1, Status: rcStatusSupported}}
	runs := []rcRecheckRun{{Error: "challenge call: timeout"}, {Allegations: []rcRecheckVerdict{{ID: 1, Status: rcStatusSupported}}}}
	if n := rcCountFlips(orig, runs); n != 0 {
		t.Fatalf("flipped = %d, want 0", n)
	}
}
