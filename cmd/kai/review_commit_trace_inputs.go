package main

// What the review's stages were given and answered, for the benchmark
// (KAI_REVIEW_TRACE=1), beside the stage record (review_commit_trace.go):
//   - the author context the finders, the sweeps and the selection read;
//   - each diff a stage got cut short, and the files the cut left out: the
//     review's own diff (the finders and the selection read it)
//     and the selection's shorter one;
//   - the coverage gate's pass: which changed files the main finder never
//     opened, whether the gate ran and its answer replaced the first pass's,
//     the bullets it added and the ones the replaced answer had;
//   - the selection's and the grouping's answers as the model gave them;
//   - which calls checked each allegation, and the candidates each call was
//     about (review_commit_calls.go).
//
// The answers kept here are short. The requests, and the long answers, are
// in the call log with KAI_REVIEW_TRACE_CALLS=1.

import (
	"slices"
	"strings"
)

// Which diff a cut is of.
const (
	rcDiffCutReview = "review" // the review's diff: the finders and the selection read it
	rcDiffCutRank   = "rank"   // the selection's, cut shorter again
)

// The main finder's two passes.
const (
	rcPassFirst        = "first"
	rcPassCoverageGate = "coverage_gate"
)

// rcDiffTruncated is the note a cut diff ends with.
const rcDiffTruncated = "\n... (diff truncated)"

// rcDiffCut is one diff a stage was given, against the diff it was cut from.
type rcDiffCut struct {
	For string `json:"for"`
	// Bytes is the diff's size before the cut, Kept what the stage got.
	Bytes int `json:"bytes"`
	Kept  int `json:"kept"`
	// Unreviewable are files reduced to a note before the cut (vendored,
	// generated, minified or binary: rcDropUnreviewable); Cut the files
	// wholly past it; Partly the file it fell inside.
	Unreviewable []string `json:"unreviewable,omitempty"`
	Cut          []string `json:"cut,omitempty"`
	Partly       string   `json:"partly,omitempty"`
}

// rcCoverageGateRecord is the coverage gate's pass over the main finder's
// review (rcRunReviewAgent).
type rcCoverageGateRecord struct {
	// Unopened are the changed files the first pass never opened.
	Unopened []string `json:"unopened,omitempty"`
	Ran      bool     `json:"ran"`
	// Skipped says why it did not run; Error why it failed.
	Skipped string `json:"skipped,omitempty"`
	Error   string `json:"error,omitempty"`
	// Adopted: its answer replaced the first pass's.
	Adopted bool `json:"adopted"`
	// Added counts the bullets its answer has that the first pass's did not:
	// the candidates with pass coverage_gate. FirstPassOnly are the first
	// pass's bullets its answer left out.
	Added         int      `json:"added"`
	FirstPassOnly []string `json:"firstPassOnly,omitempty"`
}

// rcGroupingRecord is the grouping's answer and the allegations it folded.
type rcGroupingRecord struct {
	Answer string          `json:"answer"`
	Folded []rcGroupedPair `json:"folded,omitempty"`
}

// rcGroupedPair is one allegation the grouping folded into another.
type rcGroupedPair struct {
	Repeat int `json:"repeat"`
	Into   int `json:"into"`
}

// rcDiffCutOf is given, a diff cut from full, as a cut for stage.
func rcDiffCutOf(stage, full, given string) rcDiffCut {
	cut := rcDiffCut{For: stage, Bytes: len(full), Kept: len(given)}
	// A diff the stage got whole may end in an earlier cut's note too.
	truncated := given != full && strings.HasSuffix(strings.TrimRight(given, "\n"), strings.TrimPrefix(rcDiffTruncated, "\n"))
	if truncated {
		cut.Kept = strings.LastIndex(given, rcDiffTruncated)
	}
	givenFiles, _ := rcSplitDiff(given)
	fullFiles, _ := rcSplitDiff(full)
	for _, file := range fullFiles {
		if !slices.Contains(givenFiles, file) {
			cut.Cut = append(cut.Cut, file)
		}
	}
	if truncated && len(givenFiles) > 0 {
		cut.Partly = givenFiles[len(givenFiles)-1]
	}
	return cut
}

// rcReviewDiffCut is the review's diff, given, against git's whole diff raw
// (rcSplitCommitDiff): the unreviewable files are left out first, then the
// rest is cut to size.
func rcReviewDiffCut(raw, given string) rcDiffCut {
	reviewable := rcDropUnreviewable(raw)
	cut := rcDiffCutOf(rcDiffCutReview, reviewable, given)
	kept, _ := rcSplitDiff(reviewable)
	rawFiles, _ := rcSplitDiff(raw)
	for _, file := range rawFiles {
		if !slices.Contains(kept, file) {
			cut.Unreviewable = append(cut.Unreviewable, file)
		}
	}
	return cut
}

// inputs records the author context the stages read and the review's diff
// cut.
func (t *rcTrace) inputs(authorContext string, cut rcDiffCut) {
	if t == nil {
		return
	}
	t.authorContext, t.diffCuts = authorContext, []rcDiffCut{cut}
}

// coverageGate records the gate's pass and the first pass's bullets, which
// tell the bullets it added (rcTrace.proposeDraft).
func (t *rcTrace) coverageGate(record rcCoverageGateRecord, firstPass []string) {
	if t == nil {
		return
	}
	t.gate, t.firstPass = &record, firstPass
}

// mainPass is the main finder's pass that wrote item, and records the gate's
// additions: the gate's when its answer replaced the first pass's and the
// first pass had no such bullet.
func (t *rcTrace) mainPass(item string) string {
	if t.gate == nil || !t.gate.Adopted {
		return rcPassFirst
	}
	key := rcFinderKeyOnly(item)
	for _, first := range t.firstPass {
		if rcFinderKeyOnly(first) == key {
			return rcPassFirst
		}
	}
	t.gate.Added++
	return rcPassCoverageGate
}

// firstPassOnly records the first pass's bullets the gate's answer, items,
// left out.
func (t *rcTrace) firstPassOnly(items []string) {
	if t.gate == nil || !t.gate.Adopted {
		return
	}
	kept := map[string]bool{}
	for _, item := range items {
		kept[rcFinderKeyOnly(item)] = true
	}
	for _, first := range t.firstPass {
		if !kept[rcFinderKeyOnly(first)] {
			t.gate.FirstPassOnly = append(t.gate.FirstPassOnly, first)
		}
	}
}

// grouping records what the grouping did.
func (t *rcTrace) grouping(done rcGrouping) {
	if t == nil {
		return
	}
	t.grouped, t.groupAnswer = done.Folds, done.Answer
}

// annotateInputs writes what the stages were given and answered into res.
func (t *rcTrace) annotateInputs(res *rcChallengeResult, grouped map[int]int) {
	res.AuthorContext = t.authorContext
	res.DiffCuts = append([]rcDiffCut(nil), t.diffCuts...)
	if selection := res.Selection; selection != nil {
		selection.Answer = selection.answer
		if selection.diffCut != nil {
			res.DiffCuts = append(res.DiffCuts, *selection.diffCut)
		}
	}
	res.CoverageGate = t.gate
	if t.groupAnswer != "" {
		record := &rcGroupingRecord{Answer: t.groupAnswer}
		for repeat, into := range grouped {
			record.Folded = append(record.Folded, rcGroupedPair{Repeat: repeat, Into: into})
		}
		slices.SortFunc(record.Folded, func(first, second rcGroupedPair) int { return first.Repeat - second.Repeat })
		res.Grouping = record
	}
}

// nameCalls names each call's candidates and allegations from its subject,
// and lists on each allegation the fact-check calls that checked it.
func (t *rcTrace) nameCalls(callLog *rcCallLog, res *rcChallengeResult) {
	if t == nil || callLog == nil || res == nil {
		return
	}
	exact := map[string]int{}
	for _, allegation := range res.Allegations {
		for _, text := range []string{allegation.Issue, rcCheckText(allegation)} {
			if _, ok := exact[text]; !ok {
				exact[text] = allegation.ID
			}
		}
	}
	byKey := rcAllegationIndex(res, t.merges)
	allegationOf := func(issue string) int {
		if id, ok := exact[issue]; ok {
			return id
		}
		return byKey(issue)
	}
	ofAllegation := map[int][]string{}
	for _, allegation := range res.Allegations {
		ofAllegation[allegation.ID] = allegation.Candidates
	}
	checkedBy := map[int][]int{}
	callLog.name(func(id int, stage string, subject rcCallSubject) ([]string, []int) {
		var candidates []string
		var allegations []int
		switch {
		case subject.Finder != "":
			for _, candidate := range t.candidates {
				if candidate.finder == subject.Finder && (subject.Pass == "" || candidate.pass == subject.Pass) {
					candidates = append(candidates, candidate.id)
				}
			}
		case subject.Sweep != "":
			for _, candidate := range t.candidates {
				if strings.HasPrefix(candidate.id, subject.Sweep+"-") {
					candidates = append(candidates, candidate.id)
				}
			}
		case len(subject.Issues) > 0:
			for _, issue := range subject.Issues {
				if allegation := allegationOf(issue); allegation != 0 && !slices.Contains(allegations, allegation) {
					allegations = append(allegations, allegation)
				}
			}
		default:
			allegations = subject.Allegations
		}
		for _, allegation := range allegations {
			candidates = append(candidates, ofAllegation[allegation]...)
			if stage == rcStageFactcheck || stage == rcStageQuickFactcheck {
				checkedBy[allegation] = append(checkedBy[allegation], id)
			}
		}
		return candidates, allegations
	})
	for i := range res.Allegations {
		res.Allegations[i].CheckCalls = checkedBy[res.Allegations[i].ID]
	}
}
