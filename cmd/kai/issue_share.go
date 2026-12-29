package main

// Who holds an issue, how much it matters and its labels: the fields that
// share out work and have no say in when an issue closes.

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type issuePerson struct {
	Name string `json:"name"`
}

type issueLabel struct {
	Name string `json:"name"`
}

// issueClaim is an agent's live claim as every reader sees it. It has no id.
type issueClaim struct {
	Agent     string       `json:"agent"`
	Person    *issuePerson `json:"person"`
	ExpiresAt int64        `json:"expires_at"`
}

// issueSharingFlags are --assignee and --priority, on create and edit.
type issueSharingFlags struct{ assignee, priority string }

func (flags *issueSharingFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&flags.assignee, "assignee", "", "Who holds it: a member's GitHub login or username, me, or none")
	cmd.Flags().StringVar(&flags.priority, "priority", "", "urgent, high, medium, low or none")
}

// addTo puts the flags that were given into a request. The server checks them.
func (flags *issueSharingFlags) addTo(cmd *cobra.Command, payload map[string]any) {
	if cmd.Flags().Changed("assignee") {
		payload["assignee"] = strings.TrimSpace(flags.assignee)
	}
	if cmd.Flags().Changed("priority") {
		payload["priority"] = strings.ToLower(strings.TrimSpace(flags.priority))
	}
}

var errIssueSharingIgnored = errors.New("this server is too old for --assignee, --priority and labels: it ignored them, and saved anything else you sent")

// sharingDetail is detail for a request that may set an assignee, a priority
// or labels. A server that predates them ignores fields it does not know, so
// its answer is checked and never taken as done. The issue comes back with
// that error: the rest of the request was carried out.
func (ic *issueCommand) sharingDetail(cmd *cobra.Command, method, suffix string, payload map[string]any) (*issueDetail, error) {
	client, err := ic.client()
	if err != nil {
		return nil, err
	}
	raw, err := client.call(method, client.path(suffix), "application/json", payload)
	if err != nil {
		return nil, err
	}
	issue, err := decodeIssueDetail(raw)
	if err != nil {
		return nil, err
	}
	var ignored error
	for _, field := range []string{"assignee", "priority", "add_labels", "remove_labels"} {
		if _, sent := payload[field]; sent && issue.Priority == "" {
			ignored = errIssueSharingIgnored
		}
	}
	if ic.json {
		if err := ic.writeJSON(cmd, raw); err != nil {
			return nil, err
		}
		return nil, ignored
	}
	return issue, ignored
}

func issuePersonName(person *issuePerson) string {
	if person == nil {
		return ""
	}
	return issueLine(person.Name)
}

func issueLabelNames(labels []issueLabel) string {
	names := make([]string, 0, len(labels))
	for _, label := range labels {
		names = append(names, issueLine(label.Name))
	}
	return strings.Join(names, ", ")
}

// issueTimeLeft is how long until a time, in whole minutes, at least one.
func issueTimeLeft(unix int64) string {
	minutes := int64(time.Until(time.Unix(unix, 0))/time.Minute) + 1
	return fmt.Sprintf("%dm left", max(1, minutes))
}

func issueClaimLabel(claim *issueClaim) string {
	label := issueLine(claim.Agent)
	if person := issuePersonName(claim.Person); person != "" {
		label += " (" + person + ")"
	}
	return label + ", " + issueTimeLeft(claim.ExpiresAt)
}

// formatIssueSharing is one line for each of these an issue has, "" when the
// server sent none.
func formatIssueSharing(issue issueRecord) string {
	var out strings.Builder
	line := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&out, "%s: %s\n", name, value)
		}
	}
	if issue.State == "open" {
		line("Progress", strings.ReplaceAll(issueLine(issue.Progress), "_", " "))
	}
	if issue.Claim != nil {
		line("Claimed by", issueClaimLabel(issue.Claim))
	}
	line("Assignee", issuePersonName(issue.Assignee))
	if issue.Priority != "none" {
		line("Priority", issueLine(issue.Priority))
	}
	line("Labels", issueLabelNames(issue.Labels))
	return out.String()
}

func issueIndentLines(text, prefix string) string {
	if text == "" {
		return ""
	}
	return issueIndent(text, prefix) + "\n"
}

// warnIssueTestCriterion says that a test criterion cannot be proved yet. The
// server takes one, so it is a warning and the command goes on.
func warnIssueTestCriterion(errOut io.Writer, kind string) {
	if kind != "test" {
		return
	}
	fmt.Fprintln(errOut, "Warning: a test criterion is met only by proof that the test fails on the base and passes on the head.")
	fmt.Fprintln(errOut, "Nothing produces that proof yet, so this criterion can only be waived. Use check:<name>, review or human instead.")
}
