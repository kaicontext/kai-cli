package main

import (
	"fmt"
	"strings"
)

// rcCheckMergeBase refuses a merge commit named without a base.
//
// git shows a merge on its own as a combined diff: only the files whose result
// differs from every parent, which is little more than its conflicts. A review
// of that would leave out the rest of what the merge brought in and not say so.
// Which parent to compare with is the caller's choice, and it decides how much
// is reviewed, so it is asked for rather than guessed.
//
// The error is one line, which is how an MCP caller gets it once, and the base
// in it is in double quotes: ^ is an escape in cmd and a pattern in some zsh
// setups, and both leave it alone inside them.
//
// A ref git can't read is not reported here: rcCommitMeta does that.
func rcCheckMergeBase(ref, base string) error {
	if strings.TrimSpace(base) != "" || !rcIsMergeCommit(ref) {
		return nil
	}
	short := rcShort(rcRevParse(ref + "^{commit}"))
	return fmt.Errorf("%s is a merge commit, and git shows a merge on its own with most of its files left out; "+
		"to review everything it brought into its first parent, pass --base \"%s^1\"", short, short)
}
