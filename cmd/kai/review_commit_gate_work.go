package main

// The fact-check's work counts for the run report: allegations checked,
// first-pass calls they went out in, and allegations re-checked one at a time
// after their call failed.
const (
	rcWorkAllegations = "allegations"
	rcWorkBatches     = "batches"
	rcWorkRetried     = "retried"
)

// rcGateWork is what one fact-check did. The gate fills the one its caller
// passes in; a nil one counts nothing.
type rcGateWork struct {
	Allegations int
	Batches     int
	Retried     int
}

func (w *rcGateWork) add(allegations, batches, retried int) {
	if w == nil {
		return
	}
	w.Allegations += allegations
	w.Batches += batches
	w.Retried += retried
}

// record adds the counts to stage's line in the run report.
func (w *rcGateWork) record(runRecorder *rcRunRecorder, stage string) {
	if w == nil || runRecorder == nil {
		return
	}
	runRecorder.count(stage, rcWorkAllegations, w.Allegations)
	runRecorder.count(stage, rcWorkBatches, w.Batches)
	runRecorder.count(stage, rcWorkRetried, w.Retried)
}
