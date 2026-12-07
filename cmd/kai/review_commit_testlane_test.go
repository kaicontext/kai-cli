package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaicontext/kai-engine/agent"
)

// The fake test finder's answer: three stated behaviours, one finding that
// keeps the proof contract and one that is generic advice.
const rcFakeTestFinderAnswer = "I read the tests.\n\n" + rcTestFinderMarker + `
CLAIMS:
- Add returns the sum of its arguments | test: calc/calc_test.go:7
- Total adds every element | test: none
- Negative numbers are accepted | test: none
FINDINGS:
- [spec] The description says Total adds every element, and no test passes more than one. | subject: "Total adds every element" | test: calc/calc_test.go:12 | counterexample: range xs[1:] in Total passes every test
- [too-little] Consider adding more tests for edge cases.
`

const rcFakeTestCheckAnswer = rcTestCheckMarker + `
[1] confirmed | importance: high | reason: kai_dependents on calc/total.go lists calc/calc_test.go only, and its one Total case uses a single element
`

// rcTestQtyBullet is the spec's boundary example as the finder writes it.
const rcTestQtyBullet = "[too-little] qty > 50 is new and nothing tests 50. | subject: pricing/discount.go:14 | test: pricing/discount_test.go:22 | counterexample: qty >= 50 passes the tests, which use 10 and 100"

func TestTestFinderOutputListsEachClaimWithItsTestOrNone(t *testing.T) {
	finderAnswer := rcParseTestFinderOutput(rcFakeTestFinderAnswer)
	if finderAnswer.problem != "" {
		t.Fatalf("an answer in the asked form was read as a problem: %s", finderAnswer.problem)
	}
	claims, bullets := finderAnswer.claims, finderAnswer.bullets
	if len(claims) != 3 {
		t.Fatalf("claims = %+v, want three", claims)
	}
	wantTests := []string{"calc/calc_test.go:7", "none", "none"}
	for i, claim := range claims {
		if claim.Claim == "" || claim.Test != wantTests[i] {
			t.Errorf("claim %d = %+v, want test %q", i, claim, wantTests[i])
		}
	}
	if len(bullets) != 2 {
		t.Errorf("bullets = %q, want two", bullets)
	}
}

func TestTestFinderOutputWithoutItsBlockIsNoAnswer(t *testing.T) {
	noBlock := rcParseTestFinderOutput("I ran out of turns reading the tests.")
	if noBlock.problem == "" || !strings.Contains(noBlock.block, "ran out of turns") {
		t.Errorf("prose with no block: problem %q, kept %q, want a problem and the prose kept", noBlock.problem, noBlock.block)
	}
	nothingFound := rcParseTestFinderOutput(rcTestFinderMarker + "\nCLAIMS: none\nFINDINGS: none\n")
	if nothingFound.problem != "" || len(nothingFound.claims) != 0 || len(nothingFound.bullets) != 0 {
		t.Errorf("an empty answer = %+v, want no problem, no claims, no findings", nothingFound)
	}
	if !strings.Contains(nothingFound.block, "FINDINGS: none") {
		t.Errorf("kept answer = %q, want the block as written", nothingFound.block)
	}
}

// An answer block that says nothing about findings, or writes them in a form
// the lane cannot read, is a finder that did not finish, not one that found
// nothing.
func TestAnAnswerBlockTheLaneCannotReadIsAProblem(t *testing.T) {
	for name, answerText := range map[string]string{
		"marker only":       rcTestFinderMarker + "\n",
		"claims only":       rcTestFinderMarker + "\nCLAIMS:\n- totals include tax | test: none\n",
		"numbered findings": rcTestFinderMarker + "\nCLAIMS: none\nFINDINGS:\n1. " + rcTestQtyBullet + "\n",
		"findings inline":   rcTestFinderMarker + "\nCLAIMS: none\nFINDINGS: " + rcTestQtyBullet + "\n",
	} {
		if finderAnswer := rcParseTestFinderOutput(answerText); finderAnswer.problem == "" {
			t.Errorf("%s: read as an answer with %d finding(s) and no problem", name, len(finderAnswer.bullets))
		}
	}
	wrapped := rcParseTestFinderOutput(rcTestFinderMarker + "\nCLAIMS: none\nFINDINGS:\n- " + rcTestQtyBullet + "\n  and a second line of the same bullet\n")
	if wrapped.problem != "" || len(wrapped.bullets) != 1 {
		t.Errorf("a wrapped bullet = %+v, want one finding and no problem", wrapped)
	}
	long := rcParseTestFinderOutput(strings.Repeat("x", 3*rcTestFinderAnswerLimit))
	if kept := len([]rune(long.block)); kept > rcTestFinderAnswerLimit {
		t.Errorf("kept %d characters of an answer with no block, want at most %d", kept, rcTestFinderAnswerLimit)
	}
}

// The finder often closes its block with the marker too. The block is still
// the one before it.
func TestAnAnswerBlockClosedWithTheMarkerIsStillRead(t *testing.T) {
	closed := rcParseTestFinderOutput("Some prose first.\n\n" + rcFakeTestFinderAnswer + "\n" + rcTestFinderMarker + "\n")
	open := rcParseTestFinderOutput(rcFakeTestFinderAnswer)
	if closed.problem != "" || len(closed.claims) != len(open.claims) || len(closed.bullets) != len(open.bullets) || len(closed.bullets) == 0 {
		t.Errorf("closed block: problem %q, %d claim(s), %d finding(s); want the %d and %d of the open block",
			closed.problem, len(closed.claims), len(closed.bullets), len(open.claims), len(open.bullets))
	}
	quotedFirst := rcParseTestFinderOutput("I will end with " + rcTestFinderMarker + " as asked.\n" + rcTestFinderMarker + "\nCLAIMS: none\nFINDINGS: none\n")
	if quotedFirst.problem != "" || len(quotedFirst.bullets) != 0 {
		t.Errorf("marker quoted in prose first: %+v, want the real block read", quotedFirst)
	}
}

func TestTheRecordKeepsTheFindersAnswer(t *testing.T) {
	unreadable := &rcTestScriptedAgents{answers: map[string]string{rcStageSpecTests: rcTestFinderMarker + "\nCLAIMS: none\n"}}
	failed := rcTestRunLane(t, unreadable, rcTestLaneConfig{ClaimsAvailable: true, ChangedPaths: []string{"calc/calc.go"}}, nil)
	if failed.Finder != rcTestFinderFailed || failed.Note == "" || !strings.Contains(failed.FinderAnswer, "CLAIMS: none") || failed.Counts.Published != 0 {
		t.Errorf("unreadable answer: finder %q note %q answer %q counts %+v", failed.Finder, failed.Note, failed.FinderAnswer, failed.Counts)
	}
	nothing := &rcTestScriptedAgents{answers: map[string]string{rcStageSpecTests: rcTestFinderMarker + "\nCLAIMS: none\nFINDINGS: none\n"}}
	ran := rcTestRunLane(t, nothing, rcTestLaneConfig{ClaimsAvailable: true, ChangedPaths: []string{"calc/calc.go"}}, nil)
	if ran.Finder != rcTestFinderRan || ran.Note != "" || !strings.Contains(ran.FinderAnswer, "FINDINGS: none") {
		t.Errorf("empty answer: finder %q note %q answer %q, want ran with the answer kept", ran.Finder, ran.Note, ran.FinderAnswer)
	}
}

func TestClaimsNeedSomethingTheAuthorWrote(t *testing.T) {
	if rcTestClaimsAvailable("", "", "wip", "") {
		t.Error("a one-word commit message with no description was taken as stating a behaviour")
	}
	if !rcTestClaimsAvailable("Reject refunds over the limit", "", "wip", "") {
		t.Error("a pull request title that states a behaviour was not taken as a claim source")
	}
	if !rcTestClaimsAvailable("", "", "wip", "Every handler checks org membership.") {
		t.Error("the maintainers' instructions were not taken as a claim source")
	}
}

func TestBoundaryFindingNamesTheLineTheTestAndTheMissingInput(t *testing.T) {
	finding, kept := rcTestFindingFromBullet(rcTestQtyBullet)
	if !kept {
		t.Fatal("a finding with a subject, a test and a counterexample was dropped")
	}
	if finding.Question != rcTestQuestionTooLittle || finding.Subject != "pricing/discount.go:14" ||
		finding.Test != "pricing/discount_test.go:22" || !strings.Contains(finding.Counterexample, ">= 50") ||
		!strings.Contains(finding.Finding, "nothing tests 50") {
		t.Errorf("finding = %+v", finding)
	}
}

func TestProofContractDropsWhatCannotBeChecked(t *testing.T) {
	for name, bullet := range map[string]string{
		"generic advice":       "[too-little] Consider adding more tests for edge cases.",
		"untagged advice":      "consider adding more tests for edge cases",
		"no counterexample":    "[would-fail] expected comes from the code. | subject: a.go:3 | test: a_test.go:9",
		"empty counterexample": "[would-fail] expected comes from the code. | subject: a.go:3 | test: a_test.go:9 | counterexample: none",
		"no test location":     "[spec] Nothing tests the limit. | subject: \"refunds over the limit are rejected\" | test: none | counterexample: a refund of limit+1 is accepted",
		"no subject":           "[spec] Nothing tests the limit. | test: a_test.go:9 | counterexample: a refund of limit+1 is accepted",
		"unknown question":     "[style] The test name is unclear. | subject: a.go:3 | test: a_test.go:9 | counterexample: n/a",
	} {
		if _, kept := rcTestFindingFromBullet(bullet); kept {
			t.Errorf("%s: kept", name)
		}
	}
	kept, dropped := rcTestContractFilter([]string{"consider adding more tests for edge cases", rcTestQtyBullet})
	if dropped != 1 || len(kept) != 1 || kept[0].ID != 1 {
		t.Errorf("kept=%+v dropped=%d, want the boundary finding as 1 and one dropped", kept, dropped)
	}
}

func rcTestProposals(t *testing.T, count int) []rcTestFinding {
	t.Helper()
	bullets := make([]string, count)
	for i := range bullets {
		bullets[i] = rcTestQtyBullet
	}
	findings, dropped := rcTestContractFilter(bullets)
	if dropped != 0 || len(findings) != count {
		t.Fatalf("setup: kept %d, dropped %d", len(findings), dropped)
	}
	return findings
}

func TestCheckRefutesWithTheTestThatCatchesTheCounterexample(t *testing.T) {
	findings := rcTestProposals(t, 4)
	answered := rcApplyTestCheck(rcTestCheckMarker+`
[1] refuted | test: integration/orders_test.go:88 | reason: the bulk-order case submits qty 50 and asserts no discount
[2] confirmed | importance: low | reason: kai_grep for applyDiscount under test/ finds only discount_test.go
[3] confirmed
`, findings)
	if !answered {
		t.Fatal("an answer with the marker was read as no answer")
	}
	if findings[0].Status != rcTestRefuted || findings[0].CaughtBy != "integration/orders_test.go:88" || !strings.Contains(findings[0].Reason, "qty 50") {
		t.Errorf("refuted finding = %+v, want the catching test cited", findings[0])
	}
	if findings[1].Status != rcTestConfirmed || findings[1].Importance != "low" {
		t.Errorf("confirmed finding = %+v", findings[1])
	}
	if findings[2].Status != rcTestUnverified {
		t.Errorf("a confirmation that does not say where it searched = %q, want unverified", findings[2].Status)
	}
	if findings[3].Status != rcTestUnverified {
		t.Errorf("a finding the check gave no line for = %q, want unverified", findings[3].Status)
	}
	if rcApplyTestCheck("all four look right to me", findings) {
		t.Error("prose with no block was read as verdicts")
	}
}

func rcTestConfirmedFindings(importance ...string) []rcTestFinding {
	findings := make([]rcTestFinding, len(importance))
	for i, level := range importance {
		findings[i] = rcTestFinding{ID: i + 1, Question: rcTestQuestionTooLittle, Finding: "f", Subject: "a.go:1",
			Test: "a_test.go:" + string(rune('1'+i)) + "0", Counterexample: "c", Status: rcTestConfirmed, Importance: level, Source: rcTestSourceFinder}
	}
	return findings
}

func TestFiveConfirmedFindingsPublishThreeAndKeepAllWithTheirRank(t *testing.T) {
	outcome := rcTestLaneOutcome{finder: rcTestFinderRan, findings: rcTestConfirmedFindings("low", "high", "medium", "high", "low"), proposed: 5}
	record := rcAssembleTestReview(outcome, nil, nil, true, nil)
	if record.Counts.Confirmed != 5 || record.Counts.Published != 3 {
		t.Fatalf("counts = %+v, want 5 confirmed, 3 published", record.Counts)
	}
	wantRank := map[int]int{2: 1, 4: 2, 3: 3, 1: 4, 5: 5}
	for _, finding := range record.Findings {
		if finding.Rank != wantRank[finding.ID] {
			t.Errorf("finding %d rank = %d, want %d", finding.ID, finding.Rank, wantRank[finding.ID])
		}
		if finding.Published != (finding.Rank <= rcTestLaneCap) {
			t.Errorf("finding %d: published=%v at rank %d", finding.ID, finding.Published, finding.Rank)
		}
	}
	if got := strings.Count(record.Section, "\n- "); got != 3 {
		t.Errorf("section lists %d finding(s), want 3:\n%s", got, record.Section)
	}
}

func TestAFindingTheDefectReviewPublishesAppearsOnceAsTheDefect(t *testing.T) {
	wouldFailFindings := rcTestConfirmedFindings("high", "high")
	for i := range wouldFailFindings {
		wouldFailFindings[i].Question = rcTestQuestionWouldFail
	}
	outcome := rcTestLaneOutcome{finder: rcTestFinderRan, findings: wouldFailFindings, proposed: 2}
	defects := []rcAllegationResult{
		{ID: 7, Status: rcStatusSupported, Issue: "a_test.go:11 — the test discards the value it calls for, so it cannot fail (severity: medium)"},
		// Refuted, so not published: it folds nothing.
		{ID: 8, Status: rcStatusRefuted, Issue: "a_test.go:20 — asserts the wrong value (severity: medium)"},
	}
	record := rcAssembleTestReview(outcome, nil, defects, true, nil)
	if record.Findings[0].Status != rcTestIsDefect || record.Findings[0].Published || !strings.Contains(record.Findings[0].Reason, "7") {
		t.Errorf("finding beside defect 7 = %+v, want folded into it", record.Findings[0])
	}
	if record.Findings[1].Status != rcTestConfirmed || !record.Findings[1].Published {
		t.Errorf("finding beside a refuted allegation = %+v, want published", record.Findings[1])
	}
	if record.Counts.AlsoDefects != 1 || record.Counts.Published != 1 || record.Counts.Confirmed != 2 {
		t.Errorf("counts = %+v", record.Counts)
	}
	if strings.Contains(record.Section, "a_test.go:10") {
		t.Errorf("the section repeats the defect:\n%s", record.Section)
	}
}

// The shape of the first real run (kai-engine#58, first commit): one defect
// about a test that discards its result, and three findings citing that test.
// Only the one that says the test cannot fail is the defect's point.
func TestADefectOnATestKeepsTheOtherFindingsAboutThatTest(t *testing.T) {
	cannotFail := rcTestFinding{ID: 1, Question: rcTestQuestionWouldFail, Finding: "The only new test makes no assertion", Subject: "name.go:80",
		Test: "spawn/name_test.go:62", Counterexample: "return \"\", false, \"\"", Status: rcTestConfirmed, Importance: "high", Source: rcTestSourceFinder}
	parsingUntested := cannotFail
	parsingUntested.ID, parsingUntested.Question, parsingUntested.Finding = 2, rcTestQuestionSpec, "No test checks the baseline field is parsed"
	branchUntested := cannotFail
	branchUntested.ID, branchUntested.Question, branchUntested.Finding = 3, rcTestQuestionSpec, "The branch where git HEAD succeeds has no test"
	outcome := rcTestLaneOutcome{finder: rcTestFinderRan, findings: []rcTestFinding{cannotFail, parsingUntested, branchUntested}, proposed: 3}
	defects := []rcAllegationResult{
		{ID: 2, Status: rcStatusSupported, Issue: "spawn/name_test.go:62 — the test discards the third return value, so it has no assertion (severity: medium)"},
	}
	record := rcAssembleTestReview(outcome, nil, defects, true, nil)
	if record.Findings[0].Status != rcTestIsDefect || record.Findings[0].Published {
		t.Errorf("the cannot-fail finding = %+v, want folded into the defect", record.Findings[0])
	}
	for _, kept := range record.Findings[1:] {
		if kept.Status != rcTestConfirmed || !kept.Published {
			t.Errorf("finding %d = %+v, want published beside the defect", kept.ID, kept)
		}
	}
	if record.Counts.AlsoDefects != 1 || record.Counts.Published != 2 {
		t.Errorf("counts = %+v, want 1 folded and 2 published", record.Counts)
	}
}

// The head of kai-engine#58: the defect says the fallback test passes with
// the timeout removed; a spec finding says nothing tests the 5s bound. One
// point. A second finding about the same test is not the defect's.
func TestAFindingThatRepeatsADefectIsFoldedByAsking(t *testing.T) {
	boundUntested := rcTestFinding{ID: 1, Question: rcTestQuestionSpec, Finding: "Nothing tests the 5s bound", Subject: "name.go:129",
		Test: "spawn/name_test.go:81", Counterexample: "set the timeout to 1h", Status: rcTestConfirmed, Importance: "high", Source: rcTestSourceFinder}
	parsingUntested := boundUntested
	parsingUntested.ID, parsingUntested.Finding, parsingUntested.Counterexample = 2, "The baseline key is never parsed in a test", "read the key basline"
	defects := []rcAllegationResult{
		{ID: 4, Status: rcStatusRefuted, Issue: "spawn/name.go:98 — discards dirty (severity: low)"},
		{ID: 9, Status: rcStatusSupported, Issue: "spawn/name_test.go:81 — the fallback test still passes with the 5s context removed (severity: medium)"},
	}
	asked := ""
	sameAsDefect := func(user string) (string, error) {
		asked = user
		return "F1 = D1\nF7 = D1\nF2 = D5\n", nil
	}
	outcome := rcTestLaneOutcome{finder: rcTestFinderRan, findings: []rcTestFinding{boundUntested, parsingUntested}, proposed: 2}
	record := rcAssembleTestReview(outcome, nil, defects, true, sameAsDefect)
	if !strings.Contains(asked, "[D1] spawn/name_test.go:81") || strings.Contains(asked, "discards dirty") || !strings.Contains(asked, "[F2] The baseline key") {
		t.Errorf("asked:\n%s\nwant the published defect and both findings, and not the refuted allegation", asked)
	}
	if record.Findings[0].Status != rcTestIsDefect || !strings.Contains(record.Findings[0].Reason, "9") {
		t.Errorf("the repeat = %+v, want folded into defect 9", record.Findings[0])
	}
	if record.Findings[1].Status != rcTestConfirmed || !record.Findings[1].Published {
		t.Errorf("the other finding = %+v, want published: the answer's numbers for it were out of range", record.Findings[1])
	}
	if record.Counts.AlsoDefects != 1 || record.Counts.Published != 1 {
		t.Errorf("counts = %+v", record.Counts)
	}
}

func TestAskingAboutRepeatsChangesNothingWhenItFailsOrHasNothingToCompare(t *testing.T) {
	defects := []rcAllegationResult{{ID: 9, Status: rcStatusSupported, Issue: "a.go:3 — off by one (severity: medium)"}}
	failing := func(string) (string, error) { return "", errors.New("503") }
	outcome := rcTestLaneOutcome{finder: rcTestFinderRan, findings: rcTestConfirmedFindings("high"), proposed: 1}
	if record := rcAssembleTestReview(outcome, nil, defects, true, failing); record.Counts.AlsoDefects != 0 || record.Counts.Published != 1 {
		t.Errorf("a failed call: counts = %+v, want the finding published", record.Counts)
	}
	calls := 0
	counting := func(string) (string, error) { calls++; return "NONE", nil }
	rcAssembleTestReview(rcTestLaneOutcome{finder: rcTestFinderRan, findings: rcTestConfirmedFindings("high")}, nil, nil, true, counting)
	rcAssembleTestReview(rcTestLaneOutcome{finder: rcTestFinderRan}, nil, defects, true, counting)
	skipOnly := rcAssembleTestReview(rcTestLaneOutcome{finder: rcTestFinderOff}, rcTestSkipFindings(rcTestSkipDiff), defects, true, counting)
	if calls != 0 {
		t.Errorf("asked %d time(s) with no defect, no finding, or only a skipped test to compare", calls)
	}
	if skipOnly.Counts.Published != 1 {
		t.Errorf("skip-only counts = %+v", skipOnly.Counts)
	}
}

const rcTestSkipDiff = `diff --git a/src/cart.test.ts b/src/cart.test.ts
--- a/src/cart.test.ts
+++ b/src/cart.test.ts
@@ -10,3 +10,3 @@ describe("cart", () => {
   const cart = newCart()
-  it("applies the bulk discount", () => {
+  it.skip("applies the bulk discount", () => {
     expect(cart.total()).toBe(2000)
diff --git a/src/cart.ts b/src/cart.ts
--- a/src/cart.ts
+++ b/src/cart.ts
@@ -1,1 +1,1 @@
-export const fee = 20
+export const fee = it.skip
`

func TestANewlySkippedTestIsReportedWithNoModel(t *testing.T) {
	skipped := rcTestSkipFindings(rcTestSkipDiff)
	if len(skipped) != 1 {
		t.Fatalf("skipped = %+v, want the one test file", skipped)
	}
	if skipped[0].Test != "src/cart.test.ts:11" || !strings.Contains(skipped[0].Finding, "it.skip") || skipped[0].Source != rcTestSourceSkipCheck {
		t.Errorf("skip finding = %+v", skipped[0])
	}

	// The pack on, no model named for the finder: the section still names
	// the test, and no agent runs.
	agentCalls := 0
	lane := newRcTestLane(true, rcTestLaneConfig{
		ChangedPaths: []string{"src/cart.test.ts", "src/cart.ts"},
		RawDiff:      rcTestSkipDiff,
		RunAgent: func(context.Context, string, agent.Options) (*agent.Result, error) {
			agentCalls++
			return nil, nil
		},
	})
	lane.start(context.Background(), context.Background(), agent.Options{})
	record := lane.finish(time.Second, nil, nil)
	if agentCalls != 0 {
		t.Errorf("%d agent call(s) with no finder model", agentCalls)
	}
	if record.Finder != rcTestFinderOff || record.Counts.SkippedTests != 1 || record.Counts.Published != 1 {
		t.Errorf("record = finder %q counts %+v", record.Finder, record.Counts)
	}
	if !strings.Contains(record.Section, "src/cart.test.ts:11") || !strings.Contains(record.Section, "it.skip") {
		t.Errorf("section does not name the skipped test:\n%s", record.Section)
	}
}

// A skip call in a test's body is conditional: the section must not say the
// test never runs.
func TestARuntimeSkipIsNotReportedAsATestThatNeverRuns(t *testing.T) {
	conditional := rcTestSkipSentence([]string{"t.Skipf("})
	if strings.Contains(conditional, "no longer runs") || !strings.Contains(conditional, "condition") {
		t.Errorf("t.Skipf( sentence = %q", conditional)
	}
	if outright := rcTestSkipSentence([]string{"it.skip"}); !strings.Contains(outright, "no longer runs") {
		t.Errorf("it.skip sentence = %q", outright)
	}
	if only := rcTestSkipSentence([]string{"describe.only"}); !strings.Contains(only, "every other test") {
		t.Errorf("describe.only sentence = %q", only)
	}
}

func TestSkippedTestsRankAheadOfTheFindersFindings(t *testing.T) {
	outcome := rcTestLaneOutcome{finder: rcTestFinderRan, findings: rcTestConfirmedFindings("high", "high", "high"), proposed: 3}
	record := rcAssembleTestReview(outcome, rcTestSkipFindings(rcTestSkipDiff), nil, true, nil)
	last := record.Findings[len(record.Findings)-1]
	if last.Source != rcTestSourceSkipCheck || last.Rank != 1 || !last.Published {
		t.Errorf("skip finding = %+v, want rank 1", last)
	}
	if record.Counts.Published != rcTestLaneCap {
		t.Errorf("published %d, want the cap of %d with the skip counted in it", record.Counts.Published, rcTestLaneCap)
	}
}

// rcTestScriptedAgents answers each lane stage from a script and records
// which stages ran.
type rcTestScriptedAgents struct {
	mu      sync.Mutex
	answers map[string]string
	errs    map[string]error
	stages  []string
	prompts map[string]string
}

func (scripted *rcTestScriptedAgents) run(_ context.Context, stage string, opts agent.Options) (*agent.Result, error) {
	scripted.mu.Lock()
	defer scripted.mu.Unlock()
	scripted.stages = append(scripted.stages, stage)
	if scripted.prompts == nil {
		scripted.prompts = map[string]string{}
	}
	scripted.prompts[stage] = opts.Prompt
	if err := scripted.errs[stage]; err != nil {
		return nil, err
	}
	return &agent.Result{FinalText: scripted.answers[stage]}, nil
}

func rcTestRunLane(t *testing.T, scripted *rcTestScriptedAgents, config rcTestLaneConfig, defects []rcAllegationResult) *rcTestLaneReview {
	t.Helper()
	config.FinderModel, config.CheckModel, config.RunAgent = "finder-model", "check-model", scripted.run
	lane := newRcTestLane(true, config)
	lane.start(context.Background(), context.Background(), agent.Options{Prompt: "AUTHOR CONTEXT ...\nDIFF ..."})
	return lane.finish(10*time.Second, defects, nil)
}

func TestLaneRunsFinderThenCheckAndCountsEachStep(t *testing.T) {
	scripted := &rcTestScriptedAgents{answers: map[string]string{
		rcStageSpecTests: rcFakeTestFinderAnswer,
		rcStageTestCheck: rcFakeTestCheckAnswer,
	}}
	record := rcTestRunLane(t, scripted, rcTestLaneConfig{ClaimsAvailable: true, ChangedPaths: []string{"calc/calc.go", "calc/calc_test.go"},
		CoveringTests: func(sourcePath string) []string { return []string{"integration/totals_test.go"} }}, nil)
	if strings.Join(scripted.stages, ",") != rcStageSpecTests+","+rcStageTestCheck {
		t.Fatalf("stages run = %v", scripted.stages)
	}
	if record.Finder != rcTestFinderRan || len(record.Claims) != 3 {
		t.Errorf("finder=%q claims=%+v", record.Finder, record.Claims)
	}
	want := rcTestCounts{Proposed: 2, DroppedByContract: 1, Confirmed: 1, Published: 1}
	if record.Counts != want {
		t.Errorf("counts = %+v, want %+v", record.Counts, want)
	}
	if !strings.Contains(record.Section, "calc/calc_test.go:12") || !strings.Contains(record.Section, "range xs[1:]") {
		t.Errorf("section lacks the test or the counterexample:\n%s", record.Section)
	}
	if !strings.Contains(scripted.prompts[rcStageSpecTests], "TEST FILES IN THIS CHANGE") || !strings.Contains(scripted.prompts[rcStageSpecTests], "calc/calc_test.go") {
		t.Errorf("the finder was not told which files are tests")
	}
	if !strings.Contains(scripted.prompts[rcStageSpecTests], "calc/calc.go: integration/totals_test.go") {
		t.Errorf("the finder was not given the tests outside the change that cover it")
	}
	if strings.Contains(scripted.prompts[rcStageTestCheck], "edge cases") {
		t.Errorf("the dropped proposal reached the check")
	}
}

func TestLaneWithNoClaimsSkipsTheSpecQuestionAndSaysSo(t *testing.T) {
	scripted := &rcTestScriptedAgents{answers: map[string]string{
		// A finder that lists claims anyway: none is recorded.
		rcStageSpecTests: rcFakeTestFinderAnswer,
		rcStageTestCheck: rcFakeTestCheckAnswer,
	}}
	record := rcTestRunLane(t, scripted, rcTestLaneConfig{ClaimsAvailable: false, ChangedPaths: []string{"calc/calc.go"}}, nil)
	if record.ClaimsAvailable || len(record.Claims) != 0 {
		t.Errorf("claimsAvailable=%v claims=%+v, want none recorded", record.ClaimsAvailable, record.Claims)
	}
	if !strings.Contains(scripted.prompts[rcStageSpecTests], "NO CLAIMS ARE AVAILABLE") {
		t.Error("the finder was not told to skip the spec question")
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"claimsAvailable":false`) || !strings.Contains(string(encoded), `"claims":[]`) {
		t.Errorf("record = %s, want it to say no claims were available", encoded)
	}
}

func TestLaneDoesNotRunItsFinderOnDocsOrGeneratedFilesOnly(t *testing.T) {
	scripted := &rcTestScriptedAgents{}
	record := rcTestRunLane(t, scripted, rcTestLaneConfig{ClaimsAvailable: true,
		ChangedPaths: []string{"README.md", "docs/guide/setup.png", "api/v1/service.pb.go", "package-lock.json"}}, nil)
	if len(scripted.stages) != 0 || record.Finder != rcTestFinderSkipped {
		t.Errorf("stages run = %v, finder = %q, want none and skipped", scripted.stages, record.Finder)
	}
}

func TestAFindingTheCheckCannotSettleIsNotPublished(t *testing.T) {
	for name, scripted := range map[string]*rcTestScriptedAgents{
		"check says unverified": {answers: map[string]string{
			rcStageSpecTests: rcFakeTestFinderAnswer,
			rcStageTestCheck: rcTestCheckMarker + "\n[1] unverified | reason: the fixture file is generated at build time\n",
		}},
		"check fails": {answers: map[string]string{rcStageSpecTests: rcFakeTestFinderAnswer},
			errs: map[string]error{rcStageTestCheck: errors.New("503")}},
		"check answers nothing": {answers: map[string]string{rcStageSpecTests: rcFakeTestFinderAnswer, rcStageTestCheck: ""}},
	} {
		record := rcTestRunLane(t, scripted, rcTestLaneConfig{ClaimsAvailable: true, ChangedPaths: []string{"calc/calc.go"}}, nil)
		if record.Counts.Unverified != 1 || record.Counts.Published != 0 || record.Section != "" {
			t.Errorf("%s: counts = %+v, section %q, want one unverified and nothing published", name, record.Counts, record.Section)
		}
	}
}

func TestAFailedFinderPublishesNothingAndSaysSo(t *testing.T) {
	scripted := &rcTestScriptedAgents{errs: map[string]error{rcStageSpecTests: errors.New("503")}}
	record := rcTestRunLane(t, scripted, rcTestLaneConfig{ClaimsAvailable: true, ChangedPaths: []string{"calc/calc.go"}}, nil)
	if record.Finder != rcTestFinderFailed || record.Note == "" || record.Counts.Published != 0 {
		t.Errorf("record = finder %q note %q counts %+v", record.Finder, record.Note, record.Counts)
	}
}

func TestTheLaneIsSafeInAnyOrderAndWhenOff(t *testing.T) {
	var off *rcTestLane
	off.start(context.Background(), context.Background(), agent.Options{})
	off.stop()
	if record := off.finish(time.Second, nil, nil); record != nil {
		t.Errorf("a lane that is off wrote a record: %+v", record)
	}
	if newRcTestLane(false, rcTestLaneConfig{}) != nil {
		t.Error("the lane was built without the rule pack")
	}

	scripted := &rcTestScriptedAgents{answers: map[string]string{rcStageSpecTests: rcTestFinderMarker + "\nCLAIMS: none\nFINDINGS: none\n"}}
	lane := newRcTestLane(true, rcTestLaneConfig{FinderModel: "finder-model", CheckModel: "check-model", RunAgent: scripted.run,
		ChangedPaths: []string{"calc/calc.go"}, RawDiff: rcTestSkipDiff})
	lane.stop()
	// Finished before it was started: skipped tests only.
	if record := lane.finish(time.Second, nil, nil); record.Counts.SkippedTests != 1 || record.Finder != rcTestFinderSkipped {
		t.Errorf("finish before start = finder %q counts %+v", record.Finder, record.Counts)
	}
	lane.start(context.Background(), context.Background(), agent.Options{})
	lane.start(context.Background(), context.Background(), agent.Options{})
	record := lane.finish(10*time.Second, nil, nil)
	lane.stop()
	lane.stop()
	if record.Finder != rcTestFinderRan || len(scripted.stages) != 1 {
		t.Errorf("started twice: finder %q, stages run %v, want one finder run", record.Finder, scripted.stages)
	}
}

func TestTheTestsPackTurnsTheLaneOnAndIsNoLongerOnlyRecorded(t *testing.T) {
	oldRules := rcActiveRules
	t.Cleanup(func() { rcActiveRules = oldRules })
	rules, err := rcParseRules([]byte("rules: [tests, design]\n"), "test")
	if err != nil {
		t.Fatal(err)
	}
	if !rcTestPackOn(rules) || rcTestPackOn(nil) || rcTestPackOn(&rcRepoRules{Packs: []string{"design"}}) {
		t.Error("the lane is on exactly when the rules list the tests pack")
	}
	rcActiveRules = rules
	line := rcDescribeRules()
	if !strings.Contains(line, "rule packs tests on") || !strings.Contains(line, "rule packs design recorded, not yet applied") {
		t.Errorf("log line = %q", line)
	}
	rcActiveRules = &rcRepoRules{Source: "test", Packs: []string{"tests"}}
	if line := rcDescribeRules(); strings.Contains(line, "not yet applied") {
		t.Errorf("log line still says the tests pack is not applied: %q", line)
	}
}

// rcTestLaneBundle is the parts of a bundle these tests read.
type rcTestLaneBundle struct {
	rcFakeBundle
	Readiness int                `json:"readiness"`
	Tests     *rcTestLaneReview  `json:"tests"`
	Challenge *rcChallengeResult `json:"challenge"`
}

func rcTestLaneReviewRun(t *testing.T, rulesBody string, env map[string]string) (rcTestLaneBundle, *rcFakeModelServer) {
	t.Helper()
	oldRules := rcActiveRules
	t.Cleanup(func() { rcActiveRules = oldRules })
	fake := newRcFakeModelServer(t, rcFakeScenario{})
	fake.root = rcFakeRepo(t)
	rcFakeReviewEnv(t, fake, "z-ai/glm-5.2", nil)
	if rulesBody != "" {
		rulesPath := filepath.Join(t.TempDir(), "kai-review.yaml")
		if err := os.WriteFile(rulesPath, []byte(rulesBody), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("KAI_REVIEW_RULES", rulesPath)
	}
	for name, value := range env {
		t.Setenv(name, value)
	}
	out, err := rcFakeRunReview(t)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	var bundle rcTestLaneBundle
	if err := json.Unmarshal([]byte(out), &bundle); err != nil {
		t.Fatalf("bundle: %v\n%s", err, out)
	}
	return bundle, fake
}

func rcTestLaneSteps(fake *rcFakeModelServer) (finder, check int) {
	for _, call := range fake.Calls() {
		switch call.Step {
		case rcFakeTestFinder:
			finder++
		case rcFakeTestCheck:
			check++
		}
	}
	return finder, check
}

// A whole review with the pack on: the lane's stages are in the run record
// like any other, its finding is published in its own record, and the defect
// review's findings, count and score are what they are without it.
func TestReviewWithTheTestsPackPublishesTestFindingsApartFromDefects(t *testing.T) {
	laneEnv := map[string]string{
		"KAI_SPEC_TESTS_MODEL": "z-ai/glm-5.2",
		"KAI_PR_TITLE":         "Simplify Add and Total",
		"KAI_PR_BODY":          "Add returns the sum of its arguments. Total adds every element.",
	}
	// Each review in its own subtest: a review sets process-wide state that
	// its cleanups put back.
	var without, with rcTestLaneBundle
	var fakeWithout, fakeWith *rcFakeModelServer
	t.Run("without the rules file", func(t *testing.T) { without, fakeWithout = rcTestLaneReviewRun(t, "", laneEnv) })
	t.Run("with the pack", func(t *testing.T) { with, fakeWith = rcTestLaneReviewRun(t, "rules: [tests]\n", laneEnv) })
	if fakeWithout == nil || fakeWith == nil {
		t.Fatal("a review did not run")
	}
	if finder, check := rcTestLaneSteps(fakeWithout); finder+check != 0 || without.Tests != nil {
		t.Fatalf("without the rules file: %d finder and %d check call(s), tests=%+v", finder, check, without.Tests)
	}
	if _, listed := without.Run.Stages[rcStageSpecTests]; listed {
		t.Errorf("without the rules file the run record lists %s", rcStageSpecTests)
	}

	if finder, check := rcTestLaneSteps(fakeWith); finder == 0 || check == 0 {
		t.Fatalf("with the pack: %d finder and %d check call(s), want both", finder, check)
	}
	if with.Tests == nil {
		t.Fatal("the bundle has no tests record")
	}
	for _, stage := range []string{rcStageSpecTests, rcStageTestCheck} {
		recorded := with.Run.Stages[stage]
		if recorded == nil || recorded.Status != rcRunOK || recorded.Model != "z-ai/glm-5.2" || recorded.Calls == 0 {
			t.Errorf("run record for %s = %+v, want ok with its model and calls", stage, recorded)
		}
	}
	want := rcTestCounts{Proposed: 2, DroppedByContract: 1, Confirmed: 1, Published: 1}
	if with.Tests.Counts != want || len(with.Tests.Claims) != 3 || !with.Tests.ClaimsAvailable {
		t.Errorf("tests record: counts %+v claims %d", with.Tests.Counts, len(with.Tests.Claims))
	}
	if !strings.HasPrefix(with.Tests.Section, "### Tests") {
		t.Errorf("section = %q", with.Tests.Section)
	}

	// The defect lane did not move.
	if strings.Join(with.Intent.Risks, "\n") != strings.Join(without.Intent.Risks, "\n") || !with.FindsTheBugs() {
		t.Errorf("defects changed:\nwith:    %q\nwithout: %q", with.Intent.Risks, without.Intent.Risks)
	}
	if with.Readiness != without.Readiness || with.Review != without.Review {
		t.Errorf("readiness %d vs %d, or the review text, changed with the lane on", with.Readiness, without.Readiness)
	}
	if string(with.Claims) != string(without.Claims) {
		t.Errorf("claims changed with the lane on")
	}
	for _, allegation := range with.Challenge.Allegations {
		if strings.Contains(allegation.Issue, "calc_test.go") {
			t.Errorf("a test finding reached the defect check and its publish gate: %q", allegation.Issue)
		}
	}
}

// The pack on and the finder turned off: nothing but the skip check runs.
func TestReviewWithTheTestsPackAndTheFinderOffMakesNoLaneCall(t *testing.T) {
	bundle, fake := rcTestLaneReviewRun(t, "rules: [tests]\n", map[string]string{"KAI_SPEC_TESTS_MODEL": "off"})
	if finder, check := rcTestLaneSteps(fake); finder+check != 0 {
		t.Errorf("%d finder and %d check call(s) with the finder off", finder, check)
	}
	if bundle.Tests == nil || bundle.Tests.Finder != rcTestFinderOff {
		t.Errorf("tests record = %+v, want one that says the finder is off", bundle.Tests)
	}
	if recorded := bundle.Run.Stages[rcStageSpecTests]; recorded == nil || recorded.Status != rcRunOff {
		t.Errorf("run record for %s = %+v, want off", rcStageSpecTests, recorded)
	}
}

// The pack on and nothing else set: the finder runs on its default model, so
// a repository gets the lane by listing the pack alone.
func TestReviewWithTheTestsPackAloneRunsTheFinderOnItsDefault(t *testing.T) {
	bundle, fake := rcTestLaneReviewRun(t, "rules: [tests]\n", nil)
	if finder, _ := rcTestLaneSteps(fake); finder != 1 {
		t.Errorf("%d finder call(s), want 1", finder)
	}
	wantModel := rcEnsembleDefaults[rcStageSpecTests].model
	if recorded := bundle.Run.Stages[rcStageSpecTests]; recorded == nil || recorded.Model != wantModel || wantModel == rcEffortOff {
		t.Errorf("run record for %s = %+v, want it run on the default %q", rcStageSpecTests, recorded, wantModel)
	}
}

// A skip call in a test's body stays conditional in the sentence when the
// same file gains an outright skip or an .only beside it.
func TestARuntimeSkipBesideAnotherDirectiveIsStillConditional(t *testing.T) {
	for _, directives := range [][]string{{"describe.only", "t.Skipf("}, {"it.skip", "pytest.skip("}} {
		sentence := rcTestSkipSentence(directives)
		runtimeAt := strings.Index(sentence, "This change adds a skip (")
		if runtimeAt < 0 || !strings.Contains(sentence[runtimeAt:], "Wherever its condition holds") {
			t.Errorf("%v: %q does not say the body skip is conditional", directives, sentence)
			continue
		}
		if strings.Contains(sentence[runtimeAt:], "no longer run") {
			t.Errorf("%v: %q says the conditionally skipped test never runs", directives, sentence)
		}
		if strings.Contains(sentence[:runtimeAt], directives[1]) {
			t.Errorf("%v: %q lists the body skip with the outright directives", directives, sentence)
		}
	}
}

// "off" or "none" for the check is a switch, never a model name.
func TestTheCheckModelReadsOffAsNoModel(t *testing.T) {
	for _, value := range []string{"off", "none", " off "} {
		t.Setenv("KAI_TEST_CHECK_MODEL", value)
		if checkModel := rcTestCheckModel("some/factcheck-model"); checkModel != "" {
			t.Errorf("KAI_TEST_CHECK_MODEL=%q gave check model %q, want none", value, checkModel)
		}
	}
	t.Setenv("KAI_TEST_CHECK_MODEL", "")
	if checkModel := rcTestCheckModel("some/factcheck-model"); checkModel != "some/factcheck-model" {
		t.Errorf("unset gave check model %q, want the fact-check's", checkModel)
	}
}

// The check off and the finder on: no model is called for the lane, since
// nothing of the finder's is published unchecked, and the record says why.
func TestReviewWithTheTestsPackAndTheCheckOffMakesNoLaneCall(t *testing.T) {
	bundle, fake := rcTestLaneReviewRun(t, "rules: [tests]\n", map[string]string{"KAI_TEST_CHECK_MODEL": "off"})
	if finder, check := rcTestLaneSteps(fake); finder+check != 0 {
		t.Errorf("%d finder and %d check call(s) with the check off", finder, check)
	}
	if bundle.Tests == nil || bundle.Tests.Finder != rcTestFinderOff {
		t.Fatalf("tests record = %+v, want one that says the finder did not run", bundle.Tests)
	}
	for _, stage := range []string{rcStageSpecTests, rcStageTestCheck} {
		if recorded := bundle.Run.Stages[stage]; recorded == nil || recorded.Status != rcRunOff {
			t.Errorf("run record for %s = %+v, want off", stage, recorded)
		}
	}
}

// A lane handed a finder and no check model starts neither.
func TestALaneWithNoCheckModelDoesNotRunTheFinder(t *testing.T) {
	finderRuns := 0
	lane := newRcTestLane(true, rcTestLaneConfig{
		FinderModel:  "some/finder-model",
		ChangedPaths: []string{"pay/pay.go"},
		RunAgent: func(ctx context.Context, stage string, opts agent.Options) (*agent.Result, error) {
			finderRuns++
			return &agent.Result{}, nil
		},
	})
	lane.start(context.Background(), context.Background(), agent.Options{})
	record := lane.finish(time.Second, nil, nil)
	if finderRuns != 0 {
		t.Errorf("%d agent run(s) with no check model, want 0", finderRuns)
	}
	if record.Finder != rcTestFinderOff || !strings.Contains(record.Note, rcStageTestCheck) {
		t.Errorf("record finder %q note %q, want off with a note naming %s", record.Finder, record.Note, rcStageTestCheck)
	}
}

// Under a profile that names no model for the finder's stage, the finder
// stays inside the profile's models: on its default when the profile uses
// that model, otherwise on the profile's main model.
func TestTheFinderStaysInsideTheProfilesModels(t *testing.T) {
	finderDefault := rcEnsembleDefaults[rcStageSpecTests].model
	openSet := &rcReviewProfile{Stages: map[string]rcStageSetting{
		rcStageMain:     {Model: "z-ai/glm-5.2"},
		rcStageSweep:    {Model: "deepseek/deepseek-v4-flash"},
		rcStageHumanize: {Model: rcEffortOff},
	}}
	closedSet := &rcReviewProfile{Stages: map[string]rcStageSetting{
		rcStageMain:     {Model: "anthropic/claude-opus-5"},
		rcStageHumanize: {Model: finderDefault},
	}}
	namedSet := &rcReviewProfile{Stages: map[string]rcStageSetting{
		rcStageMain:      {Model: "z-ai/glm-5.2"},
		rcStageSpecTests: {Model: "some/finder-model"},
	}}
	mainOffSet := &rcReviewProfile{Stages: map[string]rcStageSetting{rcStageMain: {Model: rcEffortOff}, rcStageSweep: {Model: "z-ai/glm-5.2"}}}
	noMainSet := &rcReviewProfile{Stages: map[string]rcStageSetting{rcStageSweep: {Model: "z-ai/glm-5.2"}}}
	for _, testCase := range []struct {
		name     string
		profile  *rcReviewProfile
		jobModel string
		resolved string
		want     string
	}{
		{"no profile keeps the default", nil, "", finderDefault, finderDefault},
		{"a profile without the default moves the finder to its main model", openSet, "", finderDefault, "z-ai/glm-5.2"},
		{"a profile that uses the default keeps it", closedSet, "", finderDefault, finderDefault},
		{"a profile that names the stage is obeyed", namedSet, "", "some/finder-model", "some/finder-model"},
		{"the job's own choice is obeyed", openSet, "some/job-model", "some/job-model", "some/job-model"},
		{"a finder that is off stays off", openSet, "", "", ""},
		{"a profile whose main model is off keeps the default", mainOffSet, "", finderDefault, finderDefault},
		{"a profile with no main model keeps the default", noMainSet, "", finderDefault, finderDefault},
	} {
		if got := rcTestFinderModel(testCase.profile, testCase.jobModel, testCase.resolved); got != testCase.want {
			t.Errorf("%s: finder model %q, want %q", testCase.name, got, testCase.want)
		}
	}
}

// A whole review under a profile whose models do not include the finder's
// default: no call leaves the profile's models.
func TestReviewUnderAProfileCallsNoModelOutsideIt(t *testing.T) {
	oldRules := rcActiveRules
	t.Cleanup(func() { rcActiveRules = oldRules })
	fake := newRcFakeModelServer(t, rcFakeScenario{})
	fake.root = rcFakeRepo(t)
	const setModel = "z-ai/glm-5.2"
	rcFakeReviewEnv(t, fake, setModel, map[string]string{rcStageMain: setModel, rcStageSweep: setModel, rcStageFactcheck: setModel})
	rulesPath := filepath.Join(t.TempDir(), "kai-review.yaml")
	if err := os.WriteFile(rulesPath, []byte("rules: [tests]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KAI_REVIEW_RULES", rulesPath)
	out, err := rcFakeRunReview(t)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	var bundle rcTestLaneBundle
	if err := json.Unmarshal([]byte(out), &bundle); err != nil {
		t.Fatalf("bundle: %v\n%s", err, out)
	}
	if finder, _ := rcTestLaneSteps(fake); finder != 1 {
		t.Fatalf("%d finder call(s), want 1", finder)
	}
	for _, stage := range []string{rcStageSpecTests, rcStageTestCheck} {
		if recorded := bundle.Run.Stages[stage]; recorded == nil || recorded.Model != setModel {
			t.Errorf("run record for %s = %+v, want model %s", stage, recorded, setModel)
		}
	}
	finderDefault := rcEnsembleDefaults[rcStageSpecTests].model
	for _, call := range fake.Calls() {
		if call.Step == rcFakeTestFinder && strings.EqualFold(call.Model, finderDefault) {
			t.Errorf("the finder called %s, which the profile does not hold", call.Model)
		}
	}
}

// The job's own KAI_SPEC_TESTS_MODEL is obeyed in a whole review under a
// profile that does not hold that model: the job chose it.
func TestReviewUnderAProfileObeysTheJobsFinderModel(t *testing.T) {
	oldRules := rcActiveRules
	t.Cleanup(func() { rcActiveRules = oldRules })
	fake := newRcFakeModelServer(t, rcFakeScenario{})
	fake.root = rcFakeRepo(t)
	const setModel, jobModel = "z-ai/glm-5.2", "some/job-finder-model"
	rcFakeReviewEnv(t, fake, setModel, map[string]string{rcStageMain: setModel, rcStageSweep: setModel, rcStageFactcheck: setModel})
	rulesPath := filepath.Join(t.TempDir(), "kai-review.yaml")
	if err := os.WriteFile(rulesPath, []byte("rules: [tests]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KAI_REVIEW_RULES", rulesPath)
	t.Setenv("KAI_SPEC_TESTS_MODEL", jobModel)
	out, err := rcFakeRunReview(t)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	var bundle rcTestLaneBundle
	if err := json.Unmarshal([]byte(out), &bundle); err != nil {
		t.Fatalf("bundle: %v\n%s", err, out)
	}
	if recorded := bundle.Run.Stages[rcStageSpecTests]; recorded == nil || recorded.Model != jobModel {
		t.Errorf("run record for %s = %+v, want the job's model %s", rcStageSpecTests, recorded, jobModel)
	}
}

// A profile that names the lane's stages, as kai-server's model sets do, is
// obeyed for both: the finder and the check run on the models it names.
func TestReviewUnderAProfileThatNamesTheLaneRunsItsModels(t *testing.T) {
	oldRules := rcActiveRules
	t.Cleanup(func() { rcActiveRules = oldRules })
	fake := newRcFakeModelServer(t, rcFakeScenario{})
	fake.root = rcFakeRepo(t)
	const setModel, finderModel, checkModel = "z-ai/glm-5.2", "some/set-finder-model", "some/set-check-model"
	rcFakeReviewEnv(t, fake, setModel, map[string]string{
		rcStageMain: setModel, rcStageSweep: setModel, rcStageFactcheck: setModel,
		rcStageSpecTests: finderModel, rcStageTestCheck: checkModel,
	})
	rulesPath := filepath.Join(t.TempDir(), "kai-review.yaml")
	if err := os.WriteFile(rulesPath, []byte("rules: [tests]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KAI_REVIEW_RULES", rulesPath)
	out, err := rcFakeRunReview(t)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	var bundle rcTestLaneBundle
	if err := json.Unmarshal([]byte(out), &bundle); err != nil {
		t.Fatalf("bundle: %v\n%s", err, out)
	}
	for stage, wantModel := range map[string]string{rcStageSpecTests: finderModel, rcStageTestCheck: checkModel} {
		if recorded := bundle.Run.Stages[stage]; recorded == nil || recorded.Model != wantModel {
			t.Errorf("run record for %s = %+v, want the profile's %s", stage, recorded, wantModel)
		}
	}
	if finder, check := rcTestLaneSteps(fake); finder != 1 || check != 1 {
		t.Errorf("%d finder and %d check call(s), want 1 and 1", finder, check)
	}
}
