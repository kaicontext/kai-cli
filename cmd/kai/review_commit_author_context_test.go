package main

import (
	"strings"
	"testing"
)

func TestAuthorContextBlockIsEmptyWithoutAuthorText(t *testing.T) {
	if got := rcAuthorContextBlock(" \n\t"); got != "" {
		t.Errorf("block for blank author context = %q, want empty", got)
	}
}

func TestAuthorContextBlockKeepsTheAuthorsWordsVerbatim(t *testing.T) {
	authorContext := "Simplify Add\n\nAdd now takes the fast path."
	want := rcAuthorContextHeading + authorContext + "\n\n"
	if got := rcAuthorContextBlock("\n" + authorContext + "\n"); got != want {
		t.Errorf("block = %q, want %q", got, want)
	}
}

func TestAuthorContextBlockCutsAtTheLimit(t *testing.T) {
	longContext := strings.Repeat("a", rcMaxAuthorContextBytes+10)
	got := rcAuthorContextBlock(longContext)
	want := rcAuthorContextHeading + strings.Repeat("a", rcMaxAuthorContextBytes) + "\n... (context truncated)\n\n"
	if got != want {
		t.Errorf("block is %d bytes, want %d ending in the truncation note", len(got), len(want))
	}
}

// Every stage that once read the reconstructed intent reads the author's own
// pull request description and commit messages instead, in the one block the
// main finder has always had, and no prompt carries an INTENT block.
func TestEveryStageReadsTheAuthorsOwnWords(t *testing.T) {
	const prTitle = "Pool seats into one bucket"
	const prBody = "Three seats become one shared bucket."
	set := rcTestSets[2] // standard: both sweeps, rank and humanize run
	server := newRcFakeModelServer(t, rcFakeScenario{Main: "review"})
	server.root = rcFakeRepo(t)
	rcFakeReviewEnv(t, server, set.stages[rcStageMain], set.stages)
	t.Setenv("KAI_PR_TITLE", prTitle)
	t.Setenv("KAI_PR_BODY", prBody)
	if out, err := rcFakeRunReview(t); err != nil {
		t.Fatalf("review: %v\n%s", err, out)
	}

	authorContext := rcWithPRDescription(rcAuthorContext("Simplify Add", "", false, []string{"Simplify Add"}, []string{""}))
	wantBlock := rcAuthorContextBlock(authorContext)
	for _, part := range []string{prTitle, prBody, "Simplify Add"} {
		if !strings.Contains(wantBlock, part) {
			t.Fatalf("author context block %q is missing %q", wantBlock, part)
		}
	}

	carried := map[string]bool{}
	for _, call := range server.Calls() {
		if strings.HasPrefix(call.Prompt, "INTENT:") || strings.Contains(call.Prompt, "\nINTENT:\n") {
			t.Errorf("%s prompt still carries an INTENT block", call.Step)
		}
		hasBlock := strings.Contains(call.Prompt, wantBlock)
		switch call.Step {
		case rcFakeAgent:
			// The recorded prompt is the request's last user text; on some
			// agent turns that is the runner's own note, not the finder's
			// prompt, so one finder prompt carrying the block is the check.
			carried[call.Step] = carried[call.Step] || hasBlock
		case rcFakeSweep, rcFakeRank, rcFakeHumanize:
			if _, seen := carried[call.Step]; !seen {
				carried[call.Step] = true
			}
			if !hasBlock {
				carried[call.Step] = false
				t.Errorf("%s prompt does not carry the author's words verbatim:\n%s", call.Step, call.Prompt)
			}
		}
	}
	for _, step := range []string{rcFakeAgent, rcFakeSweep, rcFakeRank, rcFakeHumanize} {
		if !carried[step] {
			t.Errorf("no %s prompt carried the author's words verbatim", step)
		}
	}
}
