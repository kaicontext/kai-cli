package main

// Saving the fact-check's exact input, for measuring how stable it is.
//
// The same pull request reviewed twice publishes different findings, and part
// of that is the fact-check: a real defect kept in one run is refuted in the
// next. A second run cannot show how much of that is the check itself,
// because its finders propose different wording and read different files.
// With KAI_REVIEW_SAVE_CHECK_INPUT=1 the bundle's challenge record carries
// everything the check was given (the draft, the finders' evidence, the
// sweep's chunks, the reviewed commit), and `kai review-recheck`
// (review_recheck.go) runs the check again on exactly that input. Off by
// default: the input is large, and nothing in a normal review reads it.

import (
	"context"
	"os"
	"strings"
)

// rcCheckInput is what one fact-check call over a review was given.
type rcCheckInput struct {
	// Model and Effort are the check's model and reasoning effort ("" for
	// none), as resolved for this review.
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
	// Hash is the reviewed commit the check's kai_view and kai_grep read,
	// and Changed the new-file line ranges the change touched. Both empty
	// when the check had no repository (the fast pass).
	Hash    string              `json:"hash,omitempty"`
	Changed map[string][][2]int `json:"changed,omitempty"`
	// Sandbox is set when a shell sandbox was configured; a recheck has none,
	// so its result is not comparable.
	Sandbox bool `json:"sandbox,omitempty"`
	// Draft is the text checked: the reviewer's draft with the sweep's
	// proposals merged in and comment-only points marked as nits.
	Draft string `json:"draft"`
	// Sources are the finders' evidence, Extra the per-file sources (the
	// sweep's chunks, package types, repository rules).
	Sources []rcSource `json:"sources"`
	Extra   []rcSource `json:"extra,omitempty"`
	// SweepIssues are the sweep's proposals, without their tags: the ones
	// the check cannot settle are withheld (rcWithholdUnsettledSweep).
	SweepIssues []string `json:"sweepIssues,omitempty"`
}

// rcSaveCheckInputOn reports whether KAI_REVIEW_SAVE_CHECK_INPUT asks for the
// check's input in the bundle.
func rcSaveCheckInputOn() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KAI_REVIEW_SAVE_CHECK_INPUT"))) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

// rcNewCheckInput records the check's input under ctx (the context the check
// ran in, which carries the repository).
func rcNewCheckInput(ctx context.Context, model, draft string, sources, extra []rcSource, sandbox bool, sweep []string) *rcCheckInput {
	in := &rcCheckInput{
		Model:       model,
		Effort:      rcGateEffort(ctx),
		Sandbox:     sandbox,
		Draft:       draft,
		Sources:     append([]rcSource(nil), sources...),
		Extra:       append([]rcSource(nil), extra...),
		SweepIssues: append([]string(nil), sweep...),
	}
	if repo := rcRepoFrom(ctx); repo != nil {
		in.Hash, in.Changed = repo.hash, repo.changed
	}
	return in
}
