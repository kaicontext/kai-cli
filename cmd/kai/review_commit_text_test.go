package main

import (
	"bytes"
	"strings"
	"testing"
)

const rcTextTestSection = "### Tests\n\n- `pay/pay_test.go:12`: This change adds `it.skip`, so the test no longer runs and passes without checking anything.\n"

// The "Tests" section is in the text output with prose and without it.
func TestTextReviewShowsTheTestsSectionWithAndWithoutProse(t *testing.T) {
	for name, review := range map[string]rcTextReview{
		"prose":                   {Prose: "The change does what it says.", Note: "Fine to merge.", TestSection: rcTextTestSection},
		"no prose":                {Note: "Fine to merge.", IntentMatch: "yes", TestSection: rcTextTestSection},
		"no prose, with concerns": {Risks: []string{"the retry has no limit"}, IntentMatch: "partial", TestSection: rcTextTestSection},
	} {
		var out bytes.Buffer
		rcWriteTextReview(&out, review)
		if !strings.Contains(out.String(), rcTextTestSection) {
			t.Errorf("%s: the Tests section is missing from:\n%s", name, out.String())
		}
	}
}

// With no test section the text is what it was before the lane.
func TestTextReviewWithoutATestsSectionIsUnchanged(t *testing.T) {
	var withProse bytes.Buffer
	rcWriteTextReview(&withProse, rcTextReview{Prose: "The change does what it says.", Note: "Fine to merge."})
	if want := "The change does what it says.\n\nBottom line: Fine to merge.\n"; withProse.String() != want {
		t.Errorf("prose output = %q, want %q", withProse.String(), want)
	}
	var fallback bytes.Buffer
	rcWriteTextReview(&fallback, rcTextReview{Note: "Fine to merge.", Risks: []string{"the retry has no limit"}, IntentMatch: "partial"})
	if want := "Fine to merge.\n\n1 concern(s):\n  • the retry has no limit\n\nIntent match: partial\n"; fallback.String() != want {
		t.Errorf("fallback output = %q, want %q", fallback.String(), want)
	}
	var clean bytes.Buffer
	rcWriteTextReview(&clean, rcTextReview{IntentMatch: "yes"})
	if want := "No concerns — looks good.\n\nIntent match: yes\n"; clean.String() != want {
		t.Errorf("clean output = %q, want %q", clean.String(), want)
	}
}
