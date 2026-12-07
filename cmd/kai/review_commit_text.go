package main

// The review as text, for a person at a terminal (review-commit without
// --json).

import (
	"fmt"
	"io"
)

// rcTextReview is what text mode prints.
type rcTextReview struct {
	// Prose is the review as the model wrote it; "" when it wrote only the
	// strict block, and the parsed fields are printed in its place.
	Prose       string
	Note        string
	Risks       []string
	IntentMatch string
	// TestSection is the test lane's "Tests" section, "" for none.
	TestSection string
	// IssueSection is the "Issue criteria" section for the issues the pull
	// request is linked to, "" for none (review_commit_issues.go).
	IssueSection string
}

// rcWriteTextReview writes the review to out. The "Tests" section is written
// whether or not the model wrote prose: a review that falls back to the
// parsed fields still reports the tests a change skips.
func rcWriteTextReview(out io.Writer, review rcTextReview) {
	if review.Prose != "" {
		fmt.Fprintln(out, review.Prose)
		rcWriteSection(out, review.TestSection)
		if review.Note != "" {
			fmt.Fprintf(out, "\nBottom line: %s\n", review.Note)
		}
		rcWriteSection(out, review.IssueSection)
		return
	}
	if review.Note != "" {
		fmt.Fprintln(out, review.Note)
	}
	if len(review.Risks) == 0 {
		fmt.Fprintln(out, "No concerns — looks good.")
	} else {
		fmt.Fprintf(out, "\n%d concern(s):\n", len(review.Risks))
		for _, risk := range review.Risks {
			fmt.Fprintf(out, "  • %s\n", risk)
		}
	}
	rcWriteSection(out, review.TestSection)
	rcWriteSection(out, review.IssueSection)
	fmt.Fprintf(out, "\nIntent match: %s\n", review.IntentMatch)
}

// rcWriteSection writes one of the review's extra sections ("Tests", "Issue
// criteria") after a blank line, nothing when there is none.
func rcWriteSection(out io.Writer, section string) {
	if section == "" {
		return
	}
	fmt.Fprintf(out, "\n%s", section)
}
