package main

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/kaicontext/kai-engine/provider"
)

func rcFailingGate() rcChallengeProvider {
	return rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		return provider.Response{}, errors.New("not answered")
	}}
}

func rcGateCounts(t *testing.T) map[string]int {
	t.Helper()
	run := rcRunSnapshot()
	gateStage := run.Stages[rcGateStage(context.Background())]
	if gateStage == nil {
		t.Fatal("the run report has no fact-check stage")
	}
	return gateStage.Counts
}

// A draft split into batches reports its allegations, its first-pass calls,
// and the allegations re-checked one at a time after their batch failed.
func TestFactcheckCountsBatchesAndRetries(t *testing.T) {
	rcRunStart(rcRisk{}, rcProfileNone, nil)
	var issues []string
	for i := 1; i <= 7; i++ {
		issues = append(issues, "a.go:"+strconv.Itoa(i)+" — defect "+strconv.Itoa(i))
	}
	_, _ = rcChallengeBatchesRaw(context.Background(), rcFailingGate(), "test", rcTestReview(issues...), rcCDSources, nil, nil) // every call fails; only the counts matter
	gateCounts := rcGateCounts(t)
	want := map[string]int{rcWorkAllegations: 7, rcWorkBatches: 2, rcWorkRetried: 7}
	for name, n := range want {
		if gateCounts[name] != n {
			t.Errorf("%s = %d, want %d (counts %v)", name, gateCounts[name], n, gateCounts)
		}
	}
}

// A draft that fits one call reports one batch, and no retries when it
// answers.
func TestFactcheckCountsOneCall(t *testing.T) {
	rcRunStart(rcRisk{}, rcProfileNone, nil)
	answeringGate := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		return rcSubmit(t, rcAnswerFor(req)), nil
	}}
	if _, err := rcChallengeBatchesRaw(context.Background(), answeringGate, "test", rcTestReview(rcCDIssues...), rcCDSources, nil, nil); err != nil {
		t.Fatal(err)
	}
	gateCounts := rcGateCounts(t)
	if gateCounts[rcWorkAllegations] != len(rcCDIssues) || gateCounts[rcWorkBatches] != 1 || gateCounts[rcWorkRetried] != 0 {
		t.Fatalf("counts = %v, want %d allegations in 1 batch, none retried", gateCounts, len(rcCDIssues))
	}
}

// A one-call draft whose call fails reports its allegations as retried.
func TestFactcheckCountsOneCallRetried(t *testing.T) {
	rcRunStart(rcRisk{}, rcProfileNone, nil)
	_, _ = rcChallengeBatchesRaw(context.Background(), rcFailingGate(), "test", rcTestReview(rcCDIssues...), rcCDSources, nil, nil) // every call fails; only the counts matter
	if gateCounts := rcGateCounts(t); gateCounts[rcWorkBatches] != 1 || gateCounts[rcWorkRetried] != len(rcCDIssues) {
		t.Fatalf("counts = %v, want 1 batch and %d retried", gateCounts, len(rcCDIssues))
	}
}

// A snapshot's counts don't change when the stage counts more, and a stage
// that counted nothing has no counts in the bundle.
func TestRunReportCountsSnapshotAndJSON(t *testing.T) {
	rcRunStart(rcRisk{}, rcProfileNone, map[string]string{rcStageSweep: "m/sweep", rcStageRank: "m/rank"})
	rcRun.count(rcStageSweep, "chunks", 2)
	rcRun.count(rcStageSweep, "chunks", 0)
	before := rcRunSnapshot()
	rcRun.count(rcStageSweep, "chunks", 3)
	if n := before.Stages[rcStageSweep].Counts["chunks"]; n != 2 {
		t.Fatalf("snapshot chunks = %d after a later count, want 2", n)
	}
	if n := rcRunSnapshot().Stages[rcStageSweep].Counts["chunks"]; n != 5 {
		t.Fatalf("chunks = %d, want 5", n)
	}
	rankJSON, err := json.Marshal(before.Stages[rcStageRank])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rankJSON), `"counts"`) {
		t.Fatalf("a stage with no counts should omit them: %s", rankJSON)
	}
}
