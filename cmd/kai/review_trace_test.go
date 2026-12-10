package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rcTraceBundle writes the history scenario's record as a bundle and returns
// its path.
func rcTraceBundle(t *testing.T) string {
	t.Helper()
	_, res := rcHistoryScenario(t)
	bundle, err := json.Marshal(map[string]any{"challenge": res})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(path, bundle, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func rcShowTraceText(t *testing.T, path string, query rcTraceQuery) string {
	t.Helper()
	var out bytes.Buffer
	if err := rcShowTrace(&out, path, query); err != nil {
		t.Fatalf("review-trace %+v: %v", query, err)
	}
	return out.String()
}

// --id prints the allegation and the history of every candidate behind it:
// the code line, the finder's words, each stage's decision and reason.
func TestReviewTraceShowsAnAllegation(t *testing.T) {
	got := rcShowTraceText(t, rcTraceBundle(t), rcTraceQuery{ID: 1})
	for _, want := range []string{
		"allegation 1 · supported",
		"candidates: main-1, finder2-1",
		"main-1 · main · allegation 1 · ends: published",
		"code: code",
		rcHistPublished,
		"fact_check  supported",
		"reason: the check's reason",
		"final       published at a.go:3",
		"finder2-1 · finder2 · allegation 1 · ends: merged",
		"merged      merged into main-1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("review-trace --id 1 lacks %q:\n%s", want, got)
		}
	}
}

// --candidate prints one candidate's history, here one the sweep's parser
// dropped.
func TestReviewTraceShowsACandidate(t *testing.T) {
	got := rcShowTraceText(t, rcTraceBundle(t), rcTraceQuery{Candidate: "sweep-c1-1"})
	for _, want := range []string{"sweep-c1-1 · sweep · ends: parser", "no location at all", "reason: " + rcSweepDropNoLocation, "final       dropped by the parser"} {
		if !strings.Contains(got, want) {
			t.Errorf("review-trace --candidate lacks %q:\n%s", want, got)
		}
	}
}

// --stage lists, one line each, the candidates whose history ends there.
func TestReviewTraceListsTheCandidatesAStageStopped(t *testing.T) {
	path := rcTraceBundle(t)
	got := rcShowTraceText(t, path, rcTraceQuery{Stage: rcEventRank})
	if lines := strings.Split(strings.TrimSpace(got), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], "main-3 ") || !strings.Contains(lines[0], rcHistRankCut) {
		t.Errorf("review-trace --stage rank =\n%s\nwant the one line for main-3", got)
	}
	summary := rcShowTraceText(t, path, rcTraceQuery{})
	if !strings.Contains(summary, "10 candidates, 7 allegations; the accounting adds up") {
		t.Errorf("summary =\n%s", summary)
	}
	var out bytes.Buffer
	if err := rcShowTrace(&out, path, rcTraceQuery{ID: 1, Stage: rcEventRank}); err == nil {
		t.Error("two queries at once were accepted")
	}
	untraced := filepath.Join(t.TempDir(), "plain.json")
	if err := os.WriteFile(untraced, []byte(`{"challenge":{"allegations":[{"id":1}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := rcShowTrace(&out, untraced, rcTraceQuery{}); err == nil || !strings.Contains(err.Error(), "KAI_REVIEW_TRACE=1") {
		t.Errorf("a bundle without a trace: %v", err)
	}
}
