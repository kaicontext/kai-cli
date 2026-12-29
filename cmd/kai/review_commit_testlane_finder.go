package main

// The test-review finder: its prompt, its answer, and the proof contract a
// proposal must keep before anything checks it.

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/kaicontext/kai-engine/agent"
	"github.com/kaicontext/kai-engine/boundary"
	"github.com/kaicontext/kai-engine/graph"
)

// rcTestFinderMarker opens the finder's machine-read answer.
const rcTestFinderMarker = "===TEST-REVIEW==="

// The five questions, as the finder tags them.
const (
	rcTestQuestionSpec      = "spec"
	rcTestQuestionWouldFail = "would-fail"
	rcTestQuestionTooLittle = "too-little"
	rcTestQuestionTooMuch   = "too-much"
	rcTestQuestionWeaker    = "weaker"
)

var rcTestQuestions = map[string]bool{
	rcTestQuestionSpec: true, rcTestQuestionWouldFail: true, rcTestQuestionTooLittle: true,
	rcTestQuestionTooMuch: true, rcTestQuestionWeaker: true,
}

// rcTestFinderSystem is the finder's whole brief. The examples are the
// spec's own; the "not a finding" list is what the defect review already
// bans or already reports.
const rcTestFinderSystem = `You are reviewing the TESTS of a change. You are not looking for defects in its code: other reviewers do that. You have its AUTHOR CONTEXT, INTENT and DIFF, read-only tools, and nobody to ask.

WHY THIS REVIEW EXISTS. Tests written after the code, often by the same agent that wrote it, tend to describe what the code does and not what it was meant to do. They pass, coverage rises, and they would still pass if the change were wrong. Find where that happened here, and prove each case.

WHAT TO READ, in this order, batching lookups in one turn:
1. Every test file in the diff, whole (kai_view).
2. For each changed source file, the tests that already cover it: the ones TESTS THAT COVER THE CHANGED FILES lists, kai_dependents on the file, and kai_grep for each changed function, route or setting name under the test directories. Tests outside the diff count as much as the ones in it.
3. The changed code, for each comparison, branch, error return, timeout and default it adds.

CLAIMS. A claim is a behaviour the AUTHOR says the change has, that someone could observe: "refunds over the limit are rejected". Take claims only from AUTHOR CONTEXT (the pull request's title and description, the commit messages) and from MAINTAINERS' INSTRUCTIONS. An implementation step ("add a helper") or a goal ("improve reliability") is not a claim. INTENT was inferred from the code, so it is context and never a source of claims: a claim made up from the diff only describes the code. List at most eight, shortest wording that keeps the author's meaning, and for each name the one test that would FAIL if the claim were false, as path:line, or none.

THE FIVE QUESTIONS
1. [spec] Does it test what the author says? A claim with no test that would fail if it were false. "The description says refunds over the limit are rejected. No test submits a refund above the limit."
2. [would-fail] Would the test fail if the change were wrong? An expected value computed by calling the code under test or copied from its output; the changed unit mocked out of its own test; assertions on truthiness, length or "no error" only; a snapshot generated from the new output. "expected is built by calling applyDiscount, so the test passes for any formula."
3. [too-little] A comparison, branch, error return or timeout the diff ADDS with no test at its boundary or on its failure path, and only where you can name the input. "qty > 50 is new. Tests use 10 and 100, so >= would pass. Nothing tests 50."
4. [too-much] Tests that pin how the code works and not what it does: call order on internal mocks, private fields, whole-object snapshots; or several tests that take the same path with no new input. "Four tests differ only in the customer name and take the same branch."
5. [weaker] Did existing tests get weaker? An assertion loosened, an expected value changed to the new output while the author does not say the behaviour changed, a test deleted. Quote the old and the new assertion. "toBe(2000) became toBeGreaterThan(0) in the same commit that changed the fee."

EVERY FINDING IS PROVED. It carries three things or it is discarded unread:
- subject: the claim, in quotes, or the path:line of the changed line it is about;
- test: the path:line of the test you examined (the closest one, when the point is that none covers the case);
- counterexample: an input, or a one-line wrong version of the code, that the CURRENT tests would pass. For [too-much], the behaviour-preserving change the test would wrongly fail on, or the one path the repeated tests all take. For [weaker], the wrong behaviour the old assertion caught and the new one lets through.
Before you write a finding, look for any test, anywhere in the repository, that fails on your counterexample. If one does, there is no finding.

NOT A FINDING, EVER: "add a test" or "more edge cases" with no named input; coverage numbers; a unit with no tests at all; test names, constants, structure or style; flakiness that needs a run to show; a test newly skipped or marked .only (reported without you); a defect in the code under test.

MOST CHANGES HAVE NO FINDING. An empty FINDINGS list is a correct answer, and a wrong finding costs the reader's trust in all of them. At most five, the one whose counterexample would hurt a user most first.

End with this block exactly once, nothing after it:
` + rcTestFinderMarker + `
CLAIMS:
- <claim> | test: path:line
- <claim> | test: none
FINDINGS:
- [spec|would-fail|too-little|too-much|weaker] <one sentence: what the tests let through> | subject: <"the claim" or path:line> | test: path:line | counterexample: <the input or the one-line wrong version>
Write "CLAIMS: none" when the author states no behaviour, and "FINDINGS: none" when there is nothing to report.`

// rcTestFinderBlock is what the finder's prompt adds to the main reviewer's:
// which files are tests, and whether there are claims to check them against.
func rcTestFinderBlock(config rcTestLaneConfig, reads []string) string {
	var block strings.Builder
	block.WriteString("\n\nTEST REVIEW. ")
	if config.ClaimsAvailable {
		block.WriteString("The author's claims are in AUTHOR CONTEXT above")
		if config.HasInstructions {
			block.WriteString(" and MAINTAINERS' INSTRUCTIONS")
		}
		block.WriteString(".\n")
	} else {
		block.WriteString("NO CLAIMS ARE AVAILABLE: the author wrote no description and next to nothing in the commit messages. Write \"CLAIMS: none\", skip question 1, and for question 5 report only what an assertion's own before and after show.\n")
	}
	var testFiles, sourceFiles []string
	for _, changedPath := range reads {
		if rcTestFilePath(changedPath) {
			testFiles = append(testFiles, changedPath)
		} else {
			sourceFiles = append(sourceFiles, changedPath)
		}
	}
	block.WriteString(rcTestFileList("TEST FILES IN THIS CHANGE (read each whole):", testFiles, "none: the change adds or edits no test, so look at the tests that already cover the files below"))
	block.WriteString(rcTestCoverageList(sourceFiles, config.CoveringTests))
	return block.String()
}

// rcTestCoveringMax caps the tests listed for one source file.
const rcTestCoveringMax = 8

// rcTestCoverageList names, for each changed source file, the test files the
// code graph records as covering it, so the finder starts from the tests
// outside the diff instead of searching for them. coveringTests may be nil
// (no graph): the files are then listed alone.
func rcTestCoverageList(sourceFiles []string, coveringTests func(sourcePath string) []string) string {
	var list strings.Builder
	list.WriteString("TESTS THAT COVER THE CHANGED FILES (from the code graph, which can miss some: search as well):\n")
	if len(sourceFiles) == 0 {
		list.WriteString("  (no source file changed: only tests did)\n")
		return list.String()
	}
	for i, sourceFile := range sourceFiles {
		if i == rcTestFileListMax {
			fmt.Fprintf(&list, "  ... and %d more changed file(s)\n", len(sourceFiles)-i)
			break
		}
		var covering []string
		if coveringTests != nil {
			covering = coveringTests(sourceFile)
		}
		switch {
		case len(covering) == 0:
			list.WriteString("  " + sourceFile + ": none recorded\n")
		case len(covering) > rcTestCoveringMax:
			fmt.Fprintf(&list, "  %s: %s, and %d more\n", sourceFile, strings.Join(covering[:rcTestCoveringMax], ", "), len(covering)-rcTestCoveringMax)
		default:
			list.WriteString("  " + sourceFile + ": " + strings.Join(covering, ", ") + "\n")
		}
	}
	return list.String()
}

// rcGraphCoveringTests answers which test files cover a source file from the
// review's code graph: the tests recorded against it, and the test files
// that import it. Nil without a graph.
func rcGraphCoveringTests(gdb *graph.DB, root string, readable *boundary.Boundary) func(sourcePath string) []string {
	if gdb == nil {
		return nil
	}
	chain := newRCGraphChain(gdb, root, readable)
	return func(sourcePath string) []string {
		covering := chain.Tests(sourcePath)
		listed := map[string]bool{}
		for _, testFile := range covering {
			listed[testFile] = true
		}
		for _, importer := range chain.Callers(sourcePath) {
			if rcTestFilePath(importer) && !listed[importer] {
				listed[importer] = true
				covering = append(covering, importer)
			}
		}
		return covering
	}
}

// rcTestFileListMax caps a file list in the finder's prompt.
const rcTestFileListMax = 40

func rcTestFileList(heading string, files []string, whenEmpty string) string {
	var list strings.Builder
	list.WriteString(heading + "\n")
	if len(files) == 0 {
		list.WriteString("  (" + whenEmpty + ")\n")
		return list.String()
	}
	for i, file := range files {
		if i == rcTestFileListMax {
			fmt.Fprintf(&list, "  ... and %d more\n", len(files)-i)
			break
		}
		list.WriteString("  " + file + "\n")
	}
	return list.String()
}

// rcTestFinderOptions is the finder's agent: the main reviewer's tools and
// prompt input, its own brief, model and cache key, and no session (so it
// cannot contend with the main reviewer's).
func rcTestFinderOptions(reviewOpts agent.Options, config rcTestLaneConfig, reads []string) agent.Options {
	finderOpts := reviewOpts
	finderOpts.Model = config.FinderModel
	finderOpts.ReasoningEffort = config.FinderEffort
	finderOpts.System = rcTestFinderSystem
	finderOpts.Prompt = reviewOpts.Prompt + rcTestFinderBlock(config, reads)
	finderOpts.SessionStore = nil
	finderOpts.SessionID = ""
	finderOpts.CacheKey = rcNewCacheKey(rcStageSpecTests)
	finderOpts.TaskName = "review-commit-" + rcStageSpecTests
	finderOpts.Hooks = rcTestStageHooks(rcStageSpecTests)
	return finderOpts
}

var (
	rcTestNoneRe      = regexp.MustCompile(`(?i)^(none|n/a|-|—)?\.?$`)
	rcTestQuestionRe  = regexp.MustCompile(`^\[([a-z-]+)\]\s*`)
	rcTestLocRe       = regexp.MustCompile(`[\w./@+\-\[\]()]+\.[A-Za-z0-9]+:\d+`)
	rcTestFieldSplit  = regexp.MustCompile(`\s\|\s*(subject|test|counterexample):\s*`)
	rcTestSectionHead = regexp.MustCompile(`(?i)^(CLAIMS|FINDINGS):\s*(.*)$`)
)

// rcTestFinderAnswerLimit caps how much of the finder's answer the record
// keeps, in characters.
const rcTestFinderAnswerLimit = 4000

// rcTestFinderAnswer is the finder's answer as read. problem is "" for an
// answer in the asked form, and otherwise says what was wrong with it: such
// an answer is a finder that did not finish, never one that found nothing.
// block is what the record keeps of the answer, so a failed read can be told
// from an empty answer afterwards.
type rcTestFinderAnswer struct {
	claims  []rcTestClaim
	bullets []string
	problem string
	block   string
}

// rcTestAnswerTail is the last limit characters of text.
func rcTestAnswerTail(text string, limit int) string {
	characters := []rune(strings.TrimSpace(text))
	if len(characters) <= limit {
		return string(characters)
	}
	return "…" + string(characters[len(characters)-limit+1:])
}

// rcTestFinderBlockText is the text of the finder's answer block: what
// follows the last marker that has a FINDINGS list after it. Models often
// close the block with the marker as well as opening it with one (3 of 9 runs
// on the lane's trial commits), and reading from the last marker then read an
// empty block as "nothing found". With no FINDINGS list anywhere it is what
// follows the last marker; ok is false when there is no marker.
func rcTestFinderBlockText(text string) (blockText string, ok bool) {
	parts := strings.Split(text, rcTestFinderMarker)
	if len(parts) < 2 {
		return "", false
	}
	for i := len(parts) - 1; i >= 1; i-- {
		for _, line := range strings.Split(parts[i], "\n") {
			if head := rcTestSectionHead.FindStringSubmatch(strings.TrimSpace(line)); head != nil && strings.EqualFold(head[1], "FINDINGS") {
				return parts[i], true
			}
		}
	}
	return parts[len(parts)-1], true
}

// rcParseTestFinderOutput reads the finder's answer: its claims, and its
// FINDINGS bullets as written. The brief asks for a FINDINGS list always
// ("FINDINGS: none" when there is nothing), so a block without one, or one
// whose findings are not bullets, is reported as a problem and not read as
// "nothing to report": the first real runs of the lane (kai-engine#58) had a
// finder answer with no claims and no findings on a commit where two other
// runs listed six claims, and nothing in the record said which it was.
func rcParseTestFinderOutput(text string) rcTestFinderAnswer {
	answer := rcTestFinderAnswer{block: rcTestAnswerTail(text, rcTestFinderAnswerLimit)}
	blockText, hasBlock := rcTestFinderBlockText(text)
	if !hasBlock {
		answer.problem = "the finder ended without an answer"
		return answer
	}
	section, sawFindings, unreadFindingLines := "", false, 0
	for _, line := range strings.Split(blockText, "\n") {
		line = strings.TrimSpace(line)
		if head := rcTestSectionHead.FindStringSubmatch(line); head != nil {
			section = strings.ToUpper(head[1])
			inline := strings.TrimSpace(head[2])
			if section == "FINDINGS" {
				sawFindings = true
				if !rcTestNoneRe.MatchString(inline) {
					unreadFindingLines++
				}
			}
			continue
		}
		item, isBullet := strings.CutPrefix(line, "- ")
		if !isBullet || strings.TrimSpace(item) == "" {
			if section == "FINDINGS" && !rcTestNoneRe.MatchString(line) {
				unreadFindingLines++
			}
			continue
		}
		switch section {
		case "CLAIMS":
			if claim, ok := rcParseTestClaim(item); ok {
				answer.claims = append(answer.claims, claim)
			}
		case "FINDINGS":
			answer.bullets = append(answer.bullets, strings.TrimSpace(item))
		}
	}
	switch {
	case !sawFindings:
		answer.problem = "the finder's answer has no FINDINGS list"
	case len(answer.bullets) == 0 && unreadFindingLines > 0:
		answer.problem = "the finder's findings are not in the form asked for"
	}
	return answer
}

// rcParseTestClaim reads "<claim> | test: path:line" or "| test: none". A
// claim whose test is not a location is recorded as verified by none.
func rcParseTestClaim(item string) (rcTestClaim, bool) {
	claimText, testText, hasTest := strings.Cut(item, "| test:")
	claimText = strings.TrimSpace(claimText)
	if claimText == "" || rcTestNoneRe.MatchString(claimText) {
		return rcTestClaim{}, false
	}
	claim := rcTestClaim{Claim: claimText, Test: "none"}
	if hasTest {
		if location := rcTestLocRe.FindString(testText); location != "" {
			claim.Test = location
		}
	}
	return claim, true
}

// rcTestFindingFromBullet reads one FINDINGS bullet. ok is false when it
// breaks the proof contract: no known question, no sentence, no subject, no
// test location, or no counterexample.
func rcTestFindingFromBullet(bullet string) (rcTestFinding, bool) {
	finding := rcTestFinding{Source: rcTestSourceFinder}
	question := rcTestQuestionRe.FindStringSubmatch(bullet)
	if question == nil || !rcTestQuestions[question[1]] {
		return finding, false
	}
	finding.Question = question[1]
	rest := bullet[len(question[0]):]
	// The sentence runs to the first field; each field to the next.
	fieldStarts := rcTestFieldSplit.FindAllStringSubmatchIndex(rest, -1)
	if len(fieldStarts) == 0 {
		return finding, false
	}
	finding.Finding = strings.TrimSpace(rest[:fieldStarts[0][0]])
	for i, fieldStart := range fieldStarts {
		valueEnd := len(rest)
		if i+1 < len(fieldStarts) {
			valueEnd = fieldStarts[i+1][0]
		}
		name := rest[fieldStart[2]:fieldStart[3]]
		value := strings.TrimSpace(rest[fieldStart[1]:valueEnd])
		switch name {
		case "subject":
			finding.Subject = value
		case "test":
			finding.Test = rcTestLocRe.FindString(value)
		case "counterexample":
			finding.Counterexample = value
		}
	}
	kept := finding.Finding != "" && finding.Test != "" &&
		!rcTestNoneRe.MatchString(finding.Subject) && !rcTestNoneRe.MatchString(finding.Counterexample)
	return finding, kept
}

// rcTestContractFilter keeps the proposals that carry a subject, a test
// location and a counterexample, numbered from 1 in the finder's order.
func rcTestContractFilter(bullets []string) (kept []rcTestFinding, dropped int) {
	for _, bullet := range bullets {
		finding, ok := rcTestFindingFromBullet(bullet)
		if !ok {
			dropped++
			continue
		}
		finding.ID = len(kept) + 1
		kept = append(kept, finding)
	}
	return kept, dropped
}
