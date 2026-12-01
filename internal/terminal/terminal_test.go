package terminal

import (
	"os"
	"testing"
)

func TestIsInteractiveDecision(t *testing.T) {
	for _, tc := range []struct {
		term       string
		isTerminal bool
		want       bool
	}{
		{"xterm-256color", true, true},
		{"", true, true}, // Windows consoles set no TERM
		{"dumb", true, false},
		{"xterm-256color", false, false},
		{"dumb", false, false},
	} {
		if got := isInteractive(tc.term, tc.isTerminal); got != tc.want {
			t.Errorf("isInteractive(%q, %v) = %v, want %v", tc.term, tc.isTerminal, got, tc.want)
		}
	}
}

// A pipe isn't interactive, whatever TERM says.
func TestIsInteractivePipe(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	pipeReader, pipeWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = pipeReader.Close() // test cleanup; nothing to report
		_ = pipeWriter.Close() // test cleanup; nothing to report
	})

	if IsInteractive(pipeWriter) {
		t.Fatal("a pipe counted as interactive")
	}
}
