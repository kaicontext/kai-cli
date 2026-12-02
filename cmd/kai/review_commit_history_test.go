package main

import (
	"bytes"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/kaicontext/kai-engine/finding"
)

// The bullets of rcHistoryScenario, one per place a history can end.
const (
	rcHistPublished   = "a.go:3 — the published defect"
	rcHistRefuted     = "a.go:5 — the check refutes this one"
	rcHistRankCut     = "a.go:7 — the selection leaves this one out"
	rcHistGateHeld    = "a.go:90 — the gate withholds this one"
	rcHistGrouped     = "a.go:4 — a repeat the grouping folds"
	rcHistSpeculative = "a.go:9 — breaks if a caller is ever added"
	rcHistSweepKept   = "a.go:11 — a sweep guess the check cannot settle"
	rcHistRepeat      = "a.go:3 — the published defect, again (severity: high)"
	rcHistSpecialist  = "b.go:1 — never merged | trigger: x | evidence: b.go:1"
)

// rcHistoryScenario runs the recorder over a review in which one candidate
// ends at each place a history can end, and returns the trace and the
// annotated, finished result.
func rcHistoryScenario(t *testing.T) (*rcTrace, *rcChallengeResult) {
	t.Helper()
	trace := newRcTrace(rcTraceFiles(map[string][]string{"a.go": strings.Split(strings.Repeat("code\n", 12), "\n")}))
	draftIssues := []string{rcHistPublished, rcHistRefuted, rcHistRankCut, rcHistGateHeld, rcHistGrouped, rcHistSpeculative}
	draft := rcTestReview(draftIssues...)
	trace.proposeDraft(rcFinderMain, "main-model", rcIssuesOf(draft), false)

	// The second finder repeats the published defect: merged.
	trace.propose(rcFinderSecond, "finder2-model", []string{rcHistRepeat})
	merged, matched := rcDraftWithSweepMatched(draft, []string{rcHistRepeat})
	trace.draftMerge(rcMergeStepFinder2, draft, []string{rcHistRepeat}, nil, matched, nil, rcFinderSecond)
	draft = merged

	// A specialist proposes after there is nothing to merge into: no draft.
	trace.propose(rcStageSpecLogic, "spec-model", []string{rcHistSpecialist})

	// The sweep writes a bullet with no location (its parser drops it) and
	// a guess that joins the draft.
	sweep := rcSweepResult{}
	for i, bullet := range rcSweepBullets("ISSUES:\n- no location at all\n- "+rcHistSweepKept+"\n", map[string]bool{"a.go": true}) {
		sweep.Proposals = append(sweep.Proposals, rcSweepProposal{ID: "sweep-c1-" + string(rune('1'+i)), Model: "sweep-model", Chunk: 1, rcSweepBullet: bullet})
		if bullet.Item != "" {
			sweep.Issues = append(sweep.Issues, bullet.Item)
		}
	}
	rcCreditSweep(&sweep, rcFinderSweep)
	trace.sweepProposals(sweep)
	merged, matched = rcDraftWithSweepMatched(draft, sweep.Issues)
	trace.draftMerge(rcMergeStepSweep, draft, sweep.Issues, nil, matched, sweep.By, rcFinderSweep)

	// The check: the speculative bullet is dropped first.
	speculative := rcAllegationResult{Issue: rcHistSpeculative, Status: rcStatusRefuted, Reason: "hypothetical trigger: a caller nobody wrote"}
	trace.speculative([]rcAllegationResult{speculative})
	checked := func(id int, issue, status string) rcAllegationResult {
		return rcAllegationResult{ID: id, Issue: issue, Status: status, Reason: "the check's reason",
			record: rcStageRecord{CheckVerdict: status, CheckReason: "the check's reason"}}
	}
	res := &rcChallengeResult{match: finding.MatchPartial, proposed: finding.ReadinessSmallFixes, Allegations: []rcAllegationResult{
		checked(1, rcHistPublished, rcStatusSupported),
		checked(2, rcHistRefuted, rcStatusRefuted),
		checked(3, rcHistRankCut, rcStatusSupported),
		checked(4, rcHistGateHeld, rcStatusSupported),
		checked(5, rcHistGrouped, rcStatusSupported),
		checked(6, rcHistSweepKept, rcStatusUnresolved),
	}}
	speculative.ID = 7
	res.Allegations = append(res.Allegations, speculative)
	rcWithholdUnsettledSweep(res, sweep.Issues)
	rank := rcRankAnswer{Publish: []int{1, 4, 5}, Skip: map[int]string{3: "a nit"}}
	rcMarkRank(res, rank, 3)
	rcApplyRank(res, rank, 3)
	rcPublishGate(res, gateRepoFor("a.go", 3, 11), false)
	trace.grouping(rcGrouping{Folds: []rcGroupFold{{Repeat: rcHistGrouped, Into: rcHistPublished}}, Answer: "2 = 1"})
	trace.annotate(res, nil)
	for _, allegation := range res.Allegations {
		if allegation.Status == rcStatusSupported && allegation.GroupedInto == 0 {
			trace.published(allegation.Issue, allegation.Issue, finding.Claim{Resolved: true})
		}
	}
	trace.finish(res)
	return trace, res
}

// gateRepoFor is a repository whose change touched path's lines from to to.
func gateRepoFor(path string, from, to int) *rcRepo {
	return &rcRepo{changed: map[string][][2]int{path: {{from, to}}}}
}

// Every candidate's history ends where the review stopped it, in a final
// event, and the accounting adds up.
func TestTraceHistoryEndsWhereEachStageStopsIt(t *testing.T) {
	_, res := rcHistoryScenario(t)
	want := map[string]string{
		"main-1":       rcEndPublished,
		"main-2":       rcEventFactCheck,
		"main-3":       rcEventRank,
		"main-4":       rcEventGate,
		"main-5":       rcEventGrouped,
		"main-6":       rcEventSpeculative,
		"finder2-1":    rcEventMerged,
		"spec_logic-1": rcEventNoDraft,
		"sweep-c1-1":   rcEventParser,
		"sweep-c1-2":   rcEventWithheld,
	}
	if len(res.Trace) != len(want) {
		t.Fatalf("%d candidates, want %d: %+v", len(res.Trace), len(want), res.Trace)
	}
	for _, candidate := range res.Trace {
		if candidate.End != want[candidate.ID] {
			t.Errorf("%s ends at %q, want %q; history %+v", candidate.ID, candidate.End, want[candidate.ID], candidate.Events)
		}
		if first := candidate.Events[0]; first.Stage != rcEventProposed || first.After == "" {
			t.Errorf("%s's history does not start with its proposal: %+v", candidate.ID, first)
		}
		last := candidate.Events[len(candidate.Events)-1]
		finals := 0
		for _, event := range candidate.Events {
			if event.Stage == rcEventFinal {
				finals++
			}
		}
		if last.Stage != rcEventFinal || finals != 1 {
			t.Errorf("%s's history does not end in exactly one final event: %+v", candidate.ID, candidate.Events)
		}
	}
	if acc := res.TraceAccounting; acc == nil || !acc.OK || acc.Proposed != 10 || acc.DroppedByParser != 1 || acc.Merged != 1 || acc.NoDraft != 1 || acc.Allegations != 7 {
		t.Errorf("accounting = %+v, want 10 = 1 parser + 1 merged + 1 no draft + 7 allegations", acc)
	}
}

// A candidate merged before the check is among its allegation's candidates,
// and its history ends in the merge.
func TestTraceMergedCandidateBelongsToItsAllegation(t *testing.T) {
	_, res := rcHistoryScenario(t)
	var published rcAllegationResult
	for _, allegation := range res.Allegations {
		if allegation.ID == 1 {
			published = allegation
		}
	}
	if !reflect.DeepEqual(published.Candidates, []string{"main-1", "finder2-1"}) {
		t.Errorf("allegation 1's candidates = %q, want main-1 then finder2-1", published.Candidates)
	}
	for _, candidate := range res.Trace {
		if candidate.ID != "finder2-1" {
			continue
		}
		merge := candidate.Events[len(candidate.Events)-2]
		if candidate.Allegation != 1 || merge.Stage != rcEventMerged || merge.Action != "merged into main-1" {
			t.Errorf("finder2-1: allegation %d, last stage before final %+v", candidate.Allegation, merge)
		}
	}
}

// The check's stage events are read off the allegation in the order the
// stages ran, with the cited lines' text.
func TestTraceCheckEventsFollowTheStages(t *testing.T) {
	nine := 9
	allegation := rcAllegationResult{ID: 3, Issue: "a.go:3 — x", Status: rcStatusSupported, Rank: "publish", rankPos: 2, DuplicateOf: 1,
		Evidence: []rcCitationRef{{Source: 2, LineStart: 4, LineEnd: 5, Coord: rcCoordRows, text: "x := y\nreturn x"}},
		Original: &rcOriginalWording{Issue: "a.go:3 — the check's words"},
		record: rcStageRecord{CheckVerdict: rcStatusRefuted, CheckReason: "why", Confidence: &nine, CheckImpact: "high", CheckBatch: 2, CheckBatches: 3,
			Scored:    &rcScoreChange{From: rcStatusRefuted, To: rcStatusSupported, Bar: 5, Impact: "high"},
			voteGroup: []int{1, 3}, Gate: &rcGateRecord{Pass: rcGatePassMain, Rule: rcGateRuleNone}}}
	events := rcAllegationEvents(allegation, &rcSelectionRecord{Cap: 4}, false)
	var stages []string
	for _, event := range events {
		stages = append(stages, event.Stage)
	}
	want := []string{rcEventFactCheck, rcEventScored, rcEventVotes, rcEventRank, rcEventGate, rcEventReworded}
	if !reflect.DeepEqual(stages, want) {
		t.Fatalf("stages = %q, want %q", stages, want)
	}
	check := events[0].Details
	evidence, _ := check["evidence"].([]map[string]any)
	if check["batch"] != "2 of 3" || check["confidence"] != 9 || check["duplicateOf"] != 1 || len(evidence) != 1 || evidence[0]["text"] != "x := y\nreturn x" {
		t.Errorf("fact-check details = %+v", check)
	}
	if events[3].Details["cap"] != 4 || events[3].Details["position"] != 2 {
		t.Errorf("rank details = %+v", events[3].Details)
	}
	if long := rcCitedText(strings.Repeat("line\n", 60)); strings.Count(long, "\n") != rcMaxCitedLines {
		t.Errorf("cited text keeps %d lines, want at most %d and a note", strings.Count(long, "\n"), rcMaxCitedLines)
	}
}

// A second check's history keeps the first check's score in its own event,
// and the second check's score in the next.
func TestTraceFirstCheckEventKeepsItsScore(t *testing.T) {
	firstConfidence, secondConfidence := 7, 2
	allegation := rcAllegationResult{ID: 1, Issue: "a.go:3 — x", Status: rcStatusRefuted,
		record: rcStageRecord{CheckVerdict: rcStatusRefuted, CheckReason: "second why", Confidence: &secondConfidence, CheckImpact: "medium",
			FirstCheck: &rcCheckVerdict{Verdict: rcStatusSupported, Reason: "first why", Confidence: &firstConfidence, Impact: "high",
				Finding: "first finding", Evidence: []rcCitationRef{{Source: 1, LineStart: 3, LineEnd: 4, Coord: rcCoordRows}}}}}
	events := rcAllegationEvents(allegation, nil, false)
	if len(events) < 2 || events[0].Stage != rcEventFactCheck || events[1].Stage != rcEventFactCheck {
		t.Fatalf("events = %+v, want the first check, then the second", events)
	}
	first, second := events[0], events[1]
	evidence, _ := first.Details["evidence"].([]map[string]any)
	if first.Action != rcStatusSupported || first.Details["confidence"] != firstConfidence || first.Details["impact"] != "high" ||
		first.Details["finding"] != "first finding" || len(evidence) != 1 {
		t.Errorf("first check event = %+v, want supported at confidence 7, high impact, with its finding and evidence", first)
	}
	if second.Action != rcStatusRefuted || second.Details["confidence"] != secondConfidence || second.Details["impact"] != "medium" {
		t.Errorf("second check event = %+v, want refuted at confidence 2, medium impact", second)
	}
}

// The sweep's parser says why it drops a bullet, and keeps what it kept.
func TestSweepBulletsSayWhyTheParserDropsOne(t *testing.T) {
	text := "ISSUES:\n- no location here\n- c.go:1 — a file the change does not touch\n- a.go:4 — this line is fine, no defect here\n- nit: a.go:5 — typo\n- a.go:6 — real\n- (none)\n"
	got := rcSweepBullets(text, map[string]bool{"a.go": true})
	want := []rcSweepBullet{
		{Text: "no location here", Dropped: rcSweepDropNoLocation},
		{Text: "c.go:1 — a file the change does not touch", Dropped: rcSweepDropUnchanged},
		{Text: "a.go:4 — this line is fine, no defect here", Dropped: rcSweepDropRetracted},
		{Text: "nit: a.go:5 — typo", Item: "nit: a.go:5 — typo"},
		{Text: "a.go:6 — real", Item: "a.go:6 — real"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("bullets =\n%+v\nwant\n%+v", got, want)
	}
}

// An allegation no candidate became breaks the accounting, and the review
// says so in its log and its bundle.
func TestTraceAccountingLogsAMismatch(t *testing.T) {
	trace := newRcTrace(nil)
	trace.proposeDraft(rcFinderMain, "m", []string{"a.go:1 — x"}, false)
	res := &rcChallengeResult{Allegations: []rcAllegationResult{
		{ID: 1, Issue: "a.go:1 — x", Status: rcStatusRefuted, Reason: "no", record: rcStageRecord{CheckVerdict: rcStatusRefuted}},
		{ID: 2, Issue: "a.go:2 — no finder wrote this", Status: rcStatusRefuted, Reason: "no", record: rcStageRecord{CheckVerdict: rcStatusRefuted}},
	}}
	trace.annotate(res, nil)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = write
	trace.finish(res)
	os.Stderr = stderr
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	logged, _ := io.ReadAll(read)
	if acc := res.TraceAccounting; acc == nil || acc.OK || !reflect.DeepEqual(acc.Orphans, []int{2}) {
		t.Errorf("accounting = %+v, want not ok with allegation 2 an orphan", acc)
	}
	if !bytes.Contains(logged, []byte("accounting does not add up")) || !bytes.Contains(logged, []byte("no candidate for allegation(s) [2]")) {
		t.Errorf("log = %q, want the mismatch named", logged)
	}
}
