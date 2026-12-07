package main

import (
	"reflect"
	"strings"
	"testing"
)

// rcTestDiff is a git diff of the files, each with a body of size bytes.
func rcTestDiff(size int, files ...string) string {
	var b strings.Builder
	for _, file := range files {
		b.WriteString("diff --git a/" + file + " b/" + file + "\n--- a/" + file + "\n+++ b/" + file + "\n@@ -1 +1 @@\n")
		b.WriteString("+" + strings.Repeat("x", size) + "\n")
	}
	return b.String()
}

// The review's diff names the unreviewable files left out first, then the
// files the cut left out and the one it fell inside; the selection's names
// the files past its own shorter cut.
func TestDiffCutNamesTheFilesLeftOut(t *testing.T) {
	raw := rcTestDiff(100, "web/app.min.js", "a.go", "b.go", "c.go")
	reviewable := rcDropUnreviewable(raw)
	limit := strings.Index(reviewable, "diff --git a/b.go") + 80
	given, _ := rcSplitCommitDiff(raw, limit)
	cut := rcReviewDiffCut(raw, given)
	want := rcDiffCut{For: rcDiffCutReview, Bytes: len(reviewable), Kept: limit,
		Unreviewable: []string{"web/app.min.js"}, Cut: []string{"c.go"}, Partly: "b.go"}
	if !reflect.DeepEqual(cut, want) {
		t.Errorf("review cut = %+v, want %+v", cut, want)
	}

	whole, _ := rcSplitCommitDiff(raw, 1<<20)
	if cut := rcReviewDiffCut(raw, whole); cut.Kept != cut.Bytes || cut.Cut != nil || cut.Partly != "" || !reflect.DeepEqual(cut.Unreviewable, []string{"web/app.min.js"}) {
		t.Errorf("an uncut diff = %+v", cut)
	}

	short := strings.Index(given, "diff --git a/a.go") + 80
	rank := given[:short] + rcDiffTruncated
	if cut := rcDiffCutOf(rcDiffCutRank, given, rank); cut.Kept != short || !reflect.DeepEqual(cut.Cut, []string{"b.go"}) || cut.Partly != "a.go" {
		t.Errorf("rank cut = %+v", cut)
	}
	// A diff passed on whole keeps the earlier cut's note and is not cut.
	if cut := rcDiffCutOf(rcDiffCutRank, given, given); cut.Kept != len(given) || cut.Cut != nil || cut.Partly != "" {
		t.Errorf("an uncut selection diff = %+v", cut)
	}
}

// Allegations at the same line that were checked apart are listed, with the
// merge that compared them: the sweep compared its bullet with the draft's
// at its line; nothing compared two bullets of the main finder's draft.
func TestTraceListsSameLinePairsCheckedApart(t *testing.T) {
	trace := newRcTrace(rcTraceFiles(map[string][]string{"a.go": {"1", "2", "3", "4", "total := a - b"}}))
	first, second := "a.go:5 — the total subtracts the second number", "a.go:5 — overflow when both inputs are large"
	swept := "a.go:5 — negative inputs give a wrong sign"
	alone := "a.go:9 — unrelated"
	trace.proposeDraft(rcFinderMain, "m", []string{first, second, alone}, false)
	trace.sweepProposals(rcSweepResult{Proposals: []rcSweepProposal{{ID: "sweep-c1-1", Finder: rcFinderSweep, Chunk: 1, rcSweepBullet: rcSweepBullet{Text: swept, Item: swept}}}})
	draft := "Review.\n\n" + rcReviewDataMarker + "\nISSUES:\n- " + first + "\n- " + second + "\n- " + alone + "\n"
	trace.draftMerge(rcMergeStepSweep, draft, []string{swept}, nil, []string{""}, nil, rcFinderSweep)
	res := &rcChallengeResult{Allegations: []rcAllegationResult{
		{ID: 1, Issue: first}, {ID: 2, Issue: second}, {ID: 3, Issue: alone}, {ID: 4, Issue: swept},
	}}
	trace.annotate(res, newRcFinderLedger())

	if res.Merges.SameLineCount != 3 || res.Merges.SameLineNeverCompared != 1 {
		t.Fatalf("same line: %d pairs, %d never compared; want 3 and 1: %+v", res.Merges.SameLineCount, res.Merges.SameLineNeverCompared, res.Merges.SameLine)
	}
	got := map[[2]int]string{}
	for _, pair := range res.Merges.SameLine {
		if pair.At != "a.go:5" || pair.FirstCandidate == "" || pair.SecondCandidate == "" || pair.FirstText == "" {
			t.Errorf("pair = %+v", pair)
		}
		got[[2]int{pair.First, pair.Second}] = pair.Compared
	}
	want := map[[2]int]string{{1, 2}: "", {1, 4}: rcMergeStepSweep, {2, 4}: rcMergeStepSweep}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pairs compared = %v, want %v", got, want)
	}
}

// When the coverage gate's answer replaces the first pass's, the bullets it
// added are marked, and the first pass's bullets it left out are listed. A
// gate whose answer was not adopted added nothing.
func TestCoverageGateMarksItsBulletsAndTheOnesItDropped(t *testing.T) {
	kept, dropped, added := "a.go:1 — kept", "a.go:2 — dropped by the rewrite", "b.go:3 — found in the unopened file"
	trace := newRcTrace(rcTraceFiles(nil))
	trace.coverageGate(rcCoverageGateRecord{Unopened: []string{"b.go"}, Ran: true, Adopted: true}, []string{kept, dropped})
	trace.proposeDraft(rcFinderMain, "m", []string{kept, added}, false)
	gate := trace.gate
	if gate.Added != 1 || !reflect.DeepEqual(gate.FirstPassOnly, []string{dropped}) {
		t.Errorf("gate = %+v", gate)
	}
	if trace.candidates[0].pass != rcPassFirst || trace.candidates[1].pass != rcPassCoverageGate {
		t.Errorf("passes = %q, %q", trace.candidates[0].pass, trace.candidates[1].pass)
	}

	notAdopted := newRcTrace(rcTraceFiles(nil))
	notAdopted.coverageGate(rcCoverageGateRecord{Unopened: []string{"b.go"}, Ran: true, Error: "timeout"}, []string{kept})
	notAdopted.proposeDraft(rcFinderMain, "m", []string{kept}, false)
	if notAdopted.gate.Added != 0 || notAdopted.gate.FirstPassOnly != nil || notAdopted.candidates[0].pass != rcPassFirst {
		t.Errorf("a gate not adopted: %+v, pass %q", notAdopted.gate, notAdopted.candidates[0].pass)
	}
	// Only the main finder's bullets have a pass.
	notAdopted.proposeDraft(rcFinderSecond, "m", []string{added}, false)
	if pass := notAdopted.candidates[1].pass; pass != "" {
		t.Errorf("a second finder bullet has pass %q", pass)
	}
}

// The annotation writes what the stages were given and answered: the
// intent, the diff cuts, the selection's and the grouping's answers.
func TestTraceWritesTheStagesInputsAndAnswers(t *testing.T) {
	trace := newRcTrace(rcTraceFiles(nil))
	reviewCut := rcDiffCut{For: rcDiffCutReview, Bytes: 10, Kept: 10}
	rankCut := rcDiffCut{For: rcDiffCutRank, Bytes: 10, Kept: 5, Partly: "a.go"}
	trace.inputs("Simplify Add", reviewCut)
	trace.grouping(rcGrouping{Folds: []rcGroupFold{{Repeat: "a.go:2 — y", Into: "a.go:1 — x"}}, Answer: "2 = 1"})
	res := &rcChallengeResult{
		Allegations: []rcAllegationResult{{ID: 1, Issue: "a.go:1 — x", Status: rcStatusSupported}, {ID: 2, Issue: "a.go:2 — y", Status: rcStatusSupported}},
		Selection:   &rcSelectionRecord{Model: "m", answer: `{"publish":[1,2]}`, diffCut: &rankCut},
	}
	trace.annotate(res, newRcFinderLedger())
	if res.AuthorContext != "Simplify Add" || !reflect.DeepEqual(res.DiffCuts, []rcDiffCut{reviewCut, rankCut}) || res.Selection.Answer != `{"publish":[1,2]}` {
		t.Errorf("author context %q, cuts %+v, selection %+v", res.AuthorContext, res.DiffCuts, res.Selection)
	}
	if res.Grouping == nil || res.Grouping.Answer != "2 = 1" || !reflect.DeepEqual(res.Grouping.Folded, []rcGroupedPair{{Repeat: 2, Into: 1}}) {
		t.Errorf("grouping = %+v", res.Grouping)
	}
}
