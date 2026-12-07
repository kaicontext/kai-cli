package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kaicontext/kai-engine/finding"
	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"
)

// rcTraceKeys are the keys the stage record adds: on each allegation, and on
// the challenge record.
var (
	rcTraceAllegationKeys = []string{"checkVerdict", "checkReason", "confidence", "checkImpact", "firstCheck",
		"scored", "rankPosition", "gate", "groupedInto", "mergedRepeats", "candidates", "checkBatch", "checkBatches", "checkCalls"}
	rcTraceChallengeKeys = []string{"merges", "trace", "traceAccounting", "authorContext", "diffCuts", "coverageGate", "grouping"}
	// rcTraceBundleKeys are the keys it adds to the bundle itself.
	rcTraceBundleKeys = []string{"calls"}
)

// rcTracedReview runs the fake grounded review, with or without the trace,
// and returns its model calls in a stable order and its bundle.
func rcTracedReview(t *testing.T, trace bool) ([]rcFakeCall, map[string]any) {
	t.Helper()
	env := map[string]string{}
	if trace {
		env["KAI_REVIEW_TRACE"] = "1"
	}
	return rcFakeReviewWith(t, env)
}

// rcFakeReviewWith runs the fake grounded review with env set, and returns
// its model calls in a stable order and its bundle.
func rcFakeReviewWith(t *testing.T, env map[string]string) ([]rcFakeCall, map[string]any) {
	t.Helper()
	server := newRcFakeModelServer(t, rcFakeScenario{Main: "review"})
	server.root = rcFakeRepo(t)
	rcFakeReviewEnv(t, server, "z-ai/glm-5.2", nil)
	for key, value := range env {
		t.Setenv(key, value)
	}
	out, err := rcFakeRunReview(t)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	var bundle map[string]any
	if err := json.Unmarshal([]byte(out), &bundle); err != nil {
		t.Fatalf("bundle: %v\n%s", err, out)
	}
	return rcSortedCalls(server.Calls()), bundle
}

// rcWithoutTrace deletes the stage record's keys from a bundle and reports
// whether there were any.
func rcWithoutTrace(bundle map[string]any) bool {
	found := false
	for _, key := range rcTraceBundleKeys {
		if _, ok := bundle[key]; ok {
			found = true
			delete(bundle, key)
		}
	}
	challenge, _ := bundle["challenge"].(map[string]any)
	for _, key := range rcTraceChallengeKeys {
		if _, ok := challenge[key]; ok {
			found = true
			delete(challenge, key)
		}
	}
	if selection, ok := challenge["selection"].(map[string]any); ok {
		if _, ok := selection["answer"]; ok {
			found = true
			delete(selection, "answer")
		}
	}
	allegations, _ := challenge["allegations"].([]any)
	for _, allegation := range allegations {
		fields, _ := allegation.(map[string]any)
		for _, key := range rcTraceAllegationKeys {
			if _, ok := fields[key]; ok {
				found = true
				delete(fields, key)
			}
		}
	}
	return found
}

// With KAI_REVIEW_TRACE=1 a review makes the same model calls and publishes
// the same findings, text, order and verdicts; the bundle only gains the
// stage record. Without it, the bundle has none of it
// (TestReviewWithNoNewSettingsMatchesMain compares that bundle with main's).
func TestReviewTraceAddsOnlyTheRecord(t *testing.T) {
	// Each review in its own subtest: a review sets process-wide state its
	// cleanup puts back.
	var offCalls, onCalls []rcFakeCall
	var off, on map[string]any
	t.Run("off", func(t *testing.T) { offCalls, off = rcTracedReview(t, false) })
	t.Run("on", func(t *testing.T) { onCalls, on = rcTracedReview(t, true) })
	if off == nil || on == nil {
		t.FailNow()
	}
	if !reflect.DeepEqual(offCalls, onCalls) {
		t.Errorf("the trace changed the model calls:\noff: %+v\non:  %+v", offCalls, onCalls)
	}
	if rcWithoutTrace(off) {
		t.Error("a review without KAI_REVIEW_TRACE wrote stage-record fields")
	}
	merges := on["challenge"].(map[string]any)["merges"].(map[string]any)
	accounting := on["challenge"].(map[string]any)["traceAccounting"].(map[string]any)
	tracedJSON, _ := json.Marshal(on)
	if !rcWithoutTrace(on) {
		t.Fatal("a review with KAI_REVIEW_TRACE=1 wrote no stage record")
	}
	offJSON, _ := json.Marshal(off)
	onJSON, _ := json.Marshal(on)
	if string(offJSON) != string(onJSON) {
		t.Errorf("with the record taken out, the traced bundle differs:\noff: %s\non:  %s", offJSON, onJSON)
	}
	// The fake finders and sweep all propose both seeded bugs: the second
	// finder's and the sweep's repeats merge into the main finder's bullets.
	counts := merges["counts"].(map[string]any)
	if counts[rcMergeStepFinder2] != 2.0 || counts[rcMergeStepSweep] != 2.0 {
		t.Errorf("merge counts = %v, want 2 from the second finder and 2 from the sweep", counts)
	}
	for _, merge := range merges["merged"].([]any) {
		record := merge.(map[string]any)
		if record["intoId"] == nil || record["lineText"] == "" || record["text"] == "" || record["into"] == "" || record["candidate"] == nil {
			t.Errorf("merge record missing its target, line, texts or candidate: %v", record)
		}
	}
	// Six bullets proposed (two by each finder and the sweep), four merged,
	// two allegations; and the viewer reads the bundle.
	if accounting["ok"] != true || accounting["proposed"] != 6.0 || accounting["merged"] != 4.0 || accounting["allegations"] != 2.0 {
		t.Errorf("accounting = %v", accounting)
	}
	path := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(path, tracedJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	if shown := rcShowTraceText(t, path, rcTraceQuery{ID: 1}); !strings.Contains(shown, "candidates: main-1, finder2-1, sweep-c1-1") || !strings.Contains(shown, "published at calc/calc.go:5") {
		t.Errorf("review-trace --id 1 on the review's bundle:\n%s", shown)
	}
}

// A file's lines, for a trace that reads the reviewed commit.
func rcTraceFiles(files map[string][]string) func(string) ([]string, bool) {
	return func(path string) ([]string, bool) {
		lines, ok := files[path]
		return lines, ok
	}
}

// The check's own verdict and reason survive the selection step cutting the
// finding: Status and Reason say what was published, the record what the
// check said. The position in the selection's answer is kept too.
func TestTraceKeepsTheCheckReasonOfAFindingTheSelectionCut(t *testing.T) {
	confidence := 8
	answer := rcChallengeAnswer{IntentMatch: "partial", MergeReady: 3, Checks: []rcIssueCheck{
		{Issue: rcFalseCDIssue, Verdict: "supported", Reason: "the cd runs first", Finding: "f1", Evidence: []rcCheckEvidence{{Source: 1, LineStart: 1, LineEnd: 1}}, Confidence: &confidence, Impact: "low"},
		{Issue: rcEscapeIssue, Verdict: "supported", Reason: "quotes expand", Finding: "f2", Evidence: []rcCheckEvidence{{Source: 2, LineStart: 1, LineEnd: 1}}},
	}}
	res, _, err := rcValidateChallenge(rcTestAnswer(t, answer), rcCDIssues, nil, rcCDSources)
	if err != nil {
		t.Fatal(err)
	}
	rank := rcRankAnswer{Publish: []int{2}, Skip: map[int]string{1: "a nit"}}
	rcMarkRank(res, rank, 3)
	rcApplyRank(res, rank, 3)
	newRcTrace(nil).annotate(res, nil)
	byID := map[int]rcAllegationResult{}
	for _, allegation := range res.Allegations {
		byID[allegation.ID] = allegation
	}
	cut := byID[1]
	if cut.Status != rcStatusRefuted || !strings.HasPrefix(cut.Reason, rcSelectionSkipPrefix) {
		t.Fatalf("the selection did not cut allegation 1: %+v", cut)
	}
	if cut.CheckVerdict != rcStatusSupported || cut.CheckReason != "the cd runs first" {
		t.Errorf("cut allegation's check = %q %q, want supported and the check's reason", cut.CheckVerdict, cut.CheckReason)
	}
	if cut.Confidence == nil || *cut.Confidence != 8 || cut.CheckImpact != "low" {
		t.Errorf("cut allegation's score = %v %q, want 8 low", cut.Confidence, cut.CheckImpact)
	}
	if kept := byID[2]; kept.RankPosition != 1 || kept.Confidence != nil {
		t.Errorf("published allegation: rank position %d, confidence %v; want 1 and none (the check gave none)", kept.RankPosition, kept.Confidence)
	}
}

// A status the check's score changed is recorded with the bar it cleared.
func TestTraceRecordsTheScoreChange(t *testing.T) {
	nine := 9
	answer := rcCDChecks()
	answer.Checks[0].Confidence, answer.Checks[0].Impact = &nine, "high"
	res, _, err := rcValidateChallenge(rcTestAnswer(t, answer), rcCDIssues, nil, rcCDSources)
	if err != nil {
		t.Fatal(err)
	}
	promoted := res.Allegations[0]
	want := &rcScoreChange{From: rcStatusRefuted, To: rcStatusSupported, Bar: 5, Impact: "high"}
	if promoted.Status != rcStatusSupported || !reflect.DeepEqual(promoted.record.Scored, want) {
		t.Errorf("status %s, score change %+v; want supported and %+v", promoted.Status, promoted.record.Scored, want)
	}
	if promoted.record.CheckVerdict != rcStatusRefuted {
		t.Errorf("check verdict = %q, want the check's own refuted", promoted.record.CheckVerdict)
	}
	if res.Allegations[1].record.Scored != nil {
		t.Errorf("an unchanged status recorded a score change: %+v", res.Allegations[1].record.Scored)
	}
}

// The gate records, for every allegation it tests, the rule that decided,
// the cited line nearest the change, the changed line nearest that, and the
// distance between; and it counts a single-vote hold whose defect two
// finders proposed. Votes count linked allegations here: counting one per
// finder (the default, rcFinderVotesOn) gives a defect two finders proposed
// two votes, so no such hold is left to count.
func TestTraceRecordsWhatTheGateTested(t *testing.T) {
	t.Setenv("KAI_REVIEW_FINDER_VOTES", "0")
	res := gateFixture()
	ledger := newRcFinderLedger()
	ledger.add("a.go:12 — raised once", rcFinderMain, rcFinderSweep)
	rcRecordProposers(res, ledger)
	rcPublishGate(res, gateRepo(), true)
	newRcTrace(nil).annotate(res, ledger)
	distance := func(lines int) *int { return &lines }
	want := map[int]*rcGateRecord{
		1: {Pass: rcGatePassMain, Rule: rcGateRuleNone, Path: "a.go", Line: 11, NearestChanged: 11, Distance: distance(0), Votes: 3, DistanceRule: true, SingleVoteRule: true},
		4: {Pass: rcGatePassMain, Rule: rcGateRuleSingleVote, Path: "a.go", Line: 12, NearestChanged: 12, Distance: distance(0), Votes: 1, DistanceRule: true, SingleVoteRule: true},
		5: {Pass: rcGatePassMain, Rule: rcGateRuleDistance, Path: "a.go", Line: 40, NearestChanged: 12, Distance: distance(28), Votes: 1, DistanceRule: true, SingleVoteRule: true},
		// Its lead location is in a file the change did not touch; its
		// "(also: …)" one is three lines from the change.
		6: {Pass: rcGatePassMain, Rule: rcGateRuleSingleVote, Path: "a.go", Line: 15, NearestChanged: 12, Distance: distance(3), Votes: 1, DistanceRule: true, SingleVoteRule: true},
	}
	for _, allegation := range res.Allegations {
		if wantGate, tested := want[allegation.ID]; tested != (allegation.Gate != nil) || (tested && !reflect.DeepEqual(allegation.Gate, wantGate)) {
			t.Errorf("allegation %d gate = %+v, want %+v", allegation.ID, allegation.Gate, wantGate)
		}
	}
	if got := res.Merges.SingleVoteHeldMultiFinder; got != 1 {
		t.Errorf("single-vote holds with 2+ finders = %d, want 1 (allegation 4)", got)
	}
}

// The fallback and the refill are marked on the allegation they kept.
func TestTraceMarksTheGatesFallbackAndRefill(t *testing.T) {
	t.Setenv("KAI_REVIEW_REFILL", "1")
	t.Setenv("KAI_REVIEW_VOTE_BYPASS", "0")
	cutReason := rcSelectionSkipPrefix + "outside the 3 most important defects of this change"
	refill := &rcChallengeResult{match: finding.MatchPartial, proposed: finding.ReadinessSmallFixes, Allegations: []rcAllegationResult{
		{ID: 1, Issue: "a.go:11 — kept", Status: rcStatusSupported},
		{ID: 2, Issue: "a.go:40 — far from the change", Status: rcStatusSupported},
		{ID: 3, Issue: "a.go:12 — cut by the cap", Status: rcStatusRefuted, Reason: cutReason, keptReason: "the check's reason", rankPos: 4},
	}}
	rcPublishGate(refill, gateRepo(), false)
	back := refill.Allegations[2]
	if back.Status != rcStatusSupported || back.record.Gate == nil || back.record.Gate.Pass != rcGatePassRefill || !back.record.Gate.Restored {
		t.Errorf("refilled allegation: %s, gate %+v; want supported, restored by the refill", back.Status, back.record.Gate)
	}

	fallback := &rcChallengeResult{match: finding.MatchPartial, proposed: finding.ReadinessSmallFixes, Allegations: []rcAllegationResult{
		{ID: 1, Issue: "a.go:40 — far from the change", Status: rcStatusSupported},
	}}
	rcPublishGate(fallback, gateRepo(), false)
	kept := fallback.Allegations[0]
	if kept.Status != rcStatusSupported || kept.record.Gate == nil || kept.record.Gate.Rule != rcGateRuleDistance || !kept.record.Gate.Fallback {
		t.Errorf("fallback allegation: %s, gate %+v; want supported, withheld by distance, kept as the fallback", kept.Status, kept.record.Gate)
	}
}

// The second finder's merge records the repeat it dropped, with both texts,
// both locations, the dropped line's code and the words they share; and a
// near miss: the same words at another line of the same file, which it added.
func TestTraceRecordsTheSecondFindersMerge(t *testing.T) {
	trace := newRcTrace(rcTraceFiles(map[string][]string{"a.go": strings.Split(strings.Repeat("x\n", 9)+"\tu := session.User()\n", "\n")}))
	ledger := newRcFinderLedger()
	ledger.addAll(rcIssuesOf(findersDraft), rcFinderMain)
	trace.proposeDraft(rcFinderMain, "m1", rcIssuesOf(findersDraft), false)
	repeat := "a.go:10 — dereferences the session user after expiry without a nil check (severity: high)"
	near := "a.go:14 — the session user is dereferenced without a nil check after expiry"
	merged := rcWithSecondFinder(findersDraft, rcFinderResult{Raw: "x", Issues: []string{repeat, near, "b.go:3 — a new defect"}}, ledger, trace)
	issues := rcIssuesOf(merged)
	if len(issues) != 3 {
		t.Fatalf("draft issues = %q", issues)
	}
	res := &rcChallengeResult{}
	for i, is := range issues {
		res.Allegations = append(res.Allegations, rcAllegationResult{ID: i + 1, Issue: is, Status: rcStatusSupported})
	}
	trace.annotate(res, ledger)
	if len(res.Merges.Merged) != 1 {
		t.Fatalf("merges = %+v, want the one repeat", res.Merges.Merged)
	}
	got := res.Merges.Merged[0]
	want := rcMergeRecord{Step: rcMergeStepFinder2, Rule: rcMergeRuleSameLine, Finders: []string{rcFinderSecond},
		Candidate: "finder2-1", Text: repeat, At: "a.go:10", LineText: "\tu := session.User()",
		Into: issues[0], IntoCandidate: "main-1", IntoAt: "a.go:10", IntoID: 1,
		Overlap: 0.86, Shared: []string{"after", "check", "expiry", "session", "user", "without"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("merge record =\n%+v\nwant\n%+v", got, want)
	}
	if repeats := res.Allegations[0].MergedRepeats; !reflect.DeepEqual(repeats, map[string]int{rcMergeStepFinder2: 1}) {
		t.Errorf("merged repeats = %v", repeats)
	}
	if res.Merges.NearMissCount != 1 {
		t.Fatalf("near misses = %+v, want one", res.Merges.NearMisses)
	}
	nm := res.Merges.NearMisses[0]
	if nm.Text != near || nm.At != "a.go:14" || nm.SimilarAt != "a.go:10" || nm.Distance != 4 || nm.Overlap != 1 || nm.ID != 2 || nm.SimilarID != 1 {
		t.Errorf("near miss = %+v", nm)
	}
}

// The specialists' merge names the specialist behind the dropped bullet.
func TestTraceRecordsTheSpecialistsMerge(t *testing.T) {
	trace := newRcTrace(nil)
	bullet := "a.go:10 — the session user is dereferenced without a nil check after expiry | trigger: an expired session | evidence: a.go:10"
	by := map[string][]string{rcFinderKeyOnly(bullet): {rcStageSpecLogic}}
	rcWithSpecialists(findersDraft, []string{bullet}, by, newRcFinderLedger(), trace)
	if len(trace.merges) != 1 {
		t.Fatalf("merges = %+v", trace.merges)
	}
	if got := trace.merges[0]; got.Step != rcMergeStepSpecialists || !reflect.DeepEqual(got.Finders, []string{rcStageSpecLogic}) || got.Overlap != 1 {
		t.Errorf("merge record = %+v", got)
	}
}

// The sweep's merge into the draft records each dropped proposal as the
// sweep wrote it, tags included, although it was matched without them; two
// sweeps' identical proposals record the repeat between them, and the
// allegation counts both merges.
func TestTraceRecordsTheSweepMerges(t *testing.T) {
	first := "a.go:10 — the session user is dereferenced without a nil check after expiry (severity: high)"
	second := "`a.go:10` — The session user is dereferenced without a nil check after expiry (severity: high)"
	firstSweep := rcSweepResult{Issues: []string{first}}
	rcCreditSweep(&firstSweep, rcFinderSweep)
	secondSweep := rcSweepResult{Issues: []string{second}}
	rcCreditSweep(&secondSweep, rcFinderSweep2)
	sw := rcMergeSweeps(firstSweep, secondSweep)
	if len(sw.Merged) != 1 {
		t.Fatalf("between-sweep merges = %+v", sw.Merged)
	}
	if got := sw.Merged[0]; got.Step != rcMergeStepBetweenSweeps || got.Text != second || got.Into != first || !reflect.DeepEqual(got.Finders, []string{rcFinderSweep2}) {
		t.Errorf("between-sweep merge = %+v", got)
	}

	trace := newRcTrace(nil)
	trace.addMerges(sw.Merged)
	proposed := append([]string(nil), sw.Issues...)
	stripped := []string{strings.TrimSpace(rcEarlierTagRe.ReplaceAllString(sw.Issues[0], ""))}
	merged, matched := rcDraftWithSweepMatched(findersDraft, stripped)
	trace.draftMerge(rcMergeStepSweep, findersDraft, stripped, proposed, matched, sw.By, rcFinderSweep)
	res := &rcChallengeResult{Allegations: []rcAllegationResult{{ID: 1, Issue: rcIssuesOf(merged)[0], Status: rcStatusSupported}}}
	trace.annotate(res, nil)
	sweepMerge := res.Merges.Merged[1]
	if sweepMerge.Step != rcMergeStepSweep || sweepMerge.Text != first || sweepMerge.IntoID != 1 || !reflect.DeepEqual(sweepMerge.Finders, []string{rcFinderSweep, rcFinderSweep2}) {
		t.Errorf("sweep merge = %+v", sweepMerge)
	}
	// The repeat between the sweeps merged into the first sweep's proposal,
	// which merged into the draft's bullet: it is followed there.
	if got := res.Merges.Merged[0].IntoID; got != 1 {
		t.Errorf("between-sweep merge's allegation = %d, want 1", got)
	}
	if got := res.Allegations[0].MergedRepeats; !reflect.DeepEqual(got, map[string]int{rcMergeStepBetweenSweeps: 1, rcMergeStepSweep: 1}) {
		t.Errorf("merged repeats = %v", got)
	}
}

// A sweep that proposes one bullet from two chunks keeps it once and records
// the repeat, credited to that sweep.
func TestTraceRecordsASweepsOwnRepeat(t *testing.T) {
	old := rcSweepChunkBytes
	rcSweepChunkBytes = 8
	t.Cleanup(func() { rcSweepChunkBytes = old })
	t.Setenv("KAI_REVIEW_FALLBACK_MODELS", "")
	patches := map[string]string{"a.go": "@@ -1 +1 @@\n-a\n+b\n", "b.go": "@@ -1 +1 @@\n-c\n+d\n"}
	same := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		return rcTextReply("ISSUES:\n- a.go:1 — b is wrong\n"), nil
	}}
	res := rcRunSweep(context.Background(), same, "m", "", []string{"a.go", "b.go"}, patches, nil)
	rcCreditSweep(&res, rcFinderSweep)
	if res.Chunks != 2 || len(res.Issues) != 1 || len(res.Merged) != 1 {
		t.Fatalf("chunks %d, issues %q, merged %+v; want 2 chunks, the bullet once and one repeat", res.Chunks, res.Issues, res.Merged)
	}
	if got := res.Merged[0]; got.Step != rcMergeStepWithinSweep || !reflect.DeepEqual(got.Finders, []string{rcFinderSweep}) || got.Into != res.Issues[0] ||
		got.Candidate != "sweep-c2-1" || got.IntoCandidate != "sweep-c1-1" {
		t.Errorf("within-sweep merge = %+v", got)
	}
}

// The repeat fold before the check records each bullet it folds: the opener
// that marked it and the words it shares with its target, or a sentence
// repeated word for word. The folded bullets' finders come from the ledger.
func TestTraceRecordsTheRepeatFold(t *testing.T) {
	trace := newRcTrace(nil)
	failing := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		return provider.Response{}, context.Canceled
	}}
	verbatim := "the retry loop never resets its backoff counter between separate requests"
	draft := rcTestReview(append(append([]string(nil), rc11059Issues...), "a.go:3 — "+verbatim, "a.go:30 — "+verbatim)...)
	_, _ = rcChallengeReviewWith(context.Background(), failing, "test", draft, nil, nil, nil, trace, nil) // the check fails; the fold before it is what is tested
	if len(trace.merges) != 3 {
		t.Fatalf("folds = %+v, want the two Zoho repeats and the repeated sentence", trace.merges)
	}
	zoho := trace.merges[0]
	if zoho.Step != rcMergeStepRepeat || zoho.Rule != rcMergeRuleOpener || zoho.Opener != "same" || zoho.Into != rc11059Issues[1] ||
		zoho.At != "packages/app-store/zoho-bigin/lib/CalendarService.ts:96" || len(zoho.Shared) < 2 {
		t.Errorf("opener fold = %+v", zoho)
	}
	if got := trace.merges[2]; got.Rule != rcMergeRuleSentence || got.Opener != "" || got.At != "a.go:30" || got.IntoAt != "a.go:3" {
		t.Errorf("sentence fold = %+v", got)
	}
	ledger := newRcFinderLedger()
	ledger.add(rc11059Issues[2], rcFinderSweep2)
	hubspot := rcWithAlso(rc11059Issues[1], []string{"packages/app-store/zoho-bigin/lib/CalendarService.ts:96", "packages/app-store/zohocrm/lib/CalendarService.ts:217"})
	res := &rcChallengeResult{Allegations: []rcAllegationResult{{ID: 1, Issue: hubspot, Status: rcStatusSupported}}}
	trace.annotate(res, ledger)
	if got := res.Merges.Merged[0].Finders; !reflect.DeepEqual(got, []string{rcFinderSweep2}) {
		t.Errorf("folded bullet's finders = %q, want sweep2", got)
	}
	if got := res.Allegations[0].MergedRepeats; !reflect.DeepEqual(got, map[string]int{rcMergeStepRepeat: 2}) {
		t.Errorf("merged repeats = %v", got)
	}
}

// The record stays out of the bundle until annotate puts it there: the
// stages fill it on every review.
func TestStageRecordStaysOutOfTheBundleUntilAnnotated(t *testing.T) {
	res, _, err := rcValidateChallenge(rcTestAnswer(t, rcCDChecks()), rcCDIssues, nil, rcCDSources)
	if err != nil {
		t.Fatal(err)
	}
	rcPublishGate(res, gateRepo(), false)
	before, _ := json.Marshal(res)
	for _, key := range append(append([]string(nil), rcTraceAllegationKeys...), rcTraceChallengeKeys...) {
		if strings.Contains(string(before), `"`+key+`"`) {
			t.Errorf("unannotated result carries %q: %s", key, before)
		}
	}
	var none *rcTrace
	none.annotate(res, nil)
	if after, _ := json.Marshal(res); string(after) != string(before) {
		t.Errorf("a nil trace changed the result:\n%s\n%s", before, after)
	}
}

// review-replay and review-recheck read a traced bundle, and decide on it
// exactly as on the same bundle without the record.
func TestTracedBundleStillReadsInReplayAndRecheck(t *testing.T) {
	plain := gateFixture()
	traced := gateFixture()
	rcPublishGate(plain, gateRepo(), true)
	rcPublishGate(traced, gateRepo(), true)
	newRcTrace(nil).annotate(traced, nil)
	plainJSON, _ := json.Marshal(map[string]any{"challenge": plain})
	tracedJSON, _ := json.Marshal(map[string]any{"challenge": traced})
	if !strings.Contains(string(tracedJSON), `"gate"`) {
		t.Fatal("the traced bundle has no record to read")
	}
	var plainReplay, tracedReplay rcReplayRecord
	var plainRecheck, tracedRecheck rcRecheckRecord
	for _, read := range []struct {
		raw []byte
		to  any
	}{{plainJSON, &plainReplay}, {tracedJSON, &tracedReplay}, {plainJSON, &plainRecheck}, {tracedJSON, &tracedRecheck}} {
		if err := json.Unmarshal(read.raw, read.to); err != nil {
			t.Fatalf("reading a bundle: %v", err)
		}
	}
	if tracedReplay.Challenge.Allegations[0].Gate == nil {
		t.Error("the record did not read back")
	}
	if got, want := rcCheckVerdicts(tracedRecheck.Challenge), rcCheckVerdicts(plainRecheck.Challenge); !reflect.DeepEqual(got, want) {
		t.Errorf("recheck's original verdicts differ: %+v vs %+v", got, want)
	}
	for _, res := range []*rcChallengeResult{plainReplay.Challenge, tracedReplay.Challenge} {
		rcReplayRestore(res)
		rcPublishGate(res, gateRepo(), true)
	}
	for i, fromTraced := range tracedReplay.Challenge.Allegations {
		fromPlain := plainReplay.Challenge.Allegations[i]
		if fromTraced.ID != fromPlain.ID || fromTraced.Status != fromPlain.Status || fromTraced.Reason != fromPlain.Reason || fromTraced.Votes != fromPlain.Votes {
			t.Errorf("replay decided allegation %d differently on the traced bundle: %+v vs %+v", fromTraced.ID, fromTraced, fromPlain)
		}
	}
}

// A second check after a nearby refutation replaces the first check's
// verdict and score; the record keeps the first's. When the second does not
// finish, the check fields are empty and the first is still kept.
func TestTraceKeepsTheFirstCheckAcrossAReconcile(t *testing.T) {
	firstConfidence, secondConfidence := 7, 2
	firstEvidence := []rcCitationRef{{Source: 2, LineStart: 10, LineEnd: 12, Coord: rcCoordRows}}
	first := &rcCheckVerdict{Verdict: rcStatusSupported, Reason: "the cast truncates", Confidence: &firstConfidence, Impact: "high",
		Finding: "the length is cast to u16", Evidence: firstEvidence}
	pair := func() *rcChallengeResult {
		allegations := rcKaiVcsPair()
		confidence := firstConfidence
		allegations[0].Evidence = append([]rcCitationRef(nil), firstEvidence...)
		allegations[0].record = rcStageRecord{CheckVerdict: first.Verdict, CheckReason: first.Reason, Confidence: &confidence, CheckImpact: first.Impact,
			finding: first.Finding}
		return &rcChallengeResult{Allegations: allegations}
	}
	refutes := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		ans := rcChallengeAnswer{Scope: []string{"bundle.rs"}, IntentMatch: "verified", MergeReady: 5,
			Checks: []rcIssueCheck{{Issue: rcTruncIssue, Verdict: "refuted", Reason: "validate rejects it first",
				Evidence: []rcCheckEvidence{{Source: 1, LineStart: 3, LineEnd: 3}}, Confidence: &secondConfidence, Impact: "medium"}}}
		return provider.Response{Parts: []message.ContentPart{message.ToolCall{ID: "c", Name: "submit_review", Input: rcTestAnswer(t, ans)}}}, nil
	}}
	res := pair()
	rcReconcileSiblings(context.Background(), refutes, "test", "Review prose.", res, []rcSource{rcRowSource(rcBundleSrc)}, nil, nil, nil)
	got := res.Allegations[0].record
	if got.CheckVerdict != rcStatusRefuted || got.CheckReason != "validate rejects it first" || !reflect.DeepEqual(got.FirstCheck, first) {
		t.Errorf("after a finished re-check the record is %+v, want the second check's verdict and the first kept", got)
	}
	if got.Confidence == nil || *got.Confidence != secondConfidence || got.CheckImpact != "medium" {
		t.Errorf("after a finished re-check the score is %v, %q; want the second check's, %d and medium", got.Confidence, got.CheckImpact, secondConfidence)
	}
	if raw, err := json.Marshal(got.FirstCheck); err != nil || string(raw) != `{"verdict":"supported","reason":"the cast truncates","confidence":7,"impact":"high","finding":"the length is cast to u16","evidence":[{"source":2,"lineStart":10,"lineEnd":12,"coord":"rows"}]}` {
		t.Errorf("firstCheck is written as %s (%v), want its verdict, reason, confidence, impact, finding and evidence", raw, err)
	}
	fails := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		return provider.Response{}, errors.New("provider down")
	}}
	res = pair()
	rcReconcileSiblings(context.Background(), fails, "test", "Review prose.", res, []rcSource{rcRowSource(rcBundleSrc)}, nil, nil, nil)
	if got := res.Allegations[0].record; got.CheckVerdict != "" || !reflect.DeepEqual(got.FirstCheck, first) {
		t.Errorf("after a failed re-check the record is %+v, want no check verdict and the first kept", got)
	}
}
