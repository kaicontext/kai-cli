package main

// kai issue close: closing an issue by hand, as completed or as not planned.
//
// Completed is the server's decision, not this command's: it allows it only
// when every accepted criterion is verified or waived and nothing is pending.
// The command records no evidence and waives nothing to get there.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

// issueCompletion is where the server says an issue stands against closing as
// completed by hand.
type issueCompletion struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"` // why not, when not allowed
	// AcceptsNote is whether the close takes a "note". A server without it
	// closes the issue and drops the note.
	AcceptsNote bool `json:"accepts_note"`
}

// issueCloseCompletedInput is the body of a completed close. It must never
// carry a "reason": a server from before completed closes ignores the outcome
// and closes any issue it is given a reason for as not planned. Without one it
// refuses, whatever the read before it said.
type issueCloseCompletedInput struct {
	Outcome string `json:"outcome"`
	Note    string `json:"note,omitempty"`
}

// issueLegacyCloseRefusal is how a server from before completed closes refuses
// a close that has no reason.
const issueLegacyCloseRefusal = "closing an issue as not planned needs a reason"

var errIssueCompletedUnsupported = errors.New("this server cannot close an issue as completed yet; nothing was changed")

// checkIssueCompletion returns nil only when the server said, in so many
// words, that the issue may be closed as completed. A server from before
// completed closes sends no completion at all.
func checkIssueCompletion(issue *issueDetail, note string) error {
	if issue.Completion == nil {
		return errIssueCompletedUnsupported
	}
	if issue.Completion.Allowed {
		if note != "" && !issue.Completion.AcceptsNote {
			return errors.New("this server cannot record a note with a completed close yet; nothing was changed (close without --note, and add the note with `kai issue comment`)")
		}
		return nil
	}
	reason := issueLine(issue.Completion.Reason)
	if reason == "" {
		reason = "the server does not allow it and gave no reason"
	}
	return fmt.Errorf("#%d cannot be closed as completed: %s", issue.Number, reason)
}

// checkIssueClosedCompleted confirms what the server recorded. While a server
// is being rolled out the close can reach an older instance than the read did,
// so a 2xx alone does not prove the outcome or that the note was kept.
func checkIssueClosedCompleted(issue *issueDetail, note string) error {
	if issue.State == "closed" && issue.CloseReason == "completed" {
		if note != "" && !issueCloseRecordedNote(issue, note) {
			return fmt.Errorf("#%d is closed as completed, but the server did not record the note; add it with `kai issue comment %d <text>`", issue.Number, issue.Number)
		}
		return nil
	}
	label := issueLine(issueStateLabel(issue.issueRecord))
	if issue.State == "closed" && issue.CloseReason == "not_planned" {
		return fmt.Errorf("the server recorded #%d as %s, not completed; undo it with `kai issue reopen %d`", issue.Number, label, issue.Number)
	}
	if issue.State == "closed" {
		return fmt.Errorf("the server recorded #%d as %s, not completed", issue.Number, label)
	}
	return fmt.Errorf("the server answered, but #%d is %q, not closed as completed", issue.Number, label)
}

// issueCloseRecordedNote reports whether the issue's last close carries note.
func issueCloseRecordedNote(issue *issueDetail, note string) bool {
	for index := len(issue.Events) - 1; index >= 0; index-- {
		if issue.Events[index].Kind == "closed" {
			var data struct {
				Note string `json:"note"`
			}
			decodeErr := json.Unmarshal(issue.Events[index].Data, &data)
			return decodeErr == nil && data.Note == note
		}
	}
	return false
}

func decodeIssueDetail(raw []byte) (*issueDetail, error) {
	var issue issueDetail
	if err := json.Unmarshal(raw, &issue); err != nil {
		return nil, fmt.Errorf("decoding the issue: %w", err)
	}
	return &issue, nil
}

// closeCompleted closes an issue as completed: it reads the issue, stops
// unless the server says completion is allowed, and then asks for it.
func (ic *issueCommand) closeCompleted(cmd *cobra.Command, number int, note string) error {
	client, err := ic.client()
	if err != nil {
		return err
	}
	raw, err := client.call(http.MethodGet, client.path(issueSuffix(number)), "application/json", nil)
	if err != nil {
		return err
	}
	current, err := decodeIssueDetail(raw)
	if err != nil {
		return err
	}
	if err := checkIssueCompletion(current, note); err != nil {
		return err
	}

	payload := issueCloseCompletedInput{Outcome: "completed", Note: note}
	raw, err = client.call(http.MethodPost, client.path(issueSuffix(number, "close")), "application/json", payload)
	if err != nil && err.Error() == issueLegacyCloseRefusal {
		return errIssueCompletedUnsupported // the read reached a newer instance
	}
	if err != nil {
		return err
	}
	closed, err := decodeIssueDetail(raw)
	if err != nil {
		return err
	}
	if err := checkIssueClosedCompleted(closed, note); err != nil {
		return err
	}
	if ic.json {
		return ic.writeJSON(cmd, raw)
	}
	printIssueChange(cmd.OutOrStdout(), closed, "closed as completed", "")
	return nil
}

func newIssueCloseCmd(shared *issueCommand) *cobra.Command {
	var completed bool
	var note, reason string
	closeCmd := &cobra.Command{
		Use:   "close <number> (--completed [--note <text>] | --reason <why>)",
		Short: "Close an issue as completed, or as not planned",
		Long: `Close an issue by hand, as completed or as not planned.

An issue closes itself when a linked change lands with every criterion
verified or waived. Close it with --completed when the work is done and no
change here will land for it. The server allows that only when the issue has
at least one accepted criterion, every accepted criterion is verified or
waived, no draft criterion is pending and no linked change is still open. It
records no evidence and waives nothing. --note says where the work landed.

--reason closes the issue as not planned, and says why.`,
		Example: `  kai issue close 12 --completed --note "Published on the marketing site"
  kai issue close 12 --reason "superseded by #14"`,
		Args: issueArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			if completed {
				if cmd.Flags().Changed("reason") {
					return errors.New("use --completed or --reason, not both: --reason closes the issue as not planned (to say where completed work landed, use --note)")
				}
				return shared.closeCompleted(cmd, number, strings.TrimSpace(note))
			}
			if cmd.Flags().Changed("note") {
				return errors.New("--note goes with --completed; to close as not planned, say why with --reason")
			}
			notPlannedReason, err := issueRequireReason(reason, "say why this is not planned (if the work is done, use --completed)")
			if err != nil {
				return err
			}
			return shared.change(cmd, http.MethodPost, issueSuffix(number, "close"), map[string]any{"reason": notPlannedReason}, "closed as not planned", "")
		},
	}
	closeCmd.Flags().BoolVar(&completed, "completed", false, "Close as completed: every accepted criterion is verified or waived")
	closeCmd.Flags().StringVar(&note, "note", "", "With --completed: where the work landed (optional)")
	closeCmd.Flags().StringVar(&reason, "reason", "", "Close as not planned, and why")
	return closeCmd
}
