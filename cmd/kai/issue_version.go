package main

// Acting on a criterion as it was read.
//
// The server gives each criterion an opaque version: what it asks for, whether
// it counts and its waiver. kai issue show prints it after the key, and every
// command that changes a criterion takes that c1.VERSION where it takes c1. The
// server then does it only if the criterion is still that version.
//
// The version is passed on as it was typed. It is never looked up, refreshed or
// left off to get a refused command through: that would act on something its
// author has not seen.

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

// issueCriterionRefHelp is what the help of each of those commands says.
const issueCriterionRefHelp = `<key> is c1, or c1.VERSION as kai issue show prints it after "as shown". With
the version, nothing is done if somebody has since changed its wording, whether
it counts or its waiver. Newer proof, or a new commit on a linked change, does
not stop it. With the key alone, the command is for whatever is there now.`

// issueStatusError is a refusal by the server, with its HTTP status.
type issueStatusError struct {
	status int
	err    error
}

func (refusal *issueStatusError) Error() string { return refusal.err.Error() }
func (refusal *issueStatusError) Unwrap() error { return refusal.err }

// issueCriterionRef names a criterion on the command line: c1, or c1.VERSION
// for the one its author was shown.
type issueCriterionRef struct {
	key     string
	version string
}

// parseIssueCriterionRef reads c1 or c1.VERSION. A dot with nothing on one side
// is refused, so that a version lost on the way is not taken for none.
func parseIssueCriterionRef(arg string) (issueCriterionRef, error) {
	key, version, hasVersion := strings.Cut(strings.TrimSpace(arg), ".")
	if key == "" || (hasVersion && version == "") {
		return issueCriterionRef{}, fmt.Errorf("%q is not a criterion: use its key, such as c1, or the key with its version as `kai issue show` prints it", arg)
	}
	return issueCriterionRef{key: key, version: version}, nil
}

// pathPart is the reference as the server takes it. The version is in the path
// and not in the body because a server that does not know versions then finds no
// such criterion. From the body it would drop it and do the command.
func (ref issueCriterionRef) pathPart() string {
	if ref.version == "" {
		return ref.key
	}
	return ref.key + "." + ref.version
}

// criterionChange is change for a command on one criterion. action is what
// follows the criterion in the path, or "" for the criterion itself, and done
// is what is said of it afterwards.
func (ic *issueCommand) criterionChange(cmd *cobra.Command, method string, number int, ref issueCriterionRef, action string, payload any, done string) error {
	parts := []string{"criteria", ref.pathPart()}
	if action != "" {
		parts = append(parts, action)
	}
	err := ic.change(cmd, method, issueSuffix(number, parts...), payload, "criterion "+ref.key+" "+done, ref.key)
	return explainIssueVersionRefusal(err, number, ref)
}

// explainIssueVersionRefusal says what a refusal means for a command that named
// a version: nothing was done, and the criterion has to be read again.
func explainIssueVersionRefusal(err error, number int, ref issueCriterionRef) error {
	var refusal *issueStatusError
	if ref.version == "" || !errors.As(err, &refusal) {
		return err
	}
	switch refusal.status {
	case http.StatusNotFound:
		return fmt.Errorf("nothing was changed: the server did not find %s as you were shown it (%w). It may have been removed, or this server cannot check versions yet. Read it again with `kai issue show %d`", ref.key, err, number)
	case http.StatusConflict:
		return fmt.Errorf("nothing was changed: %w (`kai issue show %d`)", err, number)
	}
	return err
}
