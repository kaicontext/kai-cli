package main

// kai issue list: search, filters, sorting and pages, all done by the server.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

type issueSummary struct {
	issueRecord
	// CriteriaTotal counts accepted criteria; drafts are counted apart.
	CriteriaTotal int `json:"criteria_total"`
	// CriteriaVerified counts accepted criteria that are verified or waived.
	CriteriaVerified int `json:"criteria_verified"`
	CriteriaDraft    int `json:"criteria_draft"`
	Links            int `json:"links"`
	OpenLinks        int `json:"open_links"`
	OpenPR           int `json:"open_pr"`
}

// issuePage is one answer to a list request. Issues are kept as sent so that
// --json prints fields this version does not know.
type issuePage struct {
	Issues   []json.RawMessage `json:"issues"`
	CanWrite bool              `json:"can_write"`
	// Counts is how many issues match in each state. A server without search
	// and pages sends none.
	Counts     map[string]int `json:"counts"`
	NextCursor string         `json:"next_cursor"`
}

var errIssueListTooOld = errors.New("this server is too old for that: it can only list issues by --state and --limit")

// issueListPage asks for one page. needsPaging is set when the request uses
// anything but state and limit, which an older server ignores and answers
// with issues nobody asked for.
func (client *issueClient) issueListPage(query url.Values, needsPaging bool) (*issuePage, []byte, error) {
	raw, err := client.call(http.MethodGet, client.path("")+"?"+query.Encode(), "application/json", nil)
	if err != nil {
		return nil, nil, err
	}
	var page issuePage
	if err := json.Unmarshal(raw, &page); err != nil {
		return nil, nil, fmt.Errorf("decoding issues: %w", err)
	}
	if needsPaging && page.Counts == nil {
		return nil, nil, errIssueListTooOld
	}
	return &page, raw, nil
}

// issueListPasses is how many times --all reads the whole list before it
// settles for what it has.
const issueListPasses = 3

// issueListAll follows the pages to the end. An issue that changes meanwhile
// can move between pages: one read twice is kept once, and when any were
// missed the list is read again. complete is false when some still were.
func (client *issueClient) issueListAll(query url.Values, state string) (all *issuePage, complete bool, err error) {
	for pass := 0; pass < issueListPasses; pass++ {
		read, err := client.issueListOnce(query)
		if err != nil {
			return nil, false, err
		}
		if len(read.Issues) >= read.Counts[state] {
			return read, true, nil
		}
		if all == nil || len(read.Issues) > len(all.Issues) {
			all = read
		}
	}
	return all, false, nil
}

func (client *issueClient) issueListOnce(query url.Values) (*issuePage, error) {
	whole := &issuePage{Issues: []json.RawMessage{}}
	seenIssues, seenCursors := map[int]bool{}, map[string]bool{}
	cursor := ""
	for {
		pageQuery := url.Values{}
		for name, values := range query {
			pageQuery[name] = values
		}
		if cursor != "" {
			pageQuery.Set("cursor", cursor)
		}
		page, _, err := client.issueListPage(pageQuery, true)
		if err != nil {
			return nil, err
		}
		for _, raw := range page.Issues {
			var issue struct {
				Number int `json:"number"`
			}
			if err := json.Unmarshal(raw, &issue); err != nil {
				return nil, fmt.Errorf("decoding issues: %w", err)
			}
			if !seenIssues[issue.Number] {
				seenIssues[issue.Number] = true
				whole.Issues = append(whole.Issues, raw)
			}
		}
		whole.CanWrite, whole.Counts = page.CanWrite, page.Counts
		if page.NextCursor == "" {
			return whole, nil
		}
		if seenCursors[page.NextCursor] {
			return nil, errors.New("the server sent the same page of issues twice; try again without --all")
		}
		cursor = page.NextCursor
		seenCursors[cursor] = true
	}
}

// issueSummaryNotes is what a row says after the title: what an issue has of
// a priority, an assignee, labels, and why it is in progress.
func issueSummaryNotes(issue issueSummary) string {
	var notes []string
	add := func(note string) {
		if note != "" {
			notes = append(notes, note)
		}
	}
	if issue.Priority != "none" {
		add(issueLine(issue.Priority))
	}
	add(issuePersonName(issue.Assignee))
	add(issueLabelNames(issue.Labels))
	switch {
	case issue.Claim != nil:
		add("claimed by " + issueClaimLabel(issue.Claim))
	case issue.Progress == "in_progress" && issue.OpenPR > 0:
		add(fmt.Sprintf("PR #%d open", issue.OpenPR))
	case issue.Progress == "in_progress":
		add("change open")
	}
	if len(notes) == 0 {
		return ""
	}
	return "  [" + strings.Join(notes, " · ") + "]"
}

func formatIssueList(issues []issueSummary) string {
	var out strings.Builder
	numWidth, stateWidth, progressWidth := 0, 0, 0
	rows := make([][4]string, 0, len(issues))
	for _, issue := range issues {
		row := [4]string{
			fmt.Sprintf("#%d", issue.Number),
			issueStateLabel(issue.issueRecord),
			issueProgress(issue.CriteriaVerified, issue.CriteriaTotal, issue.CriteriaDraft),
			issueLine(issue.Title) + issueSummaryNotes(issue),
		}
		numWidth, stateWidth, progressWidth = max(numWidth, len(row[0])), max(stateWidth, len(row[1])), max(progressWidth, len(row[2]))
		rows = append(rows, row)
	}
	for _, row := range rows {
		fmt.Fprintf(&out, "  %-*s  %-*s  %-*s  %s\n", numWidth, row[0], stateWidth, row[1], progressWidth, row[2], row[3])
	}
	return out.String()
}

// issueListFlags are the flags of kai issue list.
type issueListFlags struct {
	state, search, sort, dir, assignee, progress string
	priorities, labels                           []string
	limit                                        int
	all                                          bool
}

// query is the request, and whether it needs a server that can do more than
// state and limit.
func (flags *issueListFlags) query() (query url.Values, needsPaging bool, err error) {
	switch flags.state {
	case "open", "reported", "closed", "all":
	default:
		return nil, false, fmt.Errorf("--state must be open, reported, closed or all, not %q", flags.state)
	}
	if flags.limit < 0 {
		return nil, false, errors.New("--limit cannot be negative")
	}
	if flags.all && flags.limit > 0 {
		return nil, false, errors.New("use --limit or --all, not both")
	}
	query = url.Values{"state": {flags.state}}
	needsPaging = flags.all
	if flags.limit > 0 {
		query.Set("limit", strconv.Itoa(flags.limit))
	}
	for name, value := range map[string]string{"q": flags.search, "sort": flags.sort, "dir": flags.dir,
		"assignee": flags.assignee, "progress": flags.progress} {
		if value = strings.TrimSpace(value); value != "" {
			query.Set(name, value)
			needsPaging = true
		}
	}
	for name, values := range map[string][]string{"priority": flags.priorities, "label": flags.labels} {
		for _, value := range values {
			if value = strings.TrimSpace(value); value == "" {
				return nil, false, fmt.Errorf("--%s cannot be empty", name)
			}
			query.Add(name, value)
			needsPaging = true
		}
	}
	return query, needsPaging, nil
}

func newIssueListCmd(shared *issueCommand) *cobra.Command {
	flags := &issueListFlags{}
	list := &cobra.Command{
		Use:   "list",
		Short: "List a repo's issues",
		Long: `List a repo's issues, the ones that changed last first.

--search looks in the number, title, intent and report. Filters narrow each
other: --priority may be repeated for any of several, --label for issues that
have every one. One page is shown (100 issues unless --limit says otherwise);
--all follows the rest.`,
		Example: `  kai issue list --search timeout --sort number
  kai issue list --assignee me --sort priority
  kai issue list --priority urgent --priority high --label bug --all`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return shared.list(cmd, flags) },
	}
	list.Flags().StringVar(&flags.state, "state", "open", "Which issues: open, reported, closed or all")
	list.Flags().IntVar(&flags.limit, "limit", 0, "Maximum issues to list, up to 500 (0 = the server's default)")
	list.Flags().BoolVar(&flags.all, "all", false, "List every matching issue, however many pages that takes")
	list.Flags().StringVar(&flags.search, "search", "", "Only issues with this in the title, intent or report, or with this number")
	list.Flags().StringVar(&flags.sort, "sort", "", "updated (default), number, title, criteria, links or priority")
	list.Flags().StringVar(&flags.dir, "dir", "", "asc or desc (default: whichever suits the sort)")
	list.Flags().StringVar(&flags.assignee, "assignee", "", "Only this person's: a GitHub login or username, me, or none")
	list.Flags().StringSliceVar(&flags.priorities, "priority", nil, "Only this priority: urgent, high, medium, low or none (repeatable, any of them)")
	list.Flags().StringArrayVar(&flags.labels, "label", nil, "Only issues with this label (repeatable, all of them)")
	list.Flags().StringVar(&flags.progress, "progress", "", "in_progress (an agent or an open change is on it) or not_started")
	return list
}

func (ic *issueCommand) list(cmd *cobra.Command, flags *issueListFlags) error {
	query, needsPaging, err := flags.query()
	if err != nil {
		return err
	}
	client, err := ic.client()
	if err != nil {
		return err
	}
	var page *issuePage
	var raw []byte
	complete := true
	if flags.all {
		if page, complete, err = client.issueListAll(query, flags.state); err != nil {
			return err
		}
		if raw, err = json.Marshal(page); err != nil {
			return err
		}
	} else if page, raw, err = client.issueListPage(query, needsPaging); err != nil {
		return err
	}

	shown := len(page.Issues)
	total, counted := page.Counts[flags.state]
	short := ""
	switch {
	case flags.all && !complete:
		short = fmt.Sprintf("Showing %d of %d: issues kept changing while they were read. Run it again for the rest.", shown, total)
	case !flags.all && counted && shown < total:
		short = fmt.Sprintf("Showing %d of %d. Use --all to list every one.", shown, total)
	}
	if ic.json {
		if short != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), short)
		}
		return ic.writeJSON(cmd, raw)
	}

	issues := make([]issueSummary, shown)
	for i := range page.Issues {
		if err := json.Unmarshal(page.Issues[i], &issues[i]); err != nil {
			return fmt.Errorf("decoding issues: %w", err)
		}
	}
	out := cmd.OutOrStdout()
	which := flags.state + " "
	if flags.state == "all" {
		which = ""
	}
	if shown == 0 {
		matching := ""
		if len(query) > 1 && needsPaging {
			matching = " match"
		}
		fmt.Fprintf(out, "No %sissues%s in %s/%s.\n", which, matching, client.org, client.repo)
		return nil
	}
	fmt.Fprintf(out, "Issues in %s/%s (%s):\n\n", client.org, client.repo, flags.state)
	fmt.Fprint(out, formatIssueList(issues))
	fmt.Fprintf(out, "\n%d issue(s). View one:  kai issue show <number>\n", shown)
	if short != "" {
		fmt.Fprintln(out, short)
	}
	return nil
}
