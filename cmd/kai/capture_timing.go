package main

import (
	"io"
	"os"

	"github.com/kaicontext/kai-engine/snapshot"
)

// reportCaptureTimings writes where a capture spent its wall clock to w,
// phase by phase, when KAI_CAPTURE_TIMING=1, and nothing otherwise. Phases
// 00-06 come from snapshot.Analyze and 10-12 from runCaptureWithProgress.
// Call it once nothing else is drawing on the terminal, so the lines don't
// break up a progress bar.
func reportCaptureTimings(w io.Writer, captureTimings *snapshot.CaptureTimings) {
	if os.Getenv("KAI_CAPTURE_TIMING") != "1" {
		return
	}
	captureTimings.Report(w)
}
