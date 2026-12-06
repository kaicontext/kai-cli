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

// rcTestSkipSentence says what the added directives do, a sentence for each
// kind present. A skip call inside a test's body is usually behind a
// condition, so its sentence says where it bites and does not claim the test
// never runs, whatever other directives the file gains beside it: the first
// real run of the lane (kai-engine#58) reported a new test's "skip when git
// is missing" as a test that no longer runs.
func rcTestSkipSentence(directives []string) string {
	var only, runtime, outright []string
	for _, directive := range directives {
		quoted := "`" + directive + "`"
		switch {
		case strings.HasSuffix(directive, ".only"):
			only = append(only, quoted)
		case rcTestRuntimeSkip(directive):
			runtime = append(runtime, quoted)
		default:
			outright = append(outright, quoted)
		}
	}
	var sentences []string
	if len(only) > 0 {
		sentences = append(sentences, "This change adds "+strings.Join(only, ", ")+", so every other test in the file stops running.")
	}
	if len(outright) > 0 {
		sentences = append(sentences, "This change adds "+strings.Join(outright, ", ")+", so the test no longer runs and passes without checking anything.")
	}
	if len(runtime) > 0 {
		sentences = append(sentences, "This change adds a skip ("+strings.Join(runtime, ", ")+"). Wherever its condition holds, including on the machine that runs CI, the test passes without checking anything.")
	}
	return strings.Join(sentences, " ")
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
// sameAsDefect asks which findings repeat a defect; nil folds by location
// only.
func rcAssembleTestReview(outcome rcTestLaneOutcome, skipped []rcTestFinding, defects []rcAllegationResult, claimsAvailable bool, sameAsDefect rcTestAsk) *rcTestLaneReview {
	record := &rcTestLaneReview{
		Finder:          outcome.finder,
		Note:            outcome.note,
		FinderAnswer:    outcome.finderAnswer,
		Usage:           append([]rcTestStageUsage{}, outcome.usage...),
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
	foldedByLocation := rcTestFoldDefects(record.Findings, defects)
	foldedByAsking := rcTestFoldSameAsDefect(record.Findings, defects, sameAsDefect)
	counts.AlsoDefects = foldedByLocation + foldedByAsking
	for _, skip := range skipped {
		skip.ID = len(record.Findings) + 1
		record.Findings = append(record.Findings, skip)
	}
	counts.Published = rcTestRankAndCap(record.Findings, rcTestLaneCap)
	record.Counts = counts
	record.Section = rcTestSection(record.Findings)
	return record
}
