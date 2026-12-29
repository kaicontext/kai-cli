package main

// kai issue: Kai issues on the control plane.
//
// An issue is a contract, not a thread. It holds a trusted intent and
// acceptance criteria, each satisfied by a kind of evidence; the changes
// linked to it; the reporter's own text and the comments, which are not
// trusted; and an event log. It closes when a linked change lands with every
// criterion verified or waived. A person can close it as completed under the
// same rule, or as not planned with a reason (issue_close.go).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kaicontext/kai-engine/clientid"
	"github.com/spf13/cobra"
)

type issueRecord struct {
	ID                string `json:"id"`
	Number            int    `json:"number"`
	Title             string `json:"title"`
	Intent            string `json:"intent"`
	Report            string `json:"report"`
	Reporter          string `json:"reporter"`
	State             string `json:"state"`
	CloseReason       string `json:"close_reason"`
	GitHubIssueNumber int    `json:"github_issue_number"`
	GitHubIssueURL    string `json:"github_issue_url"`
	CreatedBy         string `json:"created_by"`
	CreatedAt         int64  `json:"created_at"`
	UpdatedAt         int64  `json:"updated_at"`
	ClosedAt          int64  `json:"closed_at"`
	// The rest is absent from a server that predates each of them. Priority
	// is always set by one that does not ("none" for no priority).
	Priority string       `json:"priority"`
	Assignee *issuePerson `json:"assignee"`
	Labels   []issueLabel `json:"labels"`
	Claim    *issueClaim  `json:"claim"`
	Progress string       `json:"progress"`
}

type issueEvidence struct {
	Result    string `json:"result"`
	Source    string `json:"source"`
	Actor     string `json:"actor"`
	Detail    string `json:"detail"`
	HeadSHA   string `json:"head_sha"`
	BaseSHA   string `json:"base_sha"`
	HeadRunID string `json:"head_run_id"`
	BaseRunID string `json:"base_run_id"`
	// Judgments is how many runs of Kai's judge agreed, for review evidence.
	Judgments int   `json:"judgments"`
	Stale     bool  `json:"stale"`
	CreatedAt int64 `json:"created_at"`
}

type issueCriterion struct {
	ID          string         `json:"id"`
	Key         string         `json:"key"`
	Version     string         `json:"version"` // absent from a server that cannot check it
	Text        string         `json:"text"`
	Kind        string         `json:"kind"`
	Target      string         `json:"target"`
	Status      string         `json:"status"`
	Waived      bool           `json:"waived"`
	WaivedBy    string         `json:"waived_by"`
	WaiveReason string         `json:"waive_reason"`
	Verdict     string         `json:"verdict"`
	Evidence    *issueEvidence `json:"evidence"`
}

type issueLink struct {
	ID             string `json:"id"`
	ChangeReviewID string `json:"change_review_id"`
	PRNumber       int    `json:"pr_number"`
	PRURL          string `json:"pr_url"`
	HeadSHA        string `json:"head_sha"`
	State          string `json:"state"`
	LandSHA        string `json:"land_sha"`
	Source         string `json:"source"`
}

type issueEvent struct {
	ID          string `json:"id"`
	Seq         int64  `json:"seq"`
	Kind        string `json:"kind"`
	Actor       string `json:"actor"`
	CriterionID string `json:"criterion_id"`
	Body        string `json:"body"`
	CreatedAt   int64  `json:"created_at"`
	// Data depends on the kind of event.
	Data json.RawMessage `json:"data"`
}

type issueDetail struct {
	issueRecord
	Criteria []issueCriterion `json:"criteria"`
	Links    []issueLink      `json:"links"`
	Events   []issueEvent     `json:"events"`
	CanWrite bool             `json:"can_write"`
	// Completion is nil when the server predates completed closes.
	Completion *issueCompletion `json:"completion"`
}

// issueCriterionInput is a criterion as the server takes it.
type issueCriterionInput struct {
	Text   string `json:"text"`
	Kind   string `json:"kind"`
	Target string `json:"target,omitempty"`
	Draft  bool   `json:"draft,omitempty"`
}

const issueCriterionFormat = "'kind[:target]=sentence', where kind is test, check, review or human"

var issueCriterionKinds = map[string]bool{"test": true, "check": true, "review": true, "human": true}

// issueKindNeedsTarget reports whether a criterion of this kind is checked by
// something that must be named: the test, or the check.
func issueKindNeedsTarget(kind string) bool { return kind == "test" || kind == "check" }

// parseIssueCriterion reads 'kind[:target]=sentence'. A sentence with no
// prefix is a review criterion. The part before the first '=' is taken as a
// prefix when it has no space in it, so a mistyped kind is refused and not
// kept as part of a sentence.
func parseIssueCriterion(spec string) (issueCriterionInput, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return issueCriterionInput{}, fmt.Errorf("a criterion cannot be empty: write it as %s", issueCriterionFormat)
	}
	head, sentence, hasPrefix := strings.Cut(spec, "=")
	head = strings.TrimSpace(head)
	if !hasPrefix || head == "" || strings.ContainsFunc(head, unicode.IsSpace) {
		kind, _, _ := strings.Cut(head, ":")
		if hasPrefix && issueCriterionKinds[strings.TrimSpace(kind)] {
			return issueCriterionInput{}, fmt.Errorf("criterion %q: the target cannot contain a space; write it as %s", spec, issueCriterionFormat)
		}
		if hasPrefix && head == "" {
			return issueCriterionInput{}, fmt.Errorf("criterion %q has no kind before '='; write it as %s", spec, issueCriterionFormat)
		}
		return issueCriterionInput{Text: spec, Kind: "review"}, nil
	}
	kind, target, _ := strings.Cut(head, ":")
	kind, target, sentence = strings.TrimSpace(kind), strings.TrimSpace(target), strings.TrimSpace(sentence)
	if !issueCriterionKinds[kind] {
		return issueCriterionInput{}, fmt.Errorf("criterion %q: unknown kind %q; write it as %s (a sentence that contains '=' needs a kind before it, for example 'review=…')", spec, kind, issueCriterionFormat)
	}
	if issueKindNeedsTarget(kind) && target == "" {
		return issueCriterionInput{}, fmt.Errorf("criterion %q: a %s criterion names what proves it, for example '%s:%s=%s'", spec, kind, kind, map[string]string{"test": "TestName", "check": "check-name"}[kind], "sentence")
	}
	if sentence == "" {
		return issueCriterionInput{}, fmt.Errorf("criterion %q has no sentence after '='; write it as %s", spec, issueCriterionFormat)
	}
	return issueCriterionInput{Text: sentence, Kind: kind, Target: target}, nil
}

// parseIssueNumber accepts 12 and #12.
func parseIssueNumber(arg string) (int, error) {
	number, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(arg), "#"))
	if err != nil || number <= 0 {
		return 0, fmt.Errorf("%q is not an issue number (use 12 or #12)", arg)
	}
	return number, nil
}

// checkIssueCommentBody refuses a comment that has no text, or that JSON
// cannot carry unchanged: encoding replaces invalid UTF-8 without an error.
// The body itself is never altered, because space at either end can be
// Markdown (an indented code block, a hard line break).
func checkIssueCommentBody(body string) error {
	if strings.TrimSpace(body) == "" {
		return errors.New("a comment needs text: kai issue comment <number> <text>")
	}
	if !utf8.ValidString(body) {
		return errors.New("the comment is not valid UTF-8 text, so it cannot be sent unchanged; nothing was sent")
	}
	return nil
}

// issueClient calls one repo's issues API on the control plane.
type issueClient struct {
	baseURL, token string
	org, repo      string
}

func (client *issueClient) path(suffix string) string {
	return fmt.Sprintf("/api/v1/orgs/%s/repos/%s/issues%s", client.org, client.repo, suffix)
}

// issueMaxResponse is the most bytes read of one answer. A page holds up to
// 500 issues with their reports.
const issueMaxResponse = 64 << 20

// issueServerError is the server's {"error", "details"} body.
func issueServerError(status int, raw []byte) error {
	var body struct {
		Error   string `json:"error"`
		Details string `json:"details"`
	}
	if json.Unmarshal(raw, &body) == nil && strings.TrimSpace(body.Error) != "" {
		if details := strings.TrimSpace(body.Details); details != "" {
			return fmt.Errorf("%s: %s", strings.TrimSpace(body.Error), details)
		}
		return errors.New(strings.TrimSpace(body.Error))
	}
	switch status {
	case http.StatusUnauthorized:
		return errors.New("unauthorized (401) — your session may have expired; run `kai login`")
	case http.StatusForbidden:
		return errors.New("forbidden (403) — you don't have access to this repo's issues")
	case http.StatusNotFound:
		return errors.New("not found (404) — no such issue, or this server does not serve issues yet")
	}
	return fmt.Errorf("server %d: %s", status, strings.TrimSpace(string(raw)))
}

// call sends one authenticated request and returns the body. A status
// outside 2xx is an error carrying the server's own message.
func (client *issueClient) call(method, path, accept string, payload any) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		enc, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(enc)
	}
	req, err := http.NewRequest(method, client.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+client.token)
	req.Header.Set("Accept", accept)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := clientid.Client(&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, issueMaxResponse+1))
	if err != nil {
		return nil, fmt.Errorf("reading the server's response (HTTP %d): %w", resp.StatusCode, err)
	}
	if len(raw) > issueMaxResponse {
		return nil, fmt.Errorf("the server's response is over %d MB, too large to read", issueMaxResponse>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &issueStatusError{status: resp.StatusCode, err: issueServerError(resp.StatusCode, raw)}
	}
	return raw, nil
}

// issueSafeText strips terminal controls without changing the brief's layout.
func issueSafeText(s string) string {
	return strings.Map(func(char rune) rune {
		if char == '\n' || char == '\t' {
			return char
		}
		if unicode.IsControl(char) {
			return -1
		}
		return char
	}, s)
}

// issueText also trims surrounding space for display in the issue view.
func issueText(s string) string {
	return issueSafeText(strings.TrimSpace(s))
}

// issueLine is issueText on one line.
func issueLine(s string) string {
	return strings.Join(strings.Fields(issueText(s)), " ")
}

func issueIndent(s, prefix string) string {
	lines := strings.Split(issueText(s), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			lines[i] = ""
			continue
		}
		lines[i] = prefix + line
	}
	return strings.Join(lines, "\n")
}

func issueShortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func issueStateLabel(issue issueRecord) string {
	if issue.State != "closed" {
		return issue.State
	}
	switch issue.CloseReason {
	case "evidence":
		return "closed (criteria met)"
	case "completed":
		return "closed (completed)"
	case "not_planned":
		return "closed (not planned)"
	case "":
		return "closed"
	}
	return fmt.Sprintf("closed (%s)", issueLine(issue.CloseReason))
}

// issueVerdictLabel is the wording for a criterion's verdict.
func issueVerdictLabel(verdict string) string {
	switch verdict {
	case "verified":
		return "Verified"
	case "clean_unconfirmed":
		return "Unconfirmed (reviewer unsure; does not count)"
	case "drifting":
		return "Needs recheck"
	case "broken":
		return "Not met"
	case "unchecked", "":
		return "Not checked yet"
	case "waived":
		return "Waived"
	}
	return verdict
}

func issueProgress(verified, total, drafts int) string {
	progress := "no criteria"
	if total > 0 {
		progress = fmt.Sprintf("%d/%d verified", verified, total)
	}
	if drafts > 0 {
		progress += fmt.Sprintf(" (+%d draft)", drafts)
	}
	return progress
}

// issueDetailProgress counts as the list does: accepted criteria, of which
// verified or waived; drafts apart.
func issueDetailProgress(issue *issueDetail) string {
	verified, total, drafts := 0, 0, 0
	for _, criterion := range issue.Criteria {
		if criterion.Status == "draft" {
			drafts++
			continue
		}
		total++
		if criterion.Verdict == "verified" || criterion.Verdict == "waived" {
			verified++
		}
	}
	return issueProgress(verified, total, drafts)
}

func formatIssueCriterion(criterion issueCriterion) string {
	var out strings.Builder
	label := criterion.Kind
	if criterion.Target != "" {
		label += ": " + issueLine(criterion.Target)
	}
	verdict := issueVerdictLabel(criterion.Verdict)
	if criterion.Status == "draft" {
		verdict = "draft, does not count"
	}
	fmt.Fprintf(&out, "  %s [%s] %s — %s\n", criterion.Key, label, issueLine(criterion.Text), verdict)
	const proof = "       "
	if criterion.Version != "" {
		fmt.Fprintf(&out, "%sas shown: %s.%s\n", proof, criterion.Key, issueLine(criterion.Version))
	}
	if criterion.Status == "draft" {
		return out.String()
	}
	if criterion.Waived || criterion.Verdict == "waived" {
		by := issueLine(criterion.WaivedBy)
		if by == "" {
			by = "someone"
		}
		fmt.Fprintf(&out, "%swaived by %s: %s\n", proof, by, issueLine(criterion.WaiveReason))
		return out.String()
	}
	if evidence := criterion.Evidence; evidence != nil {
		if detail := issueText(evidence.Detail); detail != "" {
			fmt.Fprintln(&out, issueIndent(detail, proof))
		}
		var facts []string
		if evidence.Result != "" {
			facts = append(facts, evidence.Result)
		}
		if evidence.Source != "" {
			facts = append(facts, "from "+issueLine(evidence.Source))
		}
		if evidence.Actor != "" {
			facts = append(facts, "by "+issueLine(evidence.Actor))
		}
		if evidence.HeadSHA != "" {
			facts = append(facts, "at "+issueShortSHA(evidence.HeadSHA))
		}
		if evidence.BaseSHA != "" {
			facts = append(facts, "base "+issueShortSHA(evidence.BaseSHA))
		}
		if evidence.HeadRunID != "" {
			facts = append(facts, "run "+issueLine(evidence.HeadRunID))
		}
		if evidence.BaseRunID != "" {
			facts = append(facts, "base run "+issueLine(evidence.BaseRunID))
		}
		if evidence.Judgments > 1 {
			facts = append(facts, fmt.Sprintf("%d agreeing judgments", evidence.Judgments))
		}
		if evidence.Stale {
			facts = append(facts, "stale")
		}
		if len(facts) > 0 {
			fmt.Fprintf(&out, "%s%s\n", proof, strings.Join(facts, ", "))
		}
	}
	return out.String()
}

// issueEventsShown is how many of the latest events `kai issue show` prints.
const issueEventsShown = 8

func formatIssueDetail(issue *issueDetail) string {
	var out strings.Builder
	fmt.Fprintf(&out, "#%d  %s\n", issue.Number, issueLine(issue.Title))
	fmt.Fprintf(&out, "State: %s\n", issueStateLabel(issue.issueRecord))
	out.WriteString(formatIssueSharing(issue.issueRecord))
	if issue.GitHubIssueNumber > 0 {
		fmt.Fprintf(&out, "GitHub: #%d", issue.GitHubIssueNumber)
		if issue.GitHubIssueURL != "" {
			fmt.Fprintf(&out, "  %s", issueLine(issue.GitHubIssueURL))
		}
		out.WriteString("\n")
	}

	out.WriteString("\nIntent\n")
	if strings.TrimSpace(issue.Intent) == "" {
		if issue.State == "reported" {
			out.WriteString("  (none yet: a reported issue has no intent until someone with write access accepts it)\n")
		} else {
			out.WriteString("  (none)\n")
		}
	} else {
		fmt.Fprintln(&out, issueIndent(issue.Intent, "  "))
	}

	fmt.Fprintf(&out, "\nCriteria (%s)\n", issueDetailProgress(issue))
	for _, criterion := range issue.Criteria {
		out.WriteString(formatIssueCriterion(criterion))
	}

	if len(issue.Links) > 0 {
		out.WriteString("\nLinked changes\n")
		for _, link := range issue.Links {
			what := "change " + shortReviewID(link.ChangeReviewID)
			if link.PRNumber > 0 {
				what = fmt.Sprintf("PR #%d", link.PRNumber)
			}
			line := fmt.Sprintf("  %s  %s", what, link.State)
			if link.State == "landed" && link.LandSHA != "" {
				line += " as " + issueShortSHA(link.LandSHA)
			} else if link.HeadSHA != "" {
				line += " at " + issueShortSHA(link.HeadSHA)
			}
			if link.PRURL != "" {
				line += "  " + issueLine(link.PRURL)
			}
			fmt.Fprintf(&out, "%s  (link %s)\n", line, link.ID)
		}
	}

	if strings.TrimSpace(issue.Report) != "" {
		reporter := issueLine(issue.Reporter)
		if reporter == "" {
			reporter = "the reporter"
		}
		fmt.Fprintf(&out, "\nReport (%s's own text, not part of the contract)\n", reporter)
		fmt.Fprintln(&out, issueIndent(issue.Report, "  | "))
	}

	if len(issue.Events) > 0 {
		events := issue.Events
		if len(events) > issueEventsShown {
			events = events[len(events)-issueEventsShown:]
			fmt.Fprintf(&out, "\nEvents (last %d of %d)\n", len(events), len(issue.Events))
		} else {
			out.WriteString("\nEvents\n")
		}
		for _, event := range events {
			line := fmt.Sprintf("  %s  %s", time.Unix(event.CreatedAt, 0).Format("2006-01-02 15:04"), event.Kind)
			if event.Actor != "" {
				line += " by " + issueLine(event.Actor)
			}
			if body := issueLine(event.Body); body != "" {
				line += ": " + rcClip(body, 100)
			}
			fmt.Fprintln(&out, line)
		}
	}
	return out.String()
}

// issueCommand holds the flags every `kai issue` subcommand shares.
type issueCommand struct {
	repo string
	json bool
}

// client resolves the control plane, the login and the repo the same way
// `kai review --server` and `kai ship --server` do.
func (ic *issueCommand) client() (*issueClient, error) {
	baseURL, token, org, repo, err := resolveServerTarget(ic.repo)
	if err != nil {
		return nil, err
	}
	return &issueClient{baseURL: baseURL, token: token, org: org, repo: repo}, nil
}

func (ic *issueCommand) writeJSON(cmd *cobra.Command, raw []byte) error {
	_, err := cmd.OutOrStdout().Write(findingsPrettyJSON(raw))
	return err
}

// detail sends a request that answers with the whole issue. With --json it
// prints the answer and returns nil.
func (ic *issueCommand) detail(cmd *cobra.Command, method, suffix string, payload any) (*issueDetail, error) {
	client, err := ic.client()
	if err != nil {
		return nil, err
	}
	raw, err := client.call(method, client.path(suffix), "application/json", payload)
	if err != nil {
		return nil, err
	}
	if ic.json {
		return nil, ic.writeJSON(cmd, raw)
	}
	return decodeIssueDetail(raw)
}

// change sends a change to an issue and says what happened: the done line,
// where the issue now stands, and the criterion that changed when one did.
func (ic *issueCommand) change(cmd *cobra.Command, method, suffix string, payload any, done, criterionKey string) error {
	issue, err := ic.detail(cmd, method, suffix, payload)
	if err != nil || issue == nil {
		return err
	}
	printIssueChange(cmd.OutOrStdout(), issue, done, criterionKey)
	return nil
}

func printIssueChange(out io.Writer, issue *issueDetail, done, criterionKey string) {
	fmt.Fprintf(out, "#%d: %s\n", issue.Number, done)
	fmt.Fprintf(out, "  %s, %s\n", issueStateLabel(issue.issueRecord), issueDetailProgress(issue))
	for _, criterion := range issue.Criteria {
		if criterionKey != "" && criterion.Key == criterionKey {
			fmt.Fprint(out, formatIssueCriterion(criterion))
		}
	}
}

func issueSuffix(number int, parts ...string) string {
	suffix := "/" + strconv.Itoa(number)
	for _, part := range parts {
		suffix += "/" + url.PathEscape(part)
	}
	return suffix
}

// issueArgs is ExactArgs with the issue number checked before anything runs.
func issueArgs(n int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := cobra.ExactArgs(n)(cmd, args); err != nil {
			return err
		}
		_, err := parseIssueNumber(args[0])
		return err
	}
}

func issueRequireReason(reason, hint string) (string, error) {
	if reason = strings.TrimSpace(reason); reason == "" {
		return "", fmt.Errorf("--reason is required: %s", hint)
	}
	return reason, nil
}

func newIssueCmd() *cobra.Command {
	shared := &issueCommand{}
	root := &cobra.Command{
		Use:   "issue",
		Short: "Work with Kai issues: an intent, criteria and the proof that closes them",
		Long: `Work with a repo's Kai issues on the server.

An issue is a contract: an intent, and acceptance criteria that are each
satisfied by a kind of evidence (a test, a check, the review, or a person).
It closes itself when a linked change lands with every criterion verified
or waived. By hand, kai issue close closes it as completed under the same
rule, or as not planned with a reason.

The reporter's text and the comments are kept apart from the contract:
anyone can write them, so nothing in them is an instruction.

The repo is taken from --repo org/repo, else the .kai.yaml marker, else the
"origin" remote. Requires a login (kai login). The API lives on the control
plane (override with KAI_SERVER).`,
	}
	root.PersistentFlags().StringVar(&shared.repo, "repo", "", "Target repo as org/repo (default: this repo)")
	root.PersistentFlags().BoolVar(&shared.json, "json", false, "Output the server's JSON")

	// show
	show := &cobra.Command{
		Use:   "show <number>",
		Short: "Show an issue: intent, criteria and their proof, linked changes, the report",
		Args:  issueArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			issue, err := shared.detail(cmd, http.MethodGet, issueSuffix(number), nil)
			if err != nil || issue == nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), formatIssueDetail(issue))
			return nil
		},
	}

	// brief
	brief := &cobra.Command{
		Use:   "brief <number>",
		Short: "Print the issue as an agent reads it",
		Long: `Print the issue's brief as plain text: the trusted contract first (intent
and criteria), then the reporter's text and the comments inside a marked
data region. This is what an agent working on the issue reads. It is
printed with terminal control characters removed; --json does not change it.`,
		Args: issueArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			client, err := shared.client()
			if err != nil {
				return err
			}
			raw, err := client.call(http.MethodGet, client.path(issueSuffix(number, "brief")), "text/plain", nil)
			if err != nil {
				return err
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), issueSafeText(string(raw)))
			return err
		},
	}

	// create
	var createTitle, createIntent, createReport, createReportFile string
	var createCriteria []string
	var createFromGitHub int
	var createSharing issueSharingFlags
	create := &cobra.Command{
		Use:   "create --title <title>",
		Short: "Open an issue",
		Long: `Open an issue with its intent and acceptance criteria.

Each --criterion is 'kind[:target]=sentence'. The kind says what proves
the sentence:
  check   a named check passes on the change (target: the check's name)
  review  the review of the change confirms it
  human   a person says so (kai issue met / unmet)
  test    a named test fails without the change and passes with it (target:
          the test's name); nothing produces this evidence yet, so for now
          use check
A sentence with no kind is a review criterion.

--report (or --report-file, - for standard input) carries the reporter's
own account. It is kept apart from the intent and is never treated as
instructions. --from-github mirrors a GitHub issue of this repo: its text
becomes the report, and its title is used when --title is not given.`,
		Example: `  kai issue create --title "Upstream timeouts hang the request" \
    --intent "A slow upstream must fail the request, not hold it open." \
    --criterion 'check:integration=A 504 is returned after 30s' \
    --criterion 'review=The timeout is configurable'`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			title := strings.TrimSpace(createTitle)
			if title == "" && createFromGitHub <= 0 {
				return errors.New("--title is required (or --from-github <number> to take it from a GitHub issue)")
			}
			if cmd.Flags().Changed("from-github") && createFromGitHub <= 0 {
				return errors.New("--from-github takes a GitHub issue number")
			}
			if createReport != "" && createReportFile != "" {
				return errors.New("use --report or --report-file, not both")
			}
			criteria := make([]issueCriterionInput, 0, len(createCriteria))
			for _, spec := range createCriteria {
				criterion, err := parseIssueCriterion(spec)
				if err != nil {
					return err
				}
				criteria = append(criteria, criterion)
			}
			for _, criterion := range criteria {
				warnIssueTestCriterion(cmd.ErrOrStderr(), criterion.Kind)
			}
			report := createReport
			if createReportFile != "" {
				var raw []byte
				var err error
				if createReportFile == "-" {
					raw, err = io.ReadAll(cmd.InOrStdin())
				} else {
					raw, err = os.ReadFile(createReportFile)
				}
				if err != nil {
					return fmt.Errorf("reading the report: %w", err)
				}
				report = string(raw)
			}
			payload := map[string]any{"title": title}
			if intent := strings.TrimSpace(createIntent); intent != "" {
				payload["intent"] = intent
			}
			if report = strings.TrimSpace(report); report != "" {
				payload["report"] = report
			}
			if len(criteria) > 0 {
				payload["criteria"] = criteria
			}
			if createFromGitHub > 0 {
				payload["github_issue_number"] = createFromGitHub
			}
			createSharing.addTo(cmd, payload)
			issue, err := shared.sharingDetail(cmd, http.MethodPost, "", payload)
			if issue != nil {
				out := cmd.OutOrStdout()
				fmt.Fprintf(out, "#%d\n\n", issue.Number)
				fmt.Fprint(out, formatIssueDetail(issue))
			}
			return err
		},
	}
	create.Flags().StringVar(&createTitle, "title", "", "The issue's title")
	create.Flags().StringVar(&createIntent, "intent", "", "What must become true, in two or three sentences")
	create.Flags().StringArrayVar(&createCriteria, "criterion", nil, "An acceptance criterion as 'kind[:target]=sentence' (repeatable)")
	create.Flags().StringVar(&createReport, "report", "", "The reporter's own account of the problem")
	create.Flags().StringVar(&createReportFile, "report-file", "", "Read the report from a file (- for standard input)")
	createSharing.register(create)
	create.Flags().IntVar(&createFromGitHub, "from-github", 0, "Mirror this GitHub issue number")

	// edit
	var editTitle, editIntent string
	var editSharing issueSharingFlags
	var editAddLabels, editRemoveLabels []string
	edit := &cobra.Command{
		Use:   "edit <number>",
		Short: "Change an issue's title, intent, assignee, priority or labels",
		Long: `Change an issue's title, intent, assignee, priority or labels.

--assignee takes a member's GitHub login or username, me, or none. It names
a person; an agent takes an issue with kai issue claim. Labels are added and
removed one by one, so nobody's other labels are lost. A label has to exist
in the repo already.`,
		Example: `  kai issue edit 12 --assignee me --priority high
  kai issue edit 12 --add-label bug --remove-label "needs design"`,
		Args: issueArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			payload := map[string]any{}
			if cmd.Flags().Changed("title") {
				if strings.TrimSpace(editTitle) == "" {
					return errors.New("--title cannot be empty")
				}
				payload["title"] = strings.TrimSpace(editTitle)
			}
			if cmd.Flags().Changed("intent") {
				payload["intent"] = strings.TrimSpace(editIntent)
			}
			editSharing.addTo(cmd, payload)
			if len(editAddLabels) > 0 {
				payload["add_labels"] = editAddLabels
			}
			if len(editRemoveLabels) > 0 {
				payload["remove_labels"] = editRemoveLabels
			}
			if len(payload) == 0 {
				return errors.New("nothing to change: pass --title, --intent, --assignee, --priority, --add-label or --remove-label")
			}
			issue, err := shared.sharingDetail(cmd, http.MethodPatch, issueSuffix(number), payload)
			// An older server saves a title or intent and ignores the rest.
			_, titleSent := payload["title"]
			_, intentSent := payload["intent"]
			if issue != nil && (err == nil || titleSent || intentSent) {
				out := cmd.OutOrStdout()
				printIssueChange(out, issue, "edited", "")
				fmt.Fprint(out, issueIndentLines(formatIssueSharing(issue.issueRecord), "  "))
			}
			return err
		},
	}
	edit.Flags().StringVar(&editTitle, "title", "", "New title")
	edit.Flags().StringVar(&editIntent, "intent", "", "New intent")
	editSharing.register(edit)
	edit.Flags().StringArrayVar(&editAddLabels, "add-label", nil, "Put a label on the issue (repeatable)")
	edit.Flags().StringArrayVar(&editRemoveLabels, "remove-label", nil, "Take a label off the issue (repeatable)")

	// accept, reopen (close is in issue_close.go)
	accept := &cobra.Command{
		Use:   "accept <number>",
		Short: "Accept a reported issue as work to do",
		Long: `Accept a reported issue: it becomes open. Its draft criteria still have
to be accepted one by one (kai issue criteria accept) before they count.`,
		Args: issueArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			return shared.change(cmd, http.MethodPost, issueSuffix(number, "accept"), map[string]any{}, "accepted", "")
		},
	}

	var reopenReason string
	reopen := &cobra.Command{
		Use:   "reopen <number>",
		Short: "Reopen a closed issue",
		Args:  issueArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			payload := map[string]any{}
			if reason := strings.TrimSpace(reopenReason); reason != "" {
				payload["reason"] = reason
			}
			return shared.change(cmd, http.MethodPost, issueSuffix(number, "reopen"), payload, "reopened", "")
		},
	}
	reopen.Flags().StringVar(&reopenReason, "reason", "", "Why the issue is reopened")

	// comment
	var commentBody string
	comment := &cobra.Command{
		Use:   "comment <number> [text]",
		Short: "Comment on an issue",
		Long: `Add a comment to an issue. A comment is discussion: it is not part of
the contract and changes no criterion.

The text is Markdown and is sent exactly as given, with its leading and
trailing spaces and newlines. Give text that starts with a dash, such as a
list, with -m.`,
		Example: `  kai issue comment 12 "Reproduced on v2.3"
  kai issue comment 12 -m "Reproduced on v2.3"
  kai issue comment 12 -m "- Reproduced on v2.3"`,
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.RangeArgs(1, 2)(cmd, args); err != nil {
				return err
			}
			_, err := parseIssueNumber(args[0])
			return err
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			body := commentBody
			if len(args) == 2 {
				if strings.TrimSpace(body) != "" {
					return errors.New("give the comment as an argument or with -m, not both")
				}
				body = args[1]
			}
			if err := checkIssueCommentBody(body); err != nil {
				return err
			}
			return shared.change(cmd, http.MethodPost, issueSuffix(number, "comments"), map[string]any{"body": body}, "comment recorded", "")
		},
	}
	comment.Flags().StringVarP(&commentBody, "message", "m", "", "Comment body")

	// criteria
	criteria := &cobra.Command{
		Use:   "criteria",
		Short: "Add, edit, remove and accept an issue's acceptance criteria",
		Long: `Add, edit, remove and accept an issue's acceptance criteria.

` + issueCriterionRefHelp,
	}
	var criteriaDraft bool
	criteriaAdd := &cobra.Command{
		Use:   "add <number> 'kind[:target]=sentence'",
		Short: "Add an acceptance criterion",
		Long: `Add an acceptance criterion, written as 'kind[:target]=sentence'. The kind
is test, check, review or human; test and check name what proves them.
A sentence with no kind is a review criterion. With --draft the criterion
is recorded but does not count until it is accepted.`,
		Example: `  kai issue criteria add 12 'check:integration=A 504 is returned after 30s'
  kai issue criteria add 12 'human=Support confirms the customer is unblocked' --draft`,
		Args: issueArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			criterion, err := parseIssueCriterion(args[1])
			if err != nil {
				return err
			}
			criterion.Draft = criteriaDraft
			warnIssueTestCriterion(cmd.ErrOrStderr(), criterion.Kind)
			issue, err := shared.detail(cmd, http.MethodPost, issueSuffix(number, "criteria"), criterion)
			if err != nil || issue == nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "#%d: criterion added\n", issue.Number)
			fmt.Fprintf(out, "  %s, %s\n", issueStateLabel(issue.issueRecord), issueDetailProgress(issue))
			if count := len(issue.Criteria); count > 0 {
				fmt.Fprint(out, formatIssueCriterion(issue.Criteria[count-1]))
			}
			return nil
		},
	}
	criteriaAdd.Flags().BoolVar(&criteriaDraft, "draft", false, "Record the criterion as a draft: it does not count until accepted")

	var criteriaText, criteriaKind, criteriaTarget string
	criteriaEdit := &cobra.Command{
		Use:   "edit <number> <key>",
		Short: "Change a criterion's sentence, kind or target",
		Long: `Change a criterion's sentence, kind or target. When setting the kind to
test or check, supply its --target. To clear a target, set --kind review or
--kind human and pass an empty --target.

` + issueCriterionRefHelp,
		Args: issueArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			ref, err := parseIssueCriterionRef(args[1])
			if err != nil {
				return err
			}
			payload := map[string]any{}
			if cmd.Flags().Changed("text") {
				if strings.TrimSpace(criteriaText) == "" {
					return errors.New("--text cannot be empty")
				}
				payload["text"] = strings.TrimSpace(criteriaText)
			}
			kind := ""
			if cmd.Flags().Changed("kind") {
				kind = strings.TrimSpace(criteriaKind)
				if !issueCriterionKinds[kind] {
					return fmt.Errorf("--kind must be test, check, review or human, not %q", criteriaKind)
				}
				payload["kind"] = kind
			}
			targetChanged := cmd.Flags().Changed("target")
			target := strings.TrimSpace(criteriaTarget)
			if issueKindNeedsTarget(kind) && (!targetChanged || target == "") {
				return fmt.Errorf("--kind %s requires a non-empty --target", kind)
			}
			if targetChanged {
				if strings.ContainsFunc(target, unicode.IsSpace) {
					return errors.New("--target cannot contain a space")
				}
				// A target-only edit doesn't say what the current kind is.
				// Require a known target-optional kind before clearing it.
				if target == "" && kind == "" {
					return errors.New("clearing --target requires --kind review or --kind human")
				}
				payload["target"] = target
			}
			if len(payload) == 0 {
				return errors.New("nothing to change: pass --text, --kind or --target")
			}
			warnIssueTestCriterion(cmd.ErrOrStderr(), kind)
			return shared.criterionChange(cmd, http.MethodPatch, number, ref, "", payload, "edited")
		},
	}
	criteriaEdit.Flags().StringVar(&criteriaText, "text", "", "New sentence")
	criteriaEdit.Flags().StringVar(&criteriaKind, "kind", "", "New kind: test, check, review or human")
	criteriaEdit.Flags().StringVar(&criteriaTarget, "target", "", "New target: the test or check that proves it")

	criteriaRm := &cobra.Command{
		Use:     "rm <number> <key>",
		Aliases: []string{"remove"},
		Short:   "Remove a criterion",
		Long:    "Remove a criterion.\n\n" + issueCriterionRefHelp,
		Args:    issueArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			ref, err := parseIssueCriterionRef(args[1])
			if err != nil {
				return err
			}
			return shared.criterionChange(cmd, http.MethodDelete, number, ref, "", nil, "removed")
		},
	}
	criteriaAccept := &cobra.Command{
		Use:   "accept <number> <key>",
		Short: "Accept a draft criterion so that it counts",
		Long:  "Accept a draft criterion so that it counts.\n\n" + issueCriterionRefHelp,
		Args:  issueArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			ref, err := parseIssueCriterionRef(args[1])
			if err != nil {
				return err
			}
			return shared.criterionChange(cmd, http.MethodPost, number, ref, "accept", map[string]any{}, "accepted")
		},
	}
	criteriaDraftFromReport := &cobra.Command{
		Use:   "draft <number>",
		Short: "Have Kai draft criteria from the issue's report",
		Long: `Ask Kai to draft acceptance criteria from the issue's report. The drafts are
added as drafts: they are shown, and count for nothing until someone with
write access accepts each one with 'kai issue criteria accept'.`,
		Args: issueArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			return shared.change(cmd, http.MethodPost, issueSuffix(number, "criteria", "draft"), map[string]any{}, "drafts added; accept the ones that are right", "")
		},
	}
	criteria.AddCommand(criteriaAdd, criteriaEdit, criteriaRm, criteriaAccept, criteriaDraftFromReport)

	// waive, unwaive, met, unmet
	var waiveReason string
	waive := &cobra.Command{
		Use:   "waive <number> <key> --reason <why>",
		Short: "Waive a criterion: the issue may close without it",
		Long: `Waive a criterion, with the reason. A waived criterion no longer holds
the issue open; who waived it and why stay on the record.

` + issueCriterionRefHelp,
		Args: issueArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			ref, err := parseIssueCriterionRef(args[1])
			if err != nil {
				return err
			}
			reason, err := issueRequireReason(waiveReason, "say why this criterion does not have to be met")
			if err != nil {
				return err
			}
			return shared.criterionChange(cmd, http.MethodPost, number, ref, "waive", map[string]any{"reason": reason}, "waived")
		},
	}
	waive.Flags().StringVar(&waiveReason, "reason", "", "Why the criterion is waived (required)")

	unwaive := &cobra.Command{
		Use:   "unwaive <number> <key>",
		Short: "Take back a waiver: the criterion has to be met again",
		Long:  "Take back a waiver: the criterion has to be met again.\n\n" + issueCriterionRefHelp,
		Args:  issueArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			ref, err := parseIssueCriterionRef(args[1])
			if err != nil {
				return err
			}
			return shared.criterionChange(cmd, http.MethodPost, number, ref, "unwaive", map[string]any{}, "no longer waived")
		},
	}

	evidence := func(use, result, short string) *cobra.Command {
		var note string
		command := &cobra.Command{
			Use:   use + " <number> <key>",
			Short: short,
			Long:  short + ".\n\nOnly a criterion of kind human takes a person's word; the others are\nproved by the change that lands.\n\n" + issueCriterionRefHelp,
			Args:  issueArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
				ref, err := parseIssueCriterionRef(args[1])
				if err != nil {
					return err
				}
				payload := map[string]any{"result": result}
				if trimmed := strings.TrimSpace(note); trimmed != "" {
					payload["note"] = trimmed
				}
				return shared.criterionChange(cmd, http.MethodPost, number, ref, "evidence", payload, "recorded as "+result)
			},
		}
		command.Flags().StringVar(&note, "note", "", "What you saw")
		return command
	}

	// link, unlink
	var linkPR int
	var linkChange string
	link := &cobra.Command{
		Use:   "link <number> --pr <pr>",
		Short: "Link a change to an issue: the issue closes when it lands with the criteria met",
		Args:  issueArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			change := strings.TrimSpace(linkChange)
			payload := map[string]any{}
			switch {
			case linkPR > 0 && change != "":
				return errors.New("use --pr or --change, not both")
			case linkPR > 0:
				payload["pr_number"] = linkPR
			case change != "":
				payload["change_review_id"] = change
			default:
				return errors.New("name the change: --pr <number> or --change <change review id>")
			}
			return shared.change(cmd, http.MethodPost, issueSuffix(number, "links"), payload, "change linked", "")
		},
	}
	link.Flags().IntVar(&linkPR, "pr", 0, "Pull request number")
	link.Flags().StringVar(&linkChange, "change", "", "Change review id (kai review list --server)")

	unlink := &cobra.Command{
		Use:   "unlink <number> <link-id>",
		Short: "Remove a linked change (link ids are shown by kai issue show)",
		Args:  issueArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, _ := parseIssueNumber(args[0]) // the command's Args check already parsed it
			return shared.change(cmd, http.MethodDelete, issueSuffix(number, "links", args[1]), nil, "change unlinked", "")
		},
	}

	root.AddCommand(newIssueListCmd(shared), show, create, edit, accept, newIssueCloseCmd(shared), reopen, comment, criteria,
		waive, unwaive,
		evidence("met", "met", "Record that a human criterion is met"),
		evidence("unmet", "unmet", "Record that a human criterion is not met"),
		link, unlink, brief,
		newIssueClaimCmd(shared), newIssueHeartbeatCmd(shared), newIssueReleaseCmd(shared))
	return root
}

func init() {
	rootCmd.AddCommand(newIssueCmd())
}
