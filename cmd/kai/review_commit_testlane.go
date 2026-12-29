package main

// The test-review lane: findings about what a change's tests verify,
// published apart from defects.
//
// The defect review stays quiet about tests on purpose. On the 2026-09-24
// benchmark 37 of Kai's 114 unmatched findings were minor, consistency or
// test-quality points published as bugs (kai-cli#140, #142), so "add a test"
// and coverage notes are refuted by the fact-check and skipped by the
// selection. What that leaves out is the question a human reviewer asks of
// agent-written tests: do they test what the change says it does, or only
// repeat what the code does?
//
// This lane asks it on a separate path, so nothing here can move the defect
// count, the readiness score or the benchmark:
//   - a finder (stage spec_tests) lists the behaviours the author states and
//     the test that verifies each, then proposes findings under five questions
//     (review_commit_testlane_finder.go);
//   - a proposal without a subject, a test location and a counterexample is
//     dropped before anything checks it;
//   - a check of its own (stage test_check) tries to find a test that fails on
//     the counterexample; a finding it cannot settle is not published
//     (review_commit_testlane_check.go). It shares nothing with the defect
//     fact-check's rules or the defect selection;
//   - tests newly skipped or marked .only are found without a model;
//   - at most rcTestLaneCap findings are published, in a "Tests" section
//     (review_commit_testlane_publish.go).
//
// Its findings never enter the draft, so the publish gate, which withholds a
// defect only one proposer raised, never sees them.
//
// The lane is on when the repository's .kai-review.yaml lists the tests rule
// pack. The finder runs only when its stage also names a model, like every
// specialist; without one the lane still reports skipped tests.

import (
	"context"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"github.com/kaicontext/kai-engine/agent"
	"github.com/kaicontext/kai-engine/provider"
)

const (
	rcStageSpecTests = "spec_tests"
	rcStageTestCheck = "test_check"

	// rcRulePackTests is the rule pack that turns the lane on.
	rcRulePackTests = "tests"

	// rcTestLaneCap is how many test findings one review publishes.
	rcTestLaneCap = 3
	// rcTestLaneMaxChecked is how many proposals go to the check; the finder
	// is asked for fewer, and any past this are recorded as unverified.
	rcTestLaneMaxChecked = 8
	// rcTestMinClaimWords is how many words the author must have written,
	// across the pull request and the commit messages, for there to be a
	// stated behaviour to check the tests against.
	rcTestMinClaimWords = 4
)

// rcTestLaneGrace is how long the review waits for the lane once the defect
// review is done, and rcTestCheckTimeout is the check's own clock.
var (
	rcTestLaneGrace    = 5 * time.Minute
	rcTestCheckTimeout = 6 * time.Minute
)

// Test finding statuses.
const (
	rcTestConfirmed  = "confirmed"  // the check found no test that fails on the counterexample
	rcTestRefuted    = "refuted"    // a test would fail on it, or the finding misdescribes the code
	rcTestUnverified = "unverified" // the check could not settle it; never published
	rcTestIsDefect   = "defect"     // the defect review already publishes it
)

// Where a test finding came from.
const (
	rcTestSourceFinder    = rcStageSpecTests
	rcTestSourceSkipCheck = "skip_check"
)

// rcTestClaim is one behaviour the author states and the test that would fail
// if it were false ("none" when nothing does).
type rcTestClaim struct {
	Claim string `json:"claim"`
	Test  string `json:"test"`
}

// rcTestFinding is one test finding, published or not.
type rcTestFinding struct {
	ID int `json:"id"`
	// Question is which of the five questions raised it: spec, would-fail,
	// too-little, too-much or weaker.
	Question string `json:"question"`
	Finding  string `json:"finding"`
	// Subject is the stated behaviour or the changed line the finding is
	// about; Test is the test it examined, as path:line; Counterexample is an
	// input or a one-line wrong version of the code the tests would pass.
	Subject        string `json:"subject"`
	Test           string `json:"test"`
	Counterexample string `json:"counterexample,omitempty"`
	Status         string `json:"status"`
	Reason         string `json:"reason,omitempty"`
	// CaughtBy is the test the check says would fail on the counterexample.
	CaughtBy   string `json:"caughtBy,omitempty"`
	Importance string `json:"importance,omitempty"`
	// Rank is the finding's place among the confirmed ones, from 1; the
	// first rcTestLaneCap are published.
	Rank      int    `json:"rank,omitempty"`
	Published bool   `json:"published"`
	Source    string `json:"source"`
}

// rcTestCounts are the lane's counts for one review.
type rcTestCounts struct {
	// Proposed is what the finder wrote; DroppedByContract is how many of
	// those lacked a subject, a test location or a counterexample.
	Proposed          int `json:"proposed"`
	DroppedByContract int `json:"droppedByContract"`
	Refuted           int `json:"refuted"`
	Unverified        int `json:"unverified"`
	// Confirmed counts the finder's proposals the check confirmed, including
	// any the defect review also published (AlsoDefects).
	Confirmed   int `json:"confirmed"`
	AlsoDefects int `json:"alsoDefects"`
	// SkippedTests counts the files where the change skips a test or marks
	// one .only, found without a model.
	SkippedTests int `json:"skippedTests"`
	Published    int `json:"published"`
}

// rcTestLaneReview is the lane's record in the bundle ("tests").
type rcTestLaneReview struct {
	// Finder says what became of the finder: ran, off (no model for its
	// stage), skipped (nothing in the change for it to read) or failed.
	Finder string `json:"finder"`
	Note   string `json:"note,omitempty"`
	// FinderAnswer is the finder's answer block as it wrote it (its last
	// words when it wrote no block), capped at rcTestFinderAnswerLimit
	// characters: what tells a finder that found nothing from one whose
	// answer could not be read.
	FinderAnswer string `json:"finderAnswer,omitempty"`
	// Usage is what the finder and the check used, in the order they ran.
	Usage []rcTestStageUsage `json:"usage,omitempty"`
	// ClaimsAvailable is false when the author wrote too little to state a
	// behaviour; the spec question is then skipped and Claims is empty.
	ClaimsAvailable bool            `json:"claimsAvailable"`
	Claims          []rcTestClaim   `json:"claims"`
	Findings        []rcTestFinding `json:"findings"`
	Counts          rcTestCounts    `json:"counts"`
	// Section is the "Tests" section as markdown, "" when nothing is
	// published.
	Section string `json:"section,omitempty"`
}

// Finder states.
const (
	rcTestFinderRan     = "ran"
	rcTestFinderOff     = "off"
	rcTestFinderSkipped = "skipped"
	rcTestFinderFailed  = "failed"
)

// rcTestAgentRunner runs one agent stage; rcRunAgent in a review, a fake in
// tests.
type rcTestAgentRunner func(ctx context.Context, stage string, opts agent.Options) (*agent.Result, error)

// rcTestLaneConfig is everything the lane is told about the review.
type rcTestLaneConfig struct {
	// FinderModel is the spec_tests stage's model, "" when none is named.
	FinderModel  string
	FinderEffort string
	CheckModel   string
	CheckEffort  string
	// ClaimsAvailable: the author stated enough for there to be a claim.
	ClaimsAvailable bool
	// HasInstructions: the repository's rules carry maintainers' instructions,
	// which the finder may take claims from.
	HasInstructions bool
	ChangedPaths    []string
	// CoveringTests lists the test files that cover a source file, from the
	// code graph; nil when there is no graph.
	CoveringTests func(sourcePath string) []string
	// RawDiff is the change's whole diff, for the skipped-test check.
	RawDiff  string
	RunAgent rcTestAgentRunner
	// CallLog records the lane's one-shot calls with the review's others
	// (review_commit_calls.go); nil records nothing. RunAgent records its
	// own agent runs.
	CallLog *rcCallLog
}

// rcTestLaneOutcome is what the lane's model stages hand back.
type rcTestLaneOutcome struct {
	finder   string
	note     string
	claims   []rcTestClaim
	findings []rcTestFinding
	proposed int
	dropped  int
	// finderAnswer is the finder's answer block as it wrote it, capped.
	finderAnswer string
	usage        []rcTestStageUsage
}

// rcTestStageUsage is what one of the lane's model stages used.
type rcTestStageUsage struct {
	Stage   string  `json:"stage"`
	Model   string  `json:"model"`
	Seconds float64 `json:"seconds"`
	// TokensIn is uncached input; the cache counts are apart from it.
	TokensIn          int `json:"tokensIn"`
	TokensOut         int `json:"tokensOut"`
	TokensCacheRead   int `json:"tokensCacheRead"`
	TokensCacheCreate int `json:"tokensCacheCreate"`
}

// rcTestUsageOf reads a stage's usage off its result; a nil result used
// nothing that was reported.
func rcTestUsageOf(stage, model string, started time.Time, result *agent.Result) rcTestStageUsage {
	usage := rcTestStageUsage{Stage: stage, Model: model, Seconds: time.Since(started).Round(100 * time.Millisecond).Seconds()}
	if result != nil {
		usage.TokensIn, usage.TokensOut = result.TokensIn, result.TokensOut
		usage.TokensCacheRead, usage.TokensCacheCreate = result.TokensCacheRead, result.TokensCacheCreate
	}
	return usage
}

// rcTestLane is one review's test lane. A nil lane is a lane that is off:
// every method is safe on it and does nothing.
type rcTestLane struct {
	config  rcTestLaneConfig
	outcome chan rcTestLaneOutcome
	cancel  context.CancelFunc
}

// newRcTestLane builds the lane for a review, or nil when the rule pack is
// off. It starts nothing.
func newRcTestLane(packOn bool, config rcTestLaneConfig) *rcTestLane {
	if !packOn {
		return nil
	}
	return &rcTestLane{config: config}
}

// rcTestPackOn reports whether the rules turn the lane on.
func rcTestPackOn(rules *rcRepoRules) bool {
	if rules == nil {
		return false
	}
	for _, pack := range rules.Packs {
		if pack == rcRulePackTests {
			return true
		}
	}
	return false
}

// rcTestFinderModel is the model the finder runs on, given what its stage
// resolved to (rcEnsembleModel). A review's profile is the list of models the
// review was given: the server sends one per model set, and a set made before
// this lane names no model for spec_tests. The stage's own default would then
// be a call outside the set, on an org whose set is open-weight or free as
// much as any other. So under a profile that does not name the stage, and
// with no KAI_SPEC_TESTS_MODEL from the job, the finder keeps its default
// only when the profile already uses that model somewhere; otherwise it runs
// on the profile's main model, which reviews the same change with the same
// tools. With no profile, or an explicit choice, resolved stands.
func rcTestFinderModel(profile *rcReviewProfile, jobModel, resolved string) string {
	if profile == nil || resolved == "" || strings.TrimSpace(jobModel) != "" {
		return resolved
	}
	if named, isNamed := profile.Stages[rcStageSpecTests]; isNamed && named.Model != "" {
		return resolved
	}
	for _, setting := range profile.Stages {
		if strings.EqualFold(setting.Model, resolved) {
			return resolved
		}
	}
	mainModel := profile.Stages[rcStageMain].Model
	if mainModel == "" || mainModel == rcEffortOff || mainModel == "none" {
		return resolved
	}
	return mainModel
}

// rcTestCheckModel is the test check's model: KAI_TEST_CHECK_MODEL, else the
// profile's test_check stage, else the defect fact-check's. "off" or "none"
// from any of them turns the check off, as rcEnsembleModel does for the
// ensemble stages: "" comes back, never the word as a model name.
func rcTestCheckModel(factcheckModel string) string {
	checkModel := rcStageModel(rcStageTestCheck, factcheckModel)
	if fromEnv := strings.TrimSpace(os.Getenv("KAI_TEST_CHECK_MODEL")); fromEnv != "" {
		checkModel = fromEnv
	}
	if checkModel == rcEffortOff || checkModel == "none" {
		return ""
	}
	return checkModel
}

// rcTestClaimsAvailable reports whether the author wrote enough, in the pull
// request or the commit messages, or the maintainers in their instructions,
// to state a behaviour. A one-word commit message with no description states
// none, and a claim made up from the diff would only describe the code.
func rcTestClaimsAvailable(prTitle, prBody, commitMessages, instructions string) bool {
	if strings.TrimSpace(instructions) != "" {
		return true
	}
	authorWords := strings.Fields(prTitle + " " + prBody + " " + commitMessages)
	return len(authorWords) >= rcTestMinClaimWords
}

var rcTestDocExts = map[string]bool{".md": true, ".mdx": true, ".rst": true, ".txt": true, ".adoc": true}

// rcTestDocPath reports a documentation file: by extension, or under a docs
// directory.
func rcTestDocPath(filePath string) bool {
	lower := strings.ToLower(filePath)
	if rcTestDocExts[path.Ext(lower)] {
		return true
	}
	for _, segment := range strings.Split(path.Dir(lower), "/") {
		if segment == "docs" || segment == "doc" || segment == "documentation" {
			return true
		}
	}
	return false
}

// rcTestFilePath reports a test file.
func rcTestFilePath(filePath string) bool {
	if rcTestDocPath(filePath) {
		return false
	}
	return rcLooksLikeTest(filePath) || rcRiskTestOrDoc(filePath)
}

// rcTestLaneReads is the changed files the finder has something to say
// about: code and tests, not documentation, lockfiles or generated files.
func rcTestLaneReads(changed []string) []string {
	vendorBump := rcVendorBump(changed)
	var reads []string
	for _, changedPath := range changed {
		if rcFileKindOf(changedPath, vendorBump) != rcFileReview || rcTestDocPath(changedPath) {
			continue
		}
		reads = append(reads, changedPath)
	}
	return reads
}

// start launches the finder, and the check behind it, beside the defect
// review. finderCtx bounds the finder (the review's own deadline); checkCtx
// is the publication context the check derives its clock from. reviewOpts is
// the main reviewer's options: the lane's agents clone its tools and prompt.
// Starting twice, or starting a nil lane, does nothing.
func (lane *rcTestLane) start(finderCtx, checkCtx context.Context, reviewOpts agent.Options) {
	if lane == nil || lane.outcome != nil {
		return
	}
	lane.outcome = make(chan rcTestLaneOutcome, 1)
	reads := rcTestLaneReads(lane.config.ChangedPaths)
	switch {
	case len(reads) == 0:
		fmt.Fprintln(os.Stderr, "  test review: the change touches only documentation or generated files — finder not run")
		lane.outcome <- rcTestLaneOutcome{finder: rcTestFinderSkipped, note: "the change touches only documentation or generated files"}
		return
	case lane.config.FinderModel == "" || lane.config.RunAgent == nil:
		fmt.Fprintf(os.Stderr, "  test review: stage %s is off — reporting skipped tests only (the review profile or KAI_SPEC_TESTS_MODEL turned it off)\n", rcStageSpecTests)
		lane.outcome <- rcTestLaneOutcome{finder: rcTestFinderOff, note: "stage " + rcStageSpecTests + " is off"}
		return
	case lane.config.CheckModel == "":
		// Nothing from the finder is published unchecked, so a finder with
		// no check behind it would be paid for and thrown away.
		fmt.Fprintf(os.Stderr, "  test review: stage %s is off, so the finder is not run — reporting skipped tests only (the review profile or KAI_TEST_CHECK_MODEL turned it off)\n", rcStageTestCheck)
		lane.outcome <- rcTestLaneOutcome{finder: rcTestFinderOff, note: "stage " + rcStageTestCheck + " is off, and the finder's findings are not published unchecked"}
		return
	}
	finderCtx, cancelFinder := context.WithCancel(finderCtx)
	checkCtx, cancelCheck := context.WithCancel(checkCtx)
	lane.cancel = func() {
		cancelFinder()
		cancelCheck()
	}
	fmt.Fprintf(os.Stderr, "  test review: finder %s (effort %s), check %s\n",
		lane.config.FinderModel, rcEffortLabel(lane.config.FinderEffort), lane.config.CheckModel)
	go func() {
		lane.outcome <- lane.run(finderCtx, checkCtx, reviewOpts, reads)
	}()
}

// run is the lane's model work: the finder, the proof contract, the check.
func (lane *rcTestLane) run(finderCtx, checkCtx context.Context, reviewOpts agent.Options, reads []string) rcTestLaneOutcome {
	started := time.Now()
	finderOpts := rcTestFinderOptions(reviewOpts, lane.config, reads)
	finderResult, finderErr := lane.config.RunAgent(finderCtx, rcStageSpecTests, finderOpts)
	if finderErr != nil {
		fmt.Fprintf(os.Stderr, "  test review: finder failed after %s: %v\n", time.Since(started).Round(time.Second), finderErr)
		return rcTestLaneOutcome{finder: rcTestFinderFailed, note: "the finder's run failed"}
	}
	finderText := ""
	if finderResult != nil {
		finderText = finderResult.FinalText
	}
	finderUsage := rcTestUsageOf(rcStageSpecTests, lane.config.FinderModel, started, finderResult)
	finderAnswer := rcParseTestFinderOutput(finderText)
	if finderAnswer.problem != "" {
		fmt.Fprintf(os.Stderr, "  test review: %s, after %s — nothing from the finder is published; its answer is in the record\n", finderAnswer.problem, time.Since(started).Round(time.Second))
		return rcTestLaneOutcome{finder: rcTestFinderFailed, note: finderAnswer.problem, finderAnswer: finderAnswer.block, usage: []rcTestStageUsage{finderUsage}}
	}
	claims, bullets := finderAnswer.claims, finderAnswer.bullets
	if !lane.config.ClaimsAvailable {
		claims = nil
	}
	findings, dropped := rcTestContractFilter(bullets)
	fmt.Fprintf(os.Stderr, "  test review: finder listed %d claim(s) and proposed %d finding(s), %d dropped for lack of a subject, test location or counterexample, in %s\n",
		len(claims), len(bullets), dropped, time.Since(started).Round(time.Second))
	outcome := rcTestLaneOutcome{finder: rcTestFinderRan, claims: claims, findings: findings, proposed: len(bullets), dropped: dropped, finderAnswer: finderAnswer.block, usage: []rcTestStageUsage{finderUsage}}
	if len(findings) == 0 {
		return outcome
	}
	checkStarted := time.Now()
	checkCtx, cancelCheck := context.WithTimeout(checkCtx, rcTestCheckTimeout)
	defer cancelCheck()
	checkNote, checkResult := rcRunTestCheck(checkCtx, lane.config, reviewOpts, outcome.findings)
	if checkNote != "" {
		outcome.note = checkNote
	}
	checkUsage := rcTestUsageOf(rcStageTestCheck, lane.config.CheckModel, checkStarted, checkResult)
	outcome.usage = append(outcome.usage, checkUsage)
	fmt.Fprintf(os.Stderr, "  test review: check done in %s\n", time.Since(checkStarted).Round(time.Second))
	return outcome
}

// sameAsDefectAsk is the call finish makes to ask which findings repeat a
// published defect, on the check's model; nil on a nil lane or when the
// check names no model.
func (lane *rcTestLane) sameAsDefectAsk(ctx context.Context, prov provider.Provider) rcTestAsk {
	if lane == nil {
		return nil
	}
	return rcTestSameAsk(ctx, prov, lane.config.CheckModel, lane.config.CallLog)
}

// stop cancels whatever the lane still has running. Safe at any time, on a
// lane that never started and more than once.
func (lane *rcTestLane) stop() {
	if lane == nil || lane.cancel == nil {
		return
	}
	lane.cancel()
}

// finish waits for the lane, up to wait, and assembles its record: the
// finder's checked findings and the skipped tests, less what the defect
// review already publishes, ranked and capped. defects is the defect
// review's allegations. A lane that was never started reports skipped tests
// only; a nil lane returns nil. sameAsDefect asks which findings repeat a
// defect (rcTestSameAsk); nil folds by location only.
func (lane *rcTestLane) finish(wait time.Duration, defects []rcAllegationResult, sameAsDefect rcTestAsk) *rcTestLaneReview {
	if lane == nil {
		return nil
	}
	outcome := rcTestLaneOutcome{finder: rcTestFinderSkipped, note: "the lane was not started"}
	if lane.outcome != nil {
		select {
		case outcome = <-lane.outcome:
		case <-time.After(wait):
			fmt.Fprintf(os.Stderr, "  test review: still running %s after the defect review — continuing without it\n", wait)
			outcome = rcTestLaneOutcome{finder: rcTestFinderFailed, note: "the lane did not finish in time"}
		}
	}
	lane.stop()
	skipped := rcTestSkipFindings(lane.config.RawDiff)
	record := rcAssembleTestReview(outcome, skipped, defects, lane.config.ClaimsAvailable, sameAsDefect)
	counts := record.Counts
	fmt.Fprintf(os.Stderr, "  test review: proposed %d, dropped by contract %d, refuted %d, unverified %d, confirmed %d (also defects %d), skipped tests %d, published %d\n",
		counts.Proposed, counts.DroppedByContract, counts.Refuted, counts.Unverified, counts.Confirmed, counts.AlsoDefects, counts.SkippedTests, counts.Published)
	return record
}
