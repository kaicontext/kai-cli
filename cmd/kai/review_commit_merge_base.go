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
// A ref git can't read is not reported here: rcCommitMeta does that.
func rcCheckMergeBase(ref, base string) error {
	if strings.TrimSpace(base) != "" || !rcIsMergeCommit(ref) {
		return nil
	}
	short := rcShort(rcRevParse(ref + "^{commit}"))
	return fmt.Errorf("%s is a merge commit, and git shows a merge on its own with most of its files left out. "+
		"Pass --base to say what to compare it with. For everything it brought into its first parent:\n"+
		"  --base %s^1", short, short)
}
