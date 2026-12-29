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

// A draft split into batches counts its allegations, its first-pass calls,
// and the allegations re-checked one at a time after their batch failed.
func TestGateWorkCountsBatchesAndRetries(t *testing.T) {
	var issues []string
	for i := 1; i <= 7; i++ {
		issues = append(issues, "a.go:"+strconv.Itoa(i)+" — defect "+strconv.Itoa(i))
	}
	gateWork := &rcGateWork{}
	_, _ = rcChallengeBatchesRaw(context.Background(), rcFailingGate(), "test", rcTestReview(issues...), rcCDSources, nil, nil, gateWork, nil) // every call fails; only the counts matter
	if want := (rcGateWork{Allegations: 7, Batches: 2, Retried: 7}); *gateWork != want {
		t.Fatalf("gate work = %+v, want %+v", *gateWork, want)
	}
}

// A draft that fits one call counts one batch, and no retries when it
// answers.
func TestGateWorkCountsOneCall(t *testing.T) {
	answeringGate := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		return rcSubmit(t, rcAnswerFor(req)), nil
	}}
	gateWork := &rcGateWork{}
	if _, err := rcChallengeBatchesRaw(context.Background(), answeringGate, "test", rcTestReview(rcCDIssues...), rcCDSources, nil, nil, gateWork, nil); err != nil {
		t.Fatal(err)
	}
	if want := (rcGateWork{Allegations: len(rcCDIssues), Batches: 1}); *gateWork != want {
		t.Fatalf("gate work = %+v, want %+v", *gateWork, want)
	}
}

// A one-call draft whose call fails counts its allegations as retried.
func TestGateWorkCountsOneCallRetried(t *testing.T) {
	gateWork := &rcGateWork{}
	_, _ = rcChallengeBatchesRaw(context.Background(), rcFailingGate(), "test", rcTestReview(rcCDIssues...), rcCDSources, nil, nil, gateWork, nil) // every call fails; only the counts matter
	if want := (rcGateWork{Allegations: len(rcCDIssues), Batches: 1, Retried: len(rcCDIssues)}); *gateWork != want {
		t.Fatalf("gate work = %+v, want %+v", *gateWork, want)
	}
}

// The gate work lands in the recorder it is given, under the stage it names;
// a nil gate work or recorder records nothing and does not panic.
func TestGateWorkRecord(t *testing.T) {
	runRecorder := &rcRunRecorder{}
	gateWork := &rcGateWork{Allegations: 7, Batches: 2}
	gateWork.record(runRecorder, rcStageFactcheck)
	gateWork.record(runRecorder, rcStageFactcheck)
	gateCounts := runRecorder.report.Stages[rcStageFactcheck].Counts
	if want := map[string]int{rcWorkAllegations: 14, rcWorkBatches: 4}; len(gateCounts) != len(want) || gateCounts[rcWorkAllegations] != 14 || gateCounts[rcWorkBatches] != 4 {
		t.Fatalf("counts = %v, want %v (a zero count is left out)", gateCounts, want)
	}
	var nilGateWork *rcGateWork
	nilGateWork.add(1, 1, 1)
	nilGateWork.record(runRecorder, rcStageFactcheck)
	gateWork.record(nil, rcStageFactcheck)
	if runRecorder.report.Stages[rcStageFactcheck].Counts[rcWorkAllegations] != 14 {
		t.Fatal("a nil gate work changed the counts")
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
