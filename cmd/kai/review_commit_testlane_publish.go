package main

// What the test lane publishes: the confirmed findings and the skipped
// tests, less anything the defect review already publishes, ranked, and cut
// to rcTestLaneCap. The record keeps every finding with its status and rank;
// the "Tests" section holds only the published ones.

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/kaicontext/kai-engine/gatereview"
)

// rcTestSkipFindings reports the tests a change skips or marks .only, one
// finding per test file, with no model: the engine's skip check
// (gatereview.NewlySkippedTests) reads the added lines of test files.
func rcTestSkipFindings(rawDiff string) []rcTestFinding {
	skipped := gatereview.NewlySkippedTests(rawDiff)
	if len(skipped) == 0 {
		return nil
	}
	addedLines := rcAddedLines(rawDiff)
	var files []string
	directivesByFile := map[string][]string{}
	for _, entry := range skipped {
		file, directive, ok := strings.Cut(entry, ": ")
		if !ok {
			continue
		}
		if _, seen := directivesByFile[file]; !seen {
			files = append(files, file)
		}
		directivesByFile[file] = append(directivesByFile[file], directive)
	}
	var findings []rcTestFinding
	for _, file := range files {
		directives := directivesByFile[file]
		location := file
		if line := rcTestAddedLineWith(addedLines[file], directives[0]); line > 0 {
			location = file + ":" + strconv.Itoa(line)
		}
		findings = append(findings, rcTestFinding{
			Question:   rcTestQuestionWeaker,
			Finding:    rcTestSkipSentence(directives),
			Subject:    location,
			Test:       location,
			Status:     rcTestConfirmed,
			Reason:     "the change adds the directive to a test file",
			Importance: "high",
			Source:     rcTestSourceSkipCheck,
		})
	}
	return findings
}

// rcTestAddedLineWith is the new-side line of the first added line holding
// directive, 0 when none is found.
func rcTestAddedLineWith(lines []rcHint, directive string) int {
	for _, line := range lines {
		if line.Added && strings.Contains(line.Code, directive) {
			return line.Line
		}
	}
	return 0
}

// rcTestRuntimeSkip reports a directive that is a call inside a test's body
// (t.Skip, pytest.skip, skipTest), which skips only when the code reaches it,
// as opposed to one that marks the test skipped outright (it.skip, @skip).
func rcTestRuntimeSkip(directive string) bool {
	return strings.HasSuffix(strings.TrimSpace(directive), "(") && !strings.HasPrefix(directive, "@")
}

// rcTestSkipSentence says what the added directives do. A skip call inside a
// test's body is usually behind a condition, so the sentence says where it
// bites and does not claim the test never runs: the first real run of the
// lane (kai-engine#58) reported a new test's "skip when git is missing" as
// a test that no longer runs.
func rcTestSkipSentence(directives []string) string {
	quoted := make([]string, len(directives))
	onlyCount, runtimeCount := 0, 0
	for i, directive := range directives {
		quoted[i] = "`" + directive + "`"
		if strings.HasSuffix(directive, ".only") {
			onlyCount++
		}
		if rcTestRuntimeSkip(directive) {
			runtimeCount++
		}
	}
	list := strings.Join(quoted, ", ")
	switch {
	case onlyCount == len(directives):
		return "This change adds " + list + ", so every other test in the file stops running."
	case onlyCount > 0:
		return "This change adds " + list + ": the skipped tests no longer run, and .only stops every other test in the file."
	case runtimeCount == len(directives):
		return "This change adds a skip (" + list + "). Wherever its condition holds, including on the machine that runs CI, the test passes without checking anything."
	}
	return "This change adds " + list + ", so the test no longer runs and passes without checking anything."
}

// rcTestDefectRadius is how close, in lines of the same file, a published
// defect must sit to a test finding's test for the two to be one point.
const rcTestDefectRadius = 3

// rcTestFoldDefects marks the confirmed findings the defect review already
// publishes, and returns how many. A defect that cites a test (within
// rcTestDefectRadius lines) says that test cannot fail, so it is the same
// point as a would-fail finding on that test, which then appears once, as the
// defect. Findings under the other questions say something else about the
// same test (a stated behaviour nothing covers, a case left out) and stay:
// the first real run of the lane (kai-engine#58) lost two of those to a
// defect about a discarded result, because the fold went by location alone.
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
			finding.Status = rcTestIsDefect
			finding.Reason = fmt.Sprintf("published as defect %d", defect.ID)
			folded++
			break
		}
	}
	return folded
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

var rcTestImportanceOrder = map[string]int{"high": 0, "medium": 1, "low": 2}

// rcTestRankAndCap ranks the confirmed findings and publishes the first
// limit. Skipped tests come first: they are certain, and a test that does
// not run verifies nothing. Then by what the unverified behaviour would
// cost, then in the finder's order.
func rcTestRankAndCap(findings []rcTestFinding, limit int) (published int) {
	var confirmed []int
	for i, finding := range findings {
		if finding.Status == rcTestConfirmed {
			confirmed = append(confirmed, i)
		}
	}
	sort.SliceStable(confirmed, func(x, y int) bool {
		first, second := findings[confirmed[x]], findings[confirmed[y]]
		firstSkip, secondSkip := first.Source == rcTestSourceSkipCheck, second.Source == rcTestSourceSkipCheck
		if firstSkip != secondSkip {
			return firstSkip
		}
		return rcTestImportanceRank(first.Importance) < rcTestImportanceRank(second.Importance)
	})
	for position, i := range confirmed {
		findings[i].Rank = position + 1
		findings[i].Published = position < limit
		if findings[i].Published {
			published++
		}
	}
	return published
}

func rcTestImportanceRank(importance string) int {
	if rank, known := rcTestImportanceOrder[importance]; known {
		return rank
	}
	return len(rcTestImportanceOrder)
}

// rcTestSection renders the published findings as the review's "Tests"
// section, "" when there are none. It says what the section is, so a reader
// does not count its points as defects.
func rcTestSection(findings []rcTestFinding) string {
	var published []rcTestFinding
	for _, finding := range findings {
		if finding.Published {
			published = append(published, finding)
		}
	}
	if len(published) == 0 {
		return ""
	}
	sort.SliceStable(published, func(x, y int) bool { return published[x].Rank < published[y].Rank })
	var section strings.Builder
	section.WriteString("### Tests\n\n")
	section.WriteString("What the tests would let through. These are not defects in the change and do not affect the score.\n")
	for _, finding := range published {
		fmt.Fprintf(&section, "\n- `%s`: %s", finding.Test, finding.Finding)
		if finding.Source == rcTestSourceFinder {
			fmt.Fprintf(&section, " The tests would pass with: %s", finding.Counterexample)
		}
	}
	section.WriteString("\n")
	return section.String()
}

// rcAssembleTestReview builds the lane's record from the model stages'
// outcome, the skipped tests and the defect review's allegations.
func rcAssembleTestReview(outcome rcTestLaneOutcome, skipped []rcTestFinding, defects []rcAllegationResult, claimsAvailable bool) *rcTestLaneReview {
	record := &rcTestLaneReview{
		Finder:          outcome.finder,
		Note:            outcome.note,
		FinderAnswer:    outcome.finderAnswer,
		ClaimsAvailable: claimsAvailable,
		Claims:          append([]rcTestClaim{}, outcome.claims...),
		Findings:        append([]rcTestFinding{}, outcome.findings...),
	}
	counts := rcTestCounts{Proposed: outcome.proposed, DroppedByContract: outcome.dropped, SkippedTests: len(skipped)}
	for _, finding := range record.Findings {
		switch finding.Status {
		case rcTestConfirmed:
			counts.Confirmed++
		case rcTestRefuted:
			counts.Refuted++
		default:
			counts.Unverified++
		}
	}
	counts.AlsoDefects = rcTestFoldDefects(record.Findings, defects)
	for _, skip := range skipped {
		skip.ID = len(record.Findings) + 1
		record.Findings = append(record.Findings, skip)
	}
	counts.Published = rcTestRankAndCap(record.Findings, rcTestLaneCap)
	record.Counts = counts
	record.Section = rcTestSection(record.Findings)
	return record
}
