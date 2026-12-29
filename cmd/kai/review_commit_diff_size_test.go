package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"
)

// rcTestCodeDiff is a diff of code files in git's order, about size bytes.
func rcTestCodeDiff(size int) string {
	var b strings.Builder
	for file := 0; b.Len() < size; file++ {
		fmt.Fprintf(&b, "diff --git a/src/f%03d.go b/src/f%03d.go\nindex 1..2 100644\n--- a/src/f%03d.go\n+++ b/src/f%03d.go\n@@ -1,1 +1,40 @@\n package src\n", file, file, file, file)
		for line := 0; line < 40; line++ {
			fmt.Fprintf(&b, "+var value%03d_%02d = compute(%d, \"padding to make the line longer\")\n", file, line, line)
		}
	}
	return b.String()
}

// rcRankTestRun runs the selection over two confirmed defects and the
// review's diff, with the run report started and the review's sizes
// recorded, and returns the snapshot and the diff the selection was sent.
func rcRankTestRun(t *testing.T, size rcRunDiff, diff string) (*rcRunReport, string) {
	t.Helper()
	t.Setenv("KAI_RANK_MODEL", "m/rank")
	t.Setenv("KAI_REVIEW_FALLBACK_MODELS", "")
	rcRunStart(rcRisk{}, rcProfileNone, map[string]string{rcStageRank: "m/rank"})
	rcRun.reviewDiff(size)
	var sent string
	models := &fakeModels{reply: func(req provider.Request, _ int) (provider.Response, error) {
		for _, part := range req.Messages[0].Parts {
			if text, ok := part.(message.TextContent); ok {
				_, sent, _ = strings.Cut(text.Text, "\nDIFF:\n")
			}
		}
		return rcTextReply(`{"publish": [1, 2], "minor": [], "skip": []}`), nil
	}}
	res := &rcChallengeResult{Allegations: []rcAllegationResult{
		{ID: 1, Issue: "src/f000.go:3 — nil map write panics", Status: rcStatusSupported},
		{ID: 2, Issue: "src/f001.go:4 — race on counter", Status: rcStatusSupported},
	}}
	if !rcRankSupported(context.Background(), models, "fix things", diff, 2, res, rcRun, nil) {
		t.Fatal("the selection did not run")
	}
	return rcRunSnapshot(), sent
}

// The selection's size is what it was sent, without the note a cut adds.
func rcSentBytes(sent string) int {
	return len(strings.TrimSuffix(sent, "\n... (diff truncated)"))
}

func TestDiffSizeCountsWhatUnreviewableFilesTook(t *testing.T) {
	code := rcTestCodeDiff(2000)
	generated := "diff --git a/api/api.pb.go b/api/api.pb.go\nindex 1..2 100644\n--- a/api/api.pb.go\n+++ b/api/api.pb.go\n@@ -1,1 +1,30 @@\n package api\n" +
		strings.Repeat("+var generated = \"a long generated line that the reviewer never sees\"\n", 30)
	out := code + generated
	diff, raw, size := rcSplitCommitDiff(out, maxReviewCommitDiffBytes)
	if raw != out || size.RawBytes != len(out) {
		t.Errorf("raw bytes = %d, want git's diff, %d", size.RawBytes, len(out))
	}
	if size.Bytes != len(diff) || size.Bytes >= size.RawBytes {
		t.Errorf("bytes = %d, want the reviewable diff's %d, less than raw %d", size.Bytes, len(diff), size.RawBytes)
	}
	if size.FindersBytes != size.Bytes {
		t.Errorf("finders bytes = %d, want all %d: nothing was cut", size.FindersBytes, size.Bytes)
	}
	if size.RankBytes != 0 {
		t.Errorf("rank bytes = %d before any selection", size.RankBytes)
	}
}

// A diff between the two cuts: the finders get the whole diff, the
// selection only its first 60 KiB.
func TestDiffSizeBetweenTheTwoCuts(t *testing.T) {
	diff, _, size := rcSplitCommitDiff(rcTestCodeDiff(86_000), maxReviewCommitDiffBytes)
	if size.Bytes <= rcRankMaxDiffBytes || size.Bytes > maxReviewCommitDiffBytes {
		t.Fatalf("fixture is %d bytes, want between the two cuts", size.Bytes)
	}
	if size.FindersBytes != size.Bytes || strings.Contains(diff, "diff truncated") {
		t.Errorf("finders bytes = %d, want the whole %d", size.FindersBytes, size.Bytes)
	}
	run, sent := rcRankTestRun(t, size, diff)
	got := run.Diff
	if got == nil || got.FindersBytes != size.FindersBytes || got.Bytes != size.Bytes || got.RawBytes != size.RawBytes {
		t.Fatalf("run diff = %+v, want the review's %+v", got, size)
	}
	if got.RankBytes > rcRankMaxDiffBytes || got.RankBytes >= got.FindersBytes {
		t.Errorf("rank bytes = %d, want at most %d and less than the finders' %d", got.RankBytes, rcRankMaxDiffBytes, got.FindersBytes)
	}
	if want := rcSentBytes(sent); got.RankBytes != want || !strings.HasSuffix(sent, "\n... (diff truncated)") {
		t.Errorf("rank bytes = %d, want the %d bytes sent before the cut's note", got.RankBytes, want)
	}
}

func TestDiffSizePastBothCuts(t *testing.T) {
	diff, _, size := rcSplitCommitDiff(rcTestCodeDiff(200_000), maxReviewCommitDiffBytes)
	if size.FindersBytes != maxReviewCommitDiffBytes || size.Bytes <= size.FindersBytes {
		t.Errorf("finders bytes = %d of %d, want the cut at %d", size.FindersBytes, size.Bytes, maxReviewCommitDiffBytes)
	}
	if want := strings.TrimSuffix(diff, "\n... (diff truncated)\n"); len(want) != size.FindersBytes {
		t.Errorf("finders bytes = %d, want the %d sent before the cut's note", size.FindersBytes, len(want))
	}
	run, sent := rcRankTestRun(t, size, diff)
	if got := run.Diff.RankBytes; got > rcRankMaxDiffBytes || got != rcSentBytes(sent) {
		t.Errorf("rank bytes = %d, want the %d sent, at most %d", got, rcSentBytes(sent), rcRankMaxDiffBytes)
	}
}

func TestDiffSizeOfASmallDiffIsTheSameAtEveryStage(t *testing.T) {
	diff, _, size := rcSplitCommitDiff(rcTestCodeDiff(3000), maxReviewCommitDiffBytes)
	run, sent := rcRankTestRun(t, size, diff)
	if d := run.Diff; d.RankBytes != d.FindersBytes || d.FindersBytes != d.Bytes || sent != diff {
		t.Errorf("run diff = %+v, want every stage to get all %d bytes", d, size.Bytes)
	}
}

// A selection that never sends leaves rank_bytes out; a review that never
// recorded its sizes has no diff object at all.
func TestDiffSizeJSONShape(t *testing.T) {
	rcRunStart(rcRisk{}, rcProfileNone, nil)
	b, err := json.Marshal(rcRunSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"diff"`) {
		t.Errorf("run JSON has a diff before any was recorded:\n%s", b)
	}

	t.Setenv("KAI_RANK_MODEL", "m/rank")
	rcRun.reviewDiff(rcRunDiff{RawBytes: 900, Bytes: 700, FindersBytes: 700})
	oneDefect := &rcChallengeResult{Allegations: []rcAllegationResult{{ID: 1, Issue: "a.go:1 — bug", Status: rcStatusSupported}}}
	models := &fakeModels{reply: func(provider.Request, int) (provider.Response, error) {
		t.Error("the selection made a call for one confirmed defect")
		return provider.Response{}, nil
	}}
	if rcRankSupported(context.Background(), models, "", "diff", 1, oneDefect, rcRun, nil) {
		t.Fatal("the selection ran for one confirmed defect")
	}
	b, err = json.Marshal(rcRunSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	if want := `"diff":{"raw_bytes":900,"bytes":700,"finders_bytes":700}`; !strings.Contains(string(b), want) {
		t.Errorf("run JSON lacks %s:\n%s", want, b)
	}
}

// review-replay passes no recorder, and a recorder with no review sizes
// keeps none from the selection alone.
func TestRankDiffWithoutAReviewRecordsNothing(t *testing.T) {
	var none *rcRunRecorder
	none.rankDiff(10)
	rcRunStart(rcRisk{}, rcProfileNone, nil)
	rcRun.rankDiff(10)
	if d := rcRunSnapshot().Diff; d != nil {
		t.Errorf("run diff = %+v, want none without the review's sizes", d)
	}
}
