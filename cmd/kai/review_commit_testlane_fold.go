package main

// One point, published once. A test finding and a defect can say the same
// thing: "the fallback test passes with the timeout removed" as a defect, and
// "nothing tests the 5s bound" as a test finding. Two steps keep such a point
// to the defect:
//
//  1. A defect that cites a test says that test cannot fail, which is a
//     would-fail finding on the same test: folded by location, no model.
//  2. For the rest, one short call asks which findings a published defect
//     already makes. Words do not settle it: on kai-engine#58 the pair above
//     shared 6% of their words, and two findings that were NOT the defect's
//     point cited the same test line as it.
//
// Any failure of the call leaves the findings as they were, and says so in
// the log: a repeat beside a defect costs less than a finding wrongly hidden.

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"
)

// rcTestDefectRadius is how close, in lines of the same file, a published
// defect must sit to a test finding's test for the two to be one point.
const rcTestDefectRadius = 3

// rcTestFoldDefects marks the confirmed would-fail findings a published
// defect already makes, by location, and returns how many.
func rcTestFoldDefects(findings []rcTestFinding, defects []rcAllegationResult) int {
	folded := 0
	for i := range findings {
		finding := &findings[i]
		if finding.Status != rcTestConfirmed || finding.Question != rcTestQuestionWouldFail {
			continue
		}
		testPath, testLine, located := rcTestSplitLocation(finding.Test)
		if !located {
			continue
		}
		for _, defect := range defects {
			if defect.Status != rcStatusSupported || !rcTestDefectCites(defect.Issue, testPath, testLine) {
				continue
			}
			rcTestMarkAsDefect(finding, defect.ID)
			folded++
			break
		}
	}
	return folded
}

func rcTestMarkAsDefect(finding *rcTestFinding, defectID int) {
	finding.Status = rcTestIsDefect
	finding.Reason = fmt.Sprintf("published as defect %d", defectID)
}

func rcTestDefectCites(issue, testPath string, testLine int) bool {
	for _, cited := range rcIssueLocations(issue) {
		distance := cited.line - testLine
		if distance < 0 {
			distance = -distance
		}
		if cited.path == testPath && distance <= rcTestDefectRadius {
			return true
		}
	}
	return false
}

// rcTestSplitLocation splits "path:line".
func rcTestSplitLocation(location string) (filePath string, line int, ok bool) {
	colonAt := strings.LastIndex(location, ":")
	if colonAt <= 0 {
		return "", 0, false
	}
	line, convErr := strconv.Atoi(location[colonAt+1:])
	if convErr != nil || line <= 0 {
		return "", 0, false
	}
	return location[:colonAt], line, true
}

// rcTestAsk sends one prompt to a model and returns its answer.
type rcTestAsk func(user string) (string, error)

const rcTestSameSystem = `A code review publishes DEFECTS, and beside them TEST FINDINGS: places where the tests would pass on a wrong version of the code. Say which test findings a defect already makes, so no point is posted twice.

A test finding repeats a defect when the defect already tells the reader the same thing: the same test, or the same missing test, lets through the same wrong behaviour. The wording and the cited line may differ. "The fallback test still passes with the 5s timeout removed" and "nothing tests the 5s bound" are one point.

It does not repeat the defect when it names a behaviour, input or branch the defect does not mention, even about the same test or the same function: a defect about a discarded return value does not cover "the JSON parsing is untested". A defect in the code under test is never repeated by a finding about its tests. When unsure, it does not repeat: a wrong fold hides a real finding.

Reply with one line per repeat, "F2 = D1", meaning test finding F2 repeats defect D1. Reply NONE when no finding repeats a defect. Nothing else.`

// rcTestSameMaxTokens leaves room for a reasoning model's thinking before a
// few short lines (see rcGroupMaxTokens).
const rcTestSameMaxTokens = 4096

var rcTestSameLineRe = regexp.MustCompile(`(?i)^\s*(?:[-*]\s*)?F(\d+)\s*=\s*D(\d+)\s*[.,;]?\s*$`)

// rcTestSameAsk is the call rcTestFoldSameAsDefect makes in a review, nil
// when no model is named for the check. callLog records it (nil records
// nothing).
func rcTestSameAsk(ctx context.Context, prov provider.Provider, model string, callLog *rcCallLog) rcTestAsk {
	if model == "" || prov == nil {
		return nil
	}
	return func(user string) (string, error) {
		askCtx, cancelAsk := context.WithTimeout(ctx, 60*time.Second)
		defer cancelAsk()
		response, sendErr := rcSend(rcCostStage(askCtx, rcStageTestCheck), prov, provider.Request{
			Model:           model,
			System:          rcTestSameSystem,
			MaxTokens:       rcTestSameMaxTokens,
			ReasoningEffort: "low",
			Messages:        []message.Message{{Role: message.RoleUser, Parts: []message.ContentPart{message.TextContent{Text: user}}}},
		}, callLog)
		if sendErr != nil {
			return "", sendErr
		}
		var answer strings.Builder
		for _, part := range response.Parts {
			if text, isText := part.(message.TextContent); isText {
				answer.WriteString(text.Text)
			}
		}
		if strings.TrimSpace(answer.String()) == "" {
			return "", fmt.Errorf("no answer (finish %s, %d output tokens)", response.FinishReason, response.OutputTokens)
		}
		return answer.String(), nil
	}
}

// rcTestFoldSameAsDefect asks which confirmed findings from the finder a
// published defect already makes, marks them, and returns how many. It asks
// only when there is something to compare, and changes nothing when ask is
// nil, fails, or answers with numbers it was not given.
func rcTestFoldSameAsDefect(findings []rcTestFinding, defects []rcAllegationResult, ask rcTestAsk) int {
	if ask == nil {
		return 0
	}
	var candidates []*rcTestFinding
	for i := range findings {
		if findings[i].Status == rcTestConfirmed && findings[i].Source == rcTestSourceFinder {
			candidates = append(candidates, &findings[i])
		}
	}
	var published []rcAllegationResult
	for _, defect := range defects {
		if defect.Status == rcStatusSupported {
			published = append(published, defect)
		}
	}
	if len(candidates) == 0 || len(published) == 0 {
		return 0
	}
	var prompt strings.Builder
	prompt.WriteString("DEFECTS:\n")
	for position, defect := range published {
		fmt.Fprintf(&prompt, "[D%d] %s\n", position+1, defect.Issue)
	}
	prompt.WriteString("\nTEST FINDINGS:\n")
	for position, finding := range candidates {
		fmt.Fprintf(&prompt, "[F%d] %s (test: %s) The tests would pass with: %s\n", position+1, finding.Finding, finding.Test, finding.Counterexample)
	}
	answer, askErr := ask(prompt.String())
	if askErr != nil {
		fmt.Fprintf(os.Stderr, "  test review: could not ask which findings repeat a defect (%v) — none folded\n", askErr)
		return 0
	}
	folded := 0
	for _, line := range strings.Split(answer, "\n") {
		match := rcTestSameLineRe.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		// The pattern admits digits only; a number too large for an int is
		// out of range below.
		findingNumber, _ := strconv.Atoi(match[1]) // digits only, see above
		defectNumber, _ := strconv.Atoi(match[2])  // digits only, see above
		if findingNumber < 1 || findingNumber > len(candidates) || defectNumber < 1 || defectNumber > len(published) {
			continue
		}
		finding := candidates[findingNumber-1]
		if finding.Status != rcTestConfirmed {
			continue
		}
		rcTestMarkAsDefect(finding, published[defectNumber-1].ID)
		folded++
	}
	fmt.Fprintf(os.Stderr, "  test review: %d of %d confirmed finding(s) repeat a published defect (asked: %s)\n", folded, len(candidates), rcOneLine(answer, 80))
	return folded
}
