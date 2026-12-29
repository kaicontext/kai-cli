package main

// What each run of kai review-recheck did, for the benchmark.
//
// A recheck runs only the fact-check, on the input a review saved
// (review_recheck.go). With KAI_REVIEW_TRACE=1 each run records what a
// review's bundle records for the stages a recheck runs:
//
//   - on each allegation, the check's own verdict, reason and score, and the
//     first check's when a re-check replaced it (review_commit_trace.go);
//   - the repeats folded before the check (challenge.merges);
//   - each bullet's history, from the saved draft to the check's verdict,
//     and the accounting (review_commit_history.go);
//   - every model call, with the check's lookups, and on each allegation its
//     batch and the calls that checked it (review_commit_calls.go); each
//     call's request and raw answer only with KAI_REVIEW_TRACE_CALLS=1 as
//     well.
//
// A run carries them as a review's bundle does, in challenge and calls, so
// kai review-trace --run reads one (review_trace.go).
//
// The saved draft's bullets are the candidates, draft-1, draft-2 and so on:
// the finders that wrote them ran in the review, not in the recheck. An
// allegation the check supported ends at "supported", because nothing runs
// after the check here.
//
// Off, the recheck's output is exactly what it was.

import "time"

// rcRecheckFinder names the saved draft's bullets as candidates.
const rcRecheckFinder = "draft"

// rcTraceSetting is what a recheck run records: Trace is KAI_REVIEW_TRACE,
// and WithText, which adds to it, KAI_REVIEW_TRACE_CALLS.
type rcTraceSetting struct {
	Trace    bool
	WithText bool
}

// rcTraceSettingFromEnv reads the trace setting from the environment.
func rcTraceSettingFromEnv() rcTraceSetting {
	return rcTraceSetting{Trace: rcReviewTraceOn(), WithText: rcReviewTraceCallsOn()}
}

// newRcCheckTrace is the trace of a run that has only the check.
func newRcCheckTrace(readFile func(path string) ([]string, bool)) *rcTrace {
	trace := newRcTrace(readFile)
	trace.checkOnly = true
	return trace
}

// newRcRecheckRecorders returns one run's trace and call log: nil, recording
// nothing, unless setting.Trace. repo reads the text of the lines the bullets
// cite at the reviewed commit; nil when the commit is not here.
func newRcRecheckRecorders(setting rcTraceSetting, repo *rcRepo) (*rcTrace, *rcCallLog) {
	if !setting.Trace {
		return nil, nil
	}
	readFile := func(string) ([]string, bool) { return nil, false }
	if repo != nil {
		readFile = rcTraceFileReader(repo.hash, repo)
	}
	return newRcCheckTrace(readFile), newRcCallLog(setting.WithText, time.Now)
}
