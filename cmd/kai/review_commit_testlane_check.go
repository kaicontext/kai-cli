package main

// The test check: the lane's own verification, apart from the defect
// fact-check. The defect check refutes test advice that names no missing
// requirement (its rule 9) and its selection skips missing coverage; both are
// right for defects and would drop most of this lane. Here the question is
// narrower and mechanical: does any test fail on the finding's
// counterexample? One that does refutes the finding, and the reason cites it.
// A finding the check cannot settle stays unverified and is never published.

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/kaicontext/kai-engine/agent"
)

// rcTestCheckMarker opens the check's machine-read answer.
const rcTestCheckMarker = "===TEST-CHECK==="

const rcTestCheckSystem = `You are checking proposed findings about a change's TESTS before any is published. Each says the current tests would let something through and names a counterexample: an input, or a one-line wrong version of the code, that the tests would pass. Your job is to try to prove each finding wrong. You have read-only tools and nobody to ask.

FOR EACH FINDING, in order:
1. Open the test it cites and its subject (the changed line, or the author's claim in AUTHOR CONTEXT). If the finding misdescribes them (the test does assert that value, the line is not part of this change, the author never said that), it is refuted: cite the line that shows it.
   The counterexample must be a WRONG version: one that gives a different result for some input, or an input the code mishandles. A rewrite that behaves the same for every input ("total -= total/10" as "total = total*9/10" where both round alike, a renamed variable, a reordered sum) is not one, and neither is "this input is not tested" with no wrong version that passes: refuted, citing the changed line.
2. Look for a test that would FAIL on the counterexample. Search the tests in the change and the tests outside it: kai_dependents on the source file, kai_grep for the function, route or setting name under the test directories, integration and end-to-end tests included. Read a candidate before you rely on it: trace the counterexample through its inputs and its assertions. If one would fail, the finding is refuted: cite that test as path:line and say why it fails.
3. If you searched and no test would fail, the finding is confirmed. Rate what shipping the counterexample would cost: high (money, access, lost data, or a behaviour the author states the change has), medium (a wrong result on plausible input), low (unusual input, or tests that are only harder to maintain).
4. If you cannot settle it (a file you cannot find, a fixture or generated value you cannot read, turns running out), it is unverified. Never guess. Unverified is not published and costs nothing; a wrong "confirmed" costs the reader's trust in every finding beside it.

A [too-much] finding has no failing test to look for: it is confirmed when the tests it cites do what it says (they assert call order, private state or a whole snapshot; or they all take the one path it names), and refuted, citing the line, when they do not.

End with this block exactly once, one line per finding, nothing after it:
` + rcTestCheckMarker + `
[1] confirmed | importance: high|medium|low | reason: <where you searched and why nothing fails>
[2] refuted | test: path:line | reason: <why that test fails on the counterexample, or what the finding got wrong>
[3] unverified | reason: <what you could not read or settle>`

// rcTestCheckTurns is the check's turn budget: a few to orient, then some
// per finding, capped.
func rcTestCheckTurns(findings int) int {
	turns := 6 + 4*findings
	if turns > 40 {
		turns = 40
	}
	return turns
}

// rcTestCheckPrompt lists the findings for the check.
func rcTestCheckPrompt(findings []rcTestFinding, changed []string) string {
	var prompt strings.Builder
	prompt.WriteString("FILES THIS CHANGE TOUCHES:\n")
	prompt.WriteString(rcTestFileList("", changed, "none listed"))
	prompt.WriteString("\nPROPOSED TEST FINDINGS:\n")
	for _, finding := range findings {
		fmt.Fprintf(&prompt, "\n[%d] [%s] %s\n    subject: %s\n    test: %s\n    counterexample: %s\n",
			finding.ID, finding.Question, finding.Finding, finding.Subject, finding.Test, finding.Counterexample)
	}
	return prompt.String()
}

// rcTestStageHooks logs a lane agent's tool calls under its stage.
func rcTestStageHooks(stage string) agent.Hooks {
	return agent.Hooks{OnToolCall: func(name, inputJSON string) {
		fmt.Fprintf(os.Stderr, "  [%s] → %s %s\n", stage, name, rcOneLine(inputJSON, 70))
	}}
}

// rcTestCheckOptions is the check's agent: the reviewer's tools, the check's
// own brief, and the author context and diff the reviewer was given, so "the
// author never said that" can be settled.
func rcTestCheckOptions(reviewOpts agent.Options, config rcTestLaneConfig, findings []rcTestFinding) agent.Options {
	checkOpts := reviewOpts
	checkOpts.Model = config.CheckModel
	checkOpts.ReasoningEffort = config.CheckEffort
	checkOpts.System = rcTestCheckSystem
	checkOpts.Prompt = reviewOpts.Prompt + "\n\n" + rcTestCheckPrompt(findings, config.ChangedPaths)
	checkOpts.MaxTurns = rcTestCheckTurns(len(findings))
	checkOpts.SessionStore = nil
	checkOpts.SessionID = ""
	checkOpts.CacheKey = rcNewCacheKey(rcStageTestCheck)
	checkOpts.TaskName = "review-commit-" + rcStageTestCheck
	checkOpts.Hooks = rcTestStageHooks(rcStageTestCheck)
	return checkOpts
}

// rcRunTestCheck checks findings in place. Every finding leaves with a
// status: the check's verdict, or unverified when the check failed, did not
// answer for it, or never saw it (past rcTestLaneMaxChecked). The returned
// note says when the check as a whole did not run to an answer; the result
// is the check agent's, nil when its run failed.
func rcRunTestCheck(ctx context.Context, config rcTestLaneConfig, reviewOpts agent.Options, findings []rcTestFinding) (note string, checkResult *agent.Result) {
	checked := findings
	if len(checked) > rcTestLaneMaxChecked {
		checked = findings[:rcTestLaneMaxChecked]
		for i := rcTestLaneMaxChecked; i < len(findings); i++ {
			findings[i].Status = rcTestUnverified
			findings[i].Reason = fmt.Sprintf("not checked: the check takes the first %d proposals", rcTestLaneMaxChecked)
		}
	}
	for i := range checked {
		checked[i].Status = rcTestUnverified
		checked[i].Reason = "the check did not run"
	}
	checkOpts := rcTestCheckOptions(reviewOpts, config, checked)
	checkResult, checkErr := config.RunAgent(ctx, rcStageTestCheck, checkOpts)
	if checkErr != nil {
		fmt.Fprintf(os.Stderr, "  test review: check failed: %v — nothing from the finder is published\n", checkErr)
		return "the test check's run failed", nil
	}
	checkText := ""
	if checkResult != nil {
		checkText = checkResult.FinalText
	}
	if !rcApplyTestCheck(checkText, checked) {
		fmt.Fprintf(os.Stderr, "  test review: check ended without a %s block — nothing from the finder is published\n", rcTestCheckMarker)
		return "the test check ended without an answer", checkResult
	}
	return "", checkResult
}

var (
	rcTestVerdictRe    = regexp.MustCompile(`(?i)^\[(\d+)\]\s*(confirmed|refuted|unverified)\b(.*)$`)
	rcTestImportanceRe = regexp.MustCompile(`(?i)\|\s*importance:\s*(high|medium|low)\b`)
	rcTestCaughtByRe   = regexp.MustCompile(`(?i)\|\s*test:\s*([^|]*)`)
	rcTestReasonRe     = regexp.MustCompile(`(?i)\|\s*reason:\s*(.*)$`)
)

// rcApplyTestCheck writes the check's verdicts onto findings. A finding the
// answer has no line for becomes unverified, as does a "confirmed" with no
// reason: the check is asked to say where it searched. answered is false
// when the block is missing, and the findings are left as they were.
func rcApplyTestCheck(text string, findings []rcTestFinding) (answered bool) {
	markerAt := strings.LastIndex(text, rcTestCheckMarker)
	if markerAt < 0 {
		return false
	}
	byID := map[int]*rcTestFinding{}
	for i := range findings {
		findings[i].Status = rcTestUnverified
		findings[i].Reason = "the check gave no verdict for it"
		byID[findings[i].ID] = &findings[i]
	}
	for _, line := range strings.Split(text[markerAt+len(rcTestCheckMarker):], "\n") {
		verdict := rcTestVerdictRe.FindStringSubmatch(strings.TrimSpace(line))
		if verdict == nil {
			continue
		}
		// The pattern admits digits only; a number too large for an int
		// matches no finding.
		id, convErr := strconv.Atoi(verdict[1])
		if convErr != nil {
			continue
		}
		finding, known := byID[id]
		if !known {
			continue
		}
		fields := verdict[3]
		reason := ""
		if match := rcTestReasonRe.FindStringSubmatch(fields); match != nil {
			reason = strings.TrimSpace(match[1])
		}
		finding.Reason, finding.CaughtBy, finding.Importance = reason, "", ""
		switch strings.ToLower(verdict[2]) {
		case rcTestConfirmed:
			if reason == "" {
				finding.Status, finding.Reason = rcTestUnverified, "the check confirmed it without saying where it searched"
				continue
			}
			finding.Status = rcTestConfirmed
			finding.Importance = "medium"
			if match := rcTestImportanceRe.FindStringSubmatch(fields); match != nil {
				finding.Importance = strings.ToLower(match[1])
			}
		case rcTestRefuted:
			finding.Status = rcTestRefuted
			if match := rcTestCaughtByRe.FindStringSubmatch(fields); match != nil {
				finding.CaughtBy = rcTestLocRe.FindString(match[1])
			}
		default:
			finding.Status = rcTestUnverified
		}
	}
	return true
}
