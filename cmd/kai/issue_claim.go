package main

// kai issue claim, heartbeat and release: how agents avoid taking the same
// issue. A claim's id is a secret the server sends once; no other command
// shows it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// issueClaimGrant is the server's answer to a claim.
type issueClaimGrant struct {
	ClaimID      string `json:"claim_id"`
	Agent        string `json:"agent"`
	ExpiresAt    int64  `json:"expires_at"`
	LeaseSeconds int    `json:"lease_seconds"`
	Brief        string `json:"brief"`
}

// claimCall sends one claim request. With --json it prints the answer and
// returns nil.
func (ic *issueCommand) claimCall(cmd *cobra.Command, number int, payload map[string]any, parts ...string) ([]byte, error) {
	client, err := ic.client()
	if err != nil {
		return nil, err
	}
	raw, err := client.call(http.MethodPost, client.path(issueSuffix(number, append([]string{"claim"}, parts...)...)), "application/json", payload)
	if err != nil {
		return nil, err
	}
	if ic.json {
		return nil, ic.writeJSON(cmd, raw)
	}
	return raw, nil
}

func issueClock(unix int64) string { return time.Unix(unix, 0).Format("15:04") }

func newIssueClaimCmd(shared *issueCommand) *cobra.Command {
	var agent string
	claim := &cobra.Command{
		Use:   "claim <number> --agent <name>",
		Short: "Claim an issue for an agent, so no other agent starts on it",
		Long: `Claim an open issue for an agent and print the issue's brief.

A claim lasts 30 minutes; kai issue heartbeat starts that again. Only one
claim holds at a time: when another agent has the issue this fails and says
who and until when. The issue needs at least one accepted criterion.

The claim id printed here is shown once and is what heartbeat and release
take. An agent that is restarted with its id carries on with a heartbeat.
One that lost it waits for the claim to run out, or someone with write
access runs kai issue release --override.

A claim is not an assignment, which names a person (kai issue edit
--assignee), and it does not start a Cloud Agent task. It stops nobody from
editing, linking or closing the issue.`,
		Example: `  kai issue claim 12 --agent codex`,
		Args:    issueArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			if agent = strings.TrimSpace(agent); agent == "" {
				return errors.New("--agent is required: the name other agents see")
			}
			raw, err := shared.claimCall(cmd, number, map[string]any{"agent": agent})
			if err != nil || raw == nil {
				return err
			}
			var grant issueClaimGrant
			if err := json.Unmarshal(raw, &grant); err != nil {
				return fmt.Errorf("decoding the claim: %w", err)
			}
			if grant.ClaimID == "" {
				return errors.New("the server's answer has no claim id")
			}
			claimID := issueLine(grant.ClaimID)
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "#%d: claimed for %s until %s\n", number, issueLine(grant.Agent), issueClock(grant.ExpiresAt))
			fmt.Fprintf(out, "  claim id:  %s\n", claimID)
			fmt.Fprintf(out, "  keep it:   kai issue heartbeat %d --claim %s\n", number, claimID)
			fmt.Fprintf(out, "  let go:    kai issue release %d --claim %s\n\n", number, claimID)
			fmt.Fprint(out, issueSafeText(grant.Brief))
			return nil
		},
	}
	claim.Flags().StringVar(&agent, "agent", "", "The agent's name, shown to everyone who reads the issue (required)")
	return claim
}

func newIssueHeartbeatCmd(shared *issueCommand) *cobra.Command {
	var claimID string
	heartbeat := &cobra.Command{
		Use:   "heartbeat <number> --claim <id>",
		Short: "Keep an agent's claim for another 30 minutes",
		Args:  issueArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			if claimID = strings.TrimSpace(claimID); claimID == "" {
				return errors.New("--claim is required: the id kai issue claim printed")
			}
			raw, err := shared.claimCall(cmd, number, map[string]any{"claim_id": claimID}, "heartbeat")
			if err != nil || raw == nil {
				return err
			}
			var renewed issueClaimGrant
			if err := json.Unmarshal(raw, &renewed); err != nil {
				return fmt.Errorf("decoding the claim: %w", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "#%d: claim kept until %s\n", number, issueClock(renewed.ExpiresAt))
			return nil
		},
	}
	heartbeat.Flags().StringVar(&claimID, "claim", "", "The claim's id (required)")
	return heartbeat
}

func newIssueReleaseCmd(shared *issueCommand) *cobra.Command {
	var claimID, note string
	var override bool
	release := &cobra.Command{
		Use:   "release <number> --claim <id>",
		Short: "Let go of an agent's claim",
		Long: `Let go of a claim so another agent can take the issue. --claim names your
own. --override releases whichever claim there is, for an agent that died
or lost its id; the issue's log records who did it.`,
		Example: `  kai issue release 12 --claim clm_… --note "Blocked on the API change"
  kai issue release 12 --override --note "The agent was killed"`,
		Args: issueArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			claimID = strings.TrimSpace(claimID)
			if (claimID == "") != override {
				return errors.New("pass --claim with your claim's id, or --override to release someone else's")
			}
			payload := map[string]any{}
			if override {
				payload["override"] = true
			} else {
				payload["claim_id"] = claimID
			}
			if note = strings.TrimSpace(note); note != "" {
				payload["note"] = note
			}
			raw, err := shared.claimCall(cmd, number, payload, "release")
			if err != nil || raw == nil {
				return err
			}
			issue, err := decodeIssueDetail(raw)
			if err != nil {
				return err
			}
			printIssueChange(cmd.OutOrStdout(), issue, "claim released", "")
			return nil
		},
	}
	release.Flags().StringVar(&claimID, "claim", "", "The claim's id")
	release.Flags().BoolVar(&override, "override", false, "Release the claim without its id; this is logged")
	release.Flags().StringVar(&note, "note", "", "Why, for the issue's log")
	return release
}
