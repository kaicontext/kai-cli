package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kaicontext/kai-engine/provider"
)

// rcRecheckTestRecord is a saved review of the two cd allegations, with the
// input its check was given.
func rcRecheckTestRecord() *rcRecheckRecord {
	in := rcNewCheckInput(context.Background(), "check-model", rcTestReview(rcCDIssues...), rcCDSources, nil, false, nil)
	return &rcRecheckRecord{Challenge: &rcChallengeResult{
		Allegations: []rcAllegationResult{
			{ID: 1, Issue: rcFalseCDIssue, Status: rcStatusRefuted},
			{ID: 2, Issue: rcEscapeIssue, Status: rcStatusSupported},
		},
		CheckInput: in,
	}}
}

// rcCDGate answers each check as rcCDChecks does: the first cd allegation
// refuted, the second supported.
func rcCDGate(t *testing.T) rcChallengeProvider {
	return rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		return rcSubmit(t, rcAnswerFor(req)), nil
	}}
}

// rcRunRecheck rechecks the saved cd review times with setting, on the
// saved model, without the repository.
func rcRunRecheck(t *testing.T, gate rcChallengeProvider, times int, setting rcTraceSetting) rcRecheckOut {
	t.Helper()
	saved := rcActiveProfile
	t.Cleanup(func() { rcActiveProfile = saved })
	rec := rcRecheckTestRecord()
	return rcRecheck(context.Background(), gate, rec, rec.Challenge.CheckInput.Model, "", times, false, setting)
}

// Off, a run carries its verdicts and nothing else.
func TestRecheckTraceIsOffByDefault(t *testing.T) {
	t.Setenv("KAI_REVIEW_TRACE", "")
	t.Setenv("KAI_REVIEW_TRACE_CALLS", "1")
	if setting := rcTraceSettingFromEnv(); setting.Trace {
		t.Fatalf("setting = %+v with KAI_REVIEW_TRACE unset", setting)
	}
	out := rcRunRecheck(t, rcCDGate(t), 2, rcTraceSettingFromEnv())
	for i, run := range out.Runs {
		if run.Challenge != nil || run.Calls != nil || len(run.Allegations) != 2 {
			t.Errorf("run %d = %+v, want its verdicts only", i+1, run)
		}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"challenge"`, `"calls"`} {
		if strings.Contains(string(encoded), key) {
			t.Errorf("untraced output has %s: %s", key, encoded)
		}
	}
	t.Setenv("KAI_REVIEW_TRACE", "1")
	if setting := rcTraceSettingFromEnv(); !setting.Trace || !setting.WithText {
		t.Fatalf("setting = %+v with both flags on", setting)
	}
}

// On, each run records the check as a review's bundle does: each
// allegation's own verdict and the call that checked it, each draft bullet's
// history to the check's verdict, the accounting and the run's own calls.
// The verdicts are the untraced run's.
func TestRecheckTraceRecordsEachRun(t *testing.T) {
	plain := rcRunRecheck(t, rcCDGate(t), 1, rcTraceSetting{})
	out := rcRunRecheck(t, rcCDGate(t), 2, rcTraceSetting{Trace: true})
	if len(out.Runs) != 2 {
		t.Fatalf("runs = %d, want 2", len(out.Runs))
	}
	for i, run := range out.Runs {
		if run.Error != "" {
			t.Fatalf("run %d failed: %s", i+1, run.Error)
		}
		if !reflect.DeepEqual(run.Allegations, plain.Runs[0].Allegations) {
			t.Errorf("run %d verdicts = %+v, untraced %+v", i+1, run.Allegations, plain.Runs[0].Allegations)
		}
		res := run.Challenge
		if res == nil || res.TraceAccounting == nil || res.Merges == nil {
			t.Fatalf("run %d has no trace: %+v", i+1, run)
		}
		if acc := res.TraceAccounting; !acc.OK || acc.Proposed != 2 || acc.Allegations != 2 {
			t.Errorf("run %d accounting = %+v", i+1, acc)
		}
		ends := map[string]string{}
		for _, candidate := range res.Trace {
			ends[candidate.ID] = candidate.End
		}
		if want := map[string]string{"draft-1": rcEventFactCheck, "draft-2": rcEndSupported}; !reflect.DeepEqual(ends, want) {
			t.Errorf("run %d ends = %v, want %v", i+1, ends, want)
		}
		if len(run.Calls) != 1 {
			t.Fatalf("run %d calls = %+v, want its one check", i+1, run.Calls)
		}
		call := run.Calls[0]
		if call.ID != 1 || call.Stage != rcStageQuickFactcheck || !reflect.DeepEqual(call.Allegations, []int{1, 2}) || call.Request != nil {
			t.Errorf("run %d call = %+v, want call 1 of its own, the check without the repository, about both allegations, no text", i+1, call)
		}
		for _, allegation := range res.Allegations {
			want := map[int]string{1: rcStatusRefuted, 2: rcStatusSupported}[allegation.ID]
			if allegation.CheckVerdict != want || allegation.CheckReason == "" ||
				!reflect.DeepEqual(allegation.Candidates, []string{fmt.Sprintf("draft-%d", allegation.ID)}) ||
				!reflect.DeepEqual(allegation.CheckCalls, []int{1}) {
				t.Errorf("run %d allegation %d record = %+v", i+1, allegation.ID, allegation.rcStageRecord)
			}
		}
	}
}

// With KAI_REVIEW_TRACE_CALLS as well, each call keeps what was sent and
// the answer as it came back.
func TestRecheckTraceKeepsTheCallsTextWithItsFlag(t *testing.T) {
	out := rcRunRecheck(t, rcCDGate(t), 1, rcTraceSetting{Trace: true, WithText: true})
	if calls := out.Runs[0].Calls; len(calls) != 1 || calls[0].Request == nil || len(calls[0].Answer) == 0 {
		t.Fatalf("calls = %+v, want the check's request and answer", calls)
	}
}

// A run whose check failed keeps the calls that failed, and has no
// challenge to trace.
func TestRecheckTraceKeepsAFailedRunsCalls(t *testing.T) {
	out := rcRunRecheck(t, rcFailingGate(), 1, rcTraceSetting{Trace: true})
	run := out.Runs[0]
	if run.Error == "" || run.Challenge != nil || len(run.Calls) == 0 {
		t.Fatalf("failed run = %+v, want its error and calls", run)
	}
	for _, call := range run.Calls {
		if call.Error == "" {
			t.Errorf("call %+v has no error", call)
		}
	}
}

// kai review-trace --run reads one run of a recheck's output as it reads a
// review's bundle, and says what to give when the run cannot be read.
func TestReviewTraceReadsARecheckRun(t *testing.T) {
	out := rcRunRecheck(t, rcCDGate(t), 2, rcTraceSetting{Trace: true})
	failed := rcRunRecheck(t, rcFailingGate(), 1, rcTraceSetting{Trace: true})
	untraced := rcRunRecheck(t, rcCDGate(t), 1, rcTraceSetting{})
	out.Runs = append(out.Runs, failed.Runs[0], untraced.Runs[0])
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "recheck.json")
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		t.Fatal(err)
	}

	summary := rcShowTraceText(t, path, rcTraceQuery{Run: 2})
	for _, want := range []string{"2 candidates, 2 allegations; the accounting adds up", "supported    1", "fact_check   1", "1 model calls"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary lacks %q:\n%s", want, summary)
		}
	}
	history := rcShowTraceText(t, path, rcTraceQuery{Run: 1, Candidate: "draft-2"})
	if !strings.Contains(history, "ends: supported") || !strings.Contains(history, "supported by the check") {
		t.Errorf("draft-2's history:\n%s", history)
	}
	if calls := rcShowTraceText(t, path, rcTraceQuery{Run: 3, Calls: true}); !strings.Contains(calls, rcStageQuickFactcheck) {
		t.Errorf("the failed run's calls:\n%s", calls)
	}

	var discard strings.Builder
	for _, tc := range []struct {
		path  string
		query rcTraceQuery
		want  string
	}{
		{path, rcTraceQuery{}, "give --run 1 to 4"},
		{path, rcTraceQuery{Run: 5}, "give --run 1 to 4"},
		{path, rcTraceQuery{Run: 3}, "run 3 failed"},
		{path, rcTraceQuery{Run: 4}, "recheck with KAI_REVIEW_TRACE=1"},
		{rcTraceBundle(t), rcTraceQuery{Run: 1}, "not a review-recheck's output"},
	} {
		if err := rcShowTrace(&discard, tc.path, tc.query); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("review-trace %+v: err = %v, want %q", tc.query, err, tc.want)
		}
	}
}
