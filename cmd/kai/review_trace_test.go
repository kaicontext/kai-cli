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

// --calls lists every model call with its numbers, candidates and lookups,
// and --id names the calls that checked the allegation, with their lookups.
func TestReviewTraceShowsTheCalls(t *testing.T) {
	_, res := rcHistoryScenario(t)
	res.Allegations[0].CheckCalls = []int{2}
	res.Allegations[0].CheckBatch, res.Allegations[0].CheckBatches = 1, 2
	calls := []rcModelCall{
		{ID: 1, Stage: rcStageMain, Kind: rcCallAgent, Model: "m", Effort: rcEffortOff, Ms: 61000, TokensIn: 900, TokensOut: 80,
			ReasoningTokens: 0, Turns: []rcCallTurn{{Turn: 1}, {Turn: 2}}, Retries: 1, FinishReason: "end_turn", Candidates: []string{"main-1", "main-2"}},
		{ID: 2, Stage: rcStageFactcheck, Kind: rcCallOneShot, Model: "checker", Effort: "medium", Attempt: rcAttemptBackup, FallbackFrom: "first",
			Ms: 1500, TokensIn: 300, TokensOut: 40, ReasoningTokens: 25, ThinkingChars: 90, CostUSD: 0.0123, FinishReason: "max_tokens", CutOff: true,
			Lookups: []rcCallLookup{{Tool: "kai_view", Input: `{"file_path":"a.go"}`}}, Candidates: []string{"main-1", "finder2-1"}},
	}
	bundle, err := json.Marshal(map[string]any{"challenge": res, "calls": calls})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(path, bundle, 0o644); err != nil {
		t.Fatal(err)
	}

	listed := rcShowTraceText(t, path, rcTraceQuery{Calls: true})
	for _, want := range []string{
		"#1   main", "61.0s · 900 in, 80 out, 0 reasoning", "2 turns, 1 retries", "main-1, main-2",
		"#2   factcheck", "backup for first", "25 reasoning (90 chars of thinking)", "$0.0123", "max_tokens (cut off)",
		`lookup: kai_view {"file_path":"a.go"}`,
	} {
		if !strings.Contains(listed, want) {
			t.Errorf("review-trace --calls lacks %q:\n%s", want, listed)
		}
	}
	shown := rcShowTraceText(t, path, rcTraceQuery{ID: 1})
	for _, want := range []string{"batch:  1 of 2", "checked by #2", `lookup: kai_view {"file_path":"a.go"}`} {
		if !strings.Contains(shown, want) {
			t.Errorf("review-trace --id 1 lacks %q:\n%s", want, shown)
		}
	}
	if summary := rcShowTraceText(t, path, rcTraceQuery{}); !strings.Contains(summary, "2 model calls: 1200 tokens in, 120 out (25 reasoning), $0.0123") {
		t.Errorf("summary =\n%s", summary)
	}
	var out bytes.Buffer
	if err := rcShowTrace(&out, path, rcTraceQuery{Calls: true, ID: 1}); err == nil {
		t.Error("--calls with --id was accepted")
	}
}
