package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/kaicontext/kai-engine/snapshot"
)

// TestReportCaptureTimingsOnlyWithTheVariable checks the timings are
// printed with KAI_CAPTURE_TIMING=1 and not otherwise.
func TestReportCaptureTimingsOnlyWithTheVariable(t *testing.T) {
	captureTimings := &snapshot.CaptureTimings{}
	captureTimings.AddPhase("10-authorship", 3*time.Millisecond)

	for _, variable := range []string{"", "0", "true"} {
		t.Setenv("KAI_CAPTURE_TIMING", variable)
		var output bytes.Buffer
		reportCaptureTimings(&output, captureTimings)
		if output.Len() != 0 {
			t.Errorf("KAI_CAPTURE_TIMING=%q printed %q, want nothing", variable, output.String())
		}
	}

	t.Setenv("KAI_CAPTURE_TIMING", "1")
	var output bytes.Buffer
	reportCaptureTimings(&output, captureTimings)
	if fields := strings.Fields(output.String()); strings.Join(fields, " ") != "[capture-timing] 10-authorship 3ms" {
		t.Errorf("KAI_CAPTURE_TIMING=1 printed %q, want the 10-authorship phase", output.String())
	}
}
