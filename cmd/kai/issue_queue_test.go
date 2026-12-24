package main

// kai issue list with search and pages, assignee, priority, labels and
// claims, against servers that have them and servers that do not.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kaicontext/kai-engine/remote"
)

// serveIssues signs the test in to a control plane that answers with handler.
func serveIssues(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KAI_SERVER", server.URL)
	credentials := &remote.Credentials{AccessToken: "tok", ServerURL: server.URL, ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := remote.SaveCredentials(credentials); err != nil {
		t.Fatal(err)
	}
}

// runIssueBoth is runIssue with what went to standard error.
func runIssueBoth(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	issueCmd := newIssueCmd()
	issueCmd.SilenceUsage, issueCmd.SilenceErrors = true, true
	var outBuffer, errBuffer bytes.Buffer
	issueCmd.SetOut(&outBuffer)
	issueCmd.SetErr(&errBuffer)
	issueCmd.SetArgs(append([]string{"--repo", "acme/api"}, args...))
	err = issueCmd.Execute()
	return outBuffer.String(), errBuffer.String(), err
}

// answerIssuePage writes issues numbered from down to to (both included).
func answerIssuePage(w http.ResponseWriter, from, to, total int, next string) {
	issues := []map[string]any{}
	for number := from; number >= to; number-- {
		issues = append(issues, map[string]any{"number": number, "title": fmt.Sprintf("Synthetic %d", number), "state": "open", "priority": "none", "future_field": number})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"issues": issues, "can_write": true, "next_cursor": next,
		"counts": map[string]int{"open": total, "reported": 0, "closed": 7, "all": total + 7}}) // a failed write fails the test's own checks
}

func TestIssueListSaysWhenThereIsMore(t *testing.T) {
	serveIssues(t, func(w http.ResponseWriter, _ *http.Request) { answerIssuePage(w, 240, 141, 240, "next") })
	stdout, _, err := runIssueBoth(t, "list")
	if err != nil {
		t.Fatal(err)
	}
	issueMustContain(t, stdout, "#240 ", "100 issue(s)", "Showing 100 of 240. Use --all")
	stdout, stderr, err := runIssueBoth(t, "list", "--json")
	if err != nil || !json.Valid([]byte(stdout)) || !strings.Contains(stderr, "Showing 100 of 240. Use --all") {
		t.Fatalf("%v\nstderr: %s", err, stderr)
	}
}

func TestIssueListAllFollowsThePages(t *testing.T) {
	var asked []url.Values
	serveIssues(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Query())
		switch r.URL.Query().Get("cursor") {
		case "":
			answerIssuePage(w, 250, 151, 250, "a+/=")
		case "a+/=":
			answerIssuePage(w, 152, 51, 250, "b") // two of the page before again
		case "b":
			answerIssuePage(w, 50, 1, 250, "")
		}
	})
	stdout, stderr, err := runIssueBoth(t, "list", "--all", "--search", "a & b", "--sort", "number", "--priority", "high,urgent", "--label", "needs, design", "--label", "bug",
		"--dir", "asc", "--assignee", "me", "--progress", "in_progress", "--json")
	if err != nil || stderr != "" {
		t.Fatal(err, stderr)
	}
	var page struct {
		Issues []struct {
			Number int `json:"number"`
			Future int `json:"future_field"`
		} `json:"issues"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal([]byte(stdout), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Issues) != 250 || page.Issues[0].Number != 250 || page.Issues[249].Number != 1 || page.Issues[7].Future != 243 || page.NextCursor != "" {
		t.Fatalf("%d issues, cursor %q", len(page.Issues), page.NextCursor)
	}
	if len(asked) != 3 {
		t.Fatalf("%d requests, want 3", len(asked))
	}
	for _, query := range asked {
		if query.Get("q") != "a & b" || query.Get("sort") != "number" || fmt.Sprint(query["priority"]) != "[high urgent]" ||
			fmt.Sprint(query["label"]) != "[needs, design bug]" || query.Get("state") != "open" || query.Has("limit") ||
			query.Get("dir") != "asc" || query.Get("assignee") != "me" || query.Get("progress") != "in_progress" {
			t.Fatalf("query = %v", query)
		}
	}
}

func TestIssueListAllReadsAgainWhenIssuesMove(t *testing.T) {
	for _, settles := range []bool{true, false} {
		requests := 0
		serveIssues(t, func(w http.ResponseWriter, _ *http.Request) {
			requests++
			if settles && requests > 1 {
				answerIssuePage(w, 5, 1, 5, "")
				return
			}
			answerIssuePage(w, 5, 2, 5, "")
		})
		stdout, _, err := runIssueBoth(t, "list", "--all")
		if err != nil {
			t.Fatal(err)
		}
		if settles && (requests != 2 || !strings.Contains(stdout, "5 issue(s)") || strings.Contains(stdout, "Showing")) {
			t.Fatalf("%d requests:\n%s", requests, stdout)
		}
		if !settles && (requests != issueListPasses || !strings.Contains(stdout, "Showing 4 of 5: issues kept changing")) {
			t.Fatalf("%d requests:\n%s", requests, stdout)
		}
	}
}

// The total is that of the state asked for: answerIssuePage counts 7 closed.
func TestIssueListCountsTheStateAskedFor(t *testing.T) {
	requests := 0
	serveIssues(t, func(w http.ResponseWriter, _ *http.Request) {
		requests++
		answerIssuePage(w, 7, 1, 250, "")
	})
	stdout, _, err := runIssueBoth(t, "list", "--state", "closed", "--all")
	if err != nil || requests != 1 || strings.Contains(stdout, "Showing") {
		t.Fatalf("%v, %d requests:\n%s", err, requests, stdout)
	}
	if stdout, _, err = runIssueBoth(t, "list", "--state", "all"); err != nil || !strings.Contains(stdout, "Showing 7 of 257.") {
		t.Fatalf("%v\n%s", err, stdout)
	}
}

func TestIssueListAllStopsAtARepeatedCursor(t *testing.T) {
	serveIssues(t, func(w http.ResponseWriter, _ *http.Request) { answerIssuePage(w, 5, 1, 9, "same") })
	if _, _, err := runIssueBoth(t, "list", "--all"); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("err = %v", err)
	}
}

// A server that predates search ignores what it does not know. Its answer is
// refused, not passed off as the filtered list.
func TestIssueListOnAnOlderServer(t *testing.T) {
	serveIssues(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"issues":[{"number":3,"title":"Old","state":"open","criteria_total":2,"criteria_verified":1}],"can_write":true}`)
	})
	stdout, stderr, err := runIssueBoth(t, "list", "--limit", "50")
	if err != nil || stderr != "" || !strings.Contains(stdout, "#3  open  1/2 verified  Old\n") {
		t.Fatalf("%v %s\n%s", err, stderr, stdout)
	}
	for _, args := range [][]string{{"--all"}, {"--search", "x"}, {"--sort", "number"}, {"--assignee", "me"}, {"--priority", "high"}, {"--label", "bug"}, {"--progress", "in_progress"}, {"--search", "x", "--json"}} {
		stdout, _, err := runIssueBoth(t, append([]string{"list"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "too old") || stdout != "" {
			t.Errorf("%v: %v %q", args, err, stdout)
		}
	}
}

func TestIssueListRefusesBadFlags(t *testing.T) {
	serveIssues(t, func(http.ResponseWriter, *http.Request) { t.Error("a request was sent") })
	for _, args := range [][]string{{"--all", "--limit", "5"}, {"--limit", "-1"}, {"--state", "done"}, {"--label", " "}} {
		if _, _, err := runIssueBoth(t, append([]string{"list"}, args...)...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

func TestIssueListRowSaysWhoAndWhy(t *testing.T) {
	expires := time.Now().Add(24*time.Minute + 30*time.Second).Unix()
	serveIssues(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"issues":[
			{"number":1,"title":"One","state":"open","priority":"urgent","assignee":{"name":"rae"},"labels":[{"name":"bug"},{"name":"ui"}],"progress":"in_progress","claim":{"agent":"codex\u001b[2J","person":{"name":"jo"},"expires_at":%d}},
			{"number":2,"title":"Two","state":"open","priority":"none","progress":"in_progress","open_links":1,"open_pr":31},
			{"number":3,"title":"Three","state":"open","priority":"none","progress":"not_started"}],
			"counts":{"open":3,"all":3},"next_cursor":""}`, expires)
	})
	stdout, _, err := runIssueBoth(t, "list")
	if err != nil {
		t.Fatal(err)
	}
	issueMustContain(t, stdout, "One  [urgent · rae · bug, ui · claimed by codex[2J (jo), 25m left]\n", "Two  [PR #31 open]\n", "Three\n")
	if strings.Contains(stdout, "\x1b") {
		t.Error("a terminal control character was printed")
	}
}

// Only kai issue claim prints a claim's id. --json is the server's own answer,
// so what it leaves out there is tested in kai-server.
func TestIssueClaimIDIsNotShown(t *testing.T) {
	const issue = `{"number":12,"title":"T","state":"open","priority":"none","progress":"in_progress","claim_id":"clm_secret","claim":{"claim_id":"clm_secret","agent":"codex","expires_at":4000000000}}`
	for body, args := range map[string][]string{
		issue: {"show", "12"},
		`{"issues":[` + issue + `],"counts":{"open":1,"all":1},"next_cursor":""}`: {"list"},
	} {
		startIssueServer(t, http.StatusOK, "application/json", body)
		stdout, stderr, err := runIssueBoth(t, args...)
		if err != nil {
			t.Fatal(err)
		}
		issueMustContain(t, stdout, "codex")
		if strings.Contains(stdout+stderr, "clm_secret") {
			t.Errorf("%v printed the claim id:\n%s%s", args, stdout, stderr)
		}
	}
}

// Every command shares the size check, so its error names no flag: most have
// none that would help.
func TestIssueOversizedResponse(t *testing.T) {
	block := bytes.Repeat([]byte(" "), 1<<20)
	serveIssues(t, func(w http.ResponseWriter, _ *http.Request) {
		for sent := 0; sent <= issueMaxResponse; sent += len(block) {
			if _, err := w.Write(block); err != nil {
				return // the client has read all it will
			}
		}
	})
	for _, args := range [][]string{{"show", "12"}, {"brief", "12"}, {"list"}, {"list", "--all"}} {
		stdout, _, err := runIssueBoth(t, args...)
		if err == nil || !strings.Contains(err.Error(), "too large to read") || strings.Contains(err.Error(), "--") || stdout != "" {
			t.Errorf("%v: err = %v, printed %d bytes", args, err, len(stdout))
		}
	}
}

func TestIssueLargestResponse(t *testing.T) {
	body := []byte(`{"number":12,"title":"T","state":"open"}`)
	body = append(body, bytes.Repeat([]byte(" "), issueMaxResponse-len(body))...)
	serveIssues(t, func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write(body); err != nil {
			t.Error(err)
		}
	})
	stdout, err := runIssue(t, "show", "12")
	if err != nil {
		t.Fatal(err)
	}
	issueMustContain(t, stdout, "#12  T")
}

func TestIssueEditSharing(t *testing.T) {
	const saved = `{"number":12,"title":"T","state":"open","priority":"high","assignee":{"name":"rae"},"labels":[{"name":"bug"}],"progress":"not_started"}`
	fake := startIssueServer(t, http.StatusOK, "application/json", saved)
	stdout, err := runIssue(t, "edit", "12", "--assignee", "me", "--priority", "HIGH", "--add-label", "bug", "--add-label", "a, b", "--remove-label", "ui")
	if err != nil {
		t.Fatal(err)
	}
	issueMustContain(t, stdout, "#12: edited", "Assignee: rae", "Priority: high", "Labels: bug")
	if _, err := runIssue(t, "create", "--title", "T", "--assignee", "none", "--priority", "low"); err != nil {
		t.Fatal(err)
	}
	if _, err := runIssue(t, "create", "--title", "T"); err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, request := range fake.received() {
		bodies = append(bodies, request.Method+" "+request.Body)
	}
	want := []string{
		`PATCH {"add_labels":["bug","a, b"],"assignee":"me","priority":"high","remove_labels":["ui"]}`,
		`POST {"assignee":"none","priority":"low","title":"T"}`,
		`POST {"title":"T"}`,
	}
	if strings.Join(bodies, "\n") != strings.Join(want, "\n") {
		t.Fatalf("sent:\n%s", strings.Join(bodies, "\n"))
	}
}

// An older server saves what it knows and says nothing of the rest.
func TestIssueSharingOnAnOlderServer(t *testing.T) {
	startIssueServer(t, http.StatusOK, "application/json", `{"number":12,"title":"T","state":"open"}`)
	for _, args := range [][]string{{"edit", "12", "--priority", "high"}, {"edit", "12", "--add-label", "bug", "--json"}} {
		if stdout, err := runIssue(t, args...); err == nil || !strings.Contains(err.Error(), "ignored them") || strings.Contains(stdout, "edited") {
			t.Errorf("%v: %v %q", args, err, stdout)
		}
	}
	for _, field := range []string{"--title", "--intent"} {
		stdout, err := runIssue(t, "edit", "12", field, "New", "--priority", "high")
		if err == nil || !strings.Contains(err.Error(), "ignored them") || !strings.Contains(stdout, "#12: edited") {
			t.Errorf("the saved %s is not reported: %v %q", field, err, stdout)
		}
	}
	stdout, err := runIssue(t, "create", "--title", "T", "--assignee", "me")
	if err == nil || !strings.Contains(stdout, "#12") {
		t.Errorf("a created issue's number is lost: %v %q", err, stdout)
	}
	if _, err := runIssue(t, "edit", "12", "--title", "New"); err != nil {
		t.Errorf("an edit it can do: %v", err)
	}
}

func TestIssueTestCriterionWarns(t *testing.T) {
	startIssueServer(t, http.StatusOK, "application/json", `{"number":12,"title":"T","state":"open"}`)
	for want, commands := range map[bool][][]string{
		true: {
			{"create", "--title", "T", "--criterion", "test:TestX=It works"},
			{"criteria", "add", "12", "test:TestX=It works"},
			{"criteria", "edit", "12", "c1", "--kind", "test", "--target", "TestX"},
		},
		false: {
			{"create", "--title", "T", "--criterion", "check:build=It builds"},
			{"criteria", "add", "12", "human=It works"},
			{"criteria", "edit", "12", "c1", "--text", "New words"},
		},
	} {
		for _, args := range commands {
			_, stderr, err := runIssueBoth(t, args...)
			if err != nil {
				t.Fatalf("%v was refused: %v", args, err)
			}
			if got := strings.Contains(stderr, "fails on the base and passes on the head"); got != want {
				t.Errorf("%v: warned %v, want %v: %s", args, got, want, stderr)
			}
		}
	}
}

func TestIssueClaimCommands(t *testing.T) {
	expires := time.Now().Add(30 * time.Minute).Unix()
	type sent struct{ path, body string }
	var requests []sent
	serveIssues(t, func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		if _, err := body.ReadFrom(r.Body); err != nil {
			t.Error(err)
		}
		requests = append(requests, sent{r.Method + " " + r.URL.RequestURI(), body.String()})
		switch {
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			fmt.Fprintf(w, `{"expires_at":%d,"lease_seconds":1800}`, expires)
		case strings.HasSuffix(r.URL.Path, "/release"):
			fmt.Fprint(w, `{"number":12,"title":"T","state":"open","priority":"none","progress":"not_started"}`)
		default:
			fmt.Fprintf(w, `{"claim_id":"clm_abc","agent":"codex","expires_at":%d,"lease_seconds":1800,"brief":"Issue #12: T\nINTENT\u001b[2J"}`, expires)
		}
	})
	stdout, err := runIssue(t, "claim", "12", "--agent", "codex")
	if err != nil {
		t.Fatal(err)
	}
	issueMustContain(t, stdout, "claimed for codex until "+issueClock(expires), "kai issue heartbeat 12 --claim clm_abc", "kai issue release 12 --claim clm_abc", "Issue #12: T")
	if strings.Contains(stdout, "\x1b") {
		t.Error("a terminal control character was printed")
	}
	for _, args := range [][]string{
		{"heartbeat", "12", "--claim", "clm_abc"},
		{"release", "12", "--claim", "clm_abc", "--note", "blocked"},
		{"release", "12", "--override"},
	} {
		if _, err := runIssue(t, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	const base = "POST /api/v1/orgs/acme/repos/api/issues/12/claim"
	want := []sent{
		{base, `{"agent":"codex"}`},
		{base + "/heartbeat", `{"claim_id":"clm_abc"}`},
		{base + "/release", `{"claim_id":"clm_abc","note":"blocked"}`},
		{base + "/release", `{"override":true}`},
	}
	if fmt.Sprint(requests) != fmt.Sprint(want) {
		t.Fatalf("sent %v", requests)
	}
	for _, args := range [][]string{{"claim", "12"}, {"claim", "12", "--agent", " "}, {"heartbeat", "12"}, {"heartbeat", "12", "--claim", " "},
		{"release", "12"}, {"release", "12", "--claim", " "}, {"release", "12", "--claim", "x", "--override"}} {
		if _, err := runIssue(t, args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	if len(requests) != len(want) {
		t.Error("a refused command sent a request")
	}
}

func TestIssueClaimWithoutAnID(t *testing.T) {
	for _, body := range []string{`{"agent":"codex","expires_at":4000000000}`, `{"claim_id":"  ","agent":"codex","expires_at":4000000000}`} {
		startIssueServer(t, http.StatusOK, "application/json", body)
		stdout, err := runIssue(t, "claim", "12", "--agent", "codex")
		if err == nil || !strings.Contains(err.Error(), "no claim id") || stdout != "" {
			t.Errorf("%s: err = %v, printed %q", body, err, stdout)
		}
	}
}

func TestIssueClaimHeldElsewhere(t *testing.T) {
	startIssueServer(t, http.StatusConflict, "application/json", `{"error":"codex has claimed this issue until 15:04 UTC","claim":{"agent":"codex","expires_at":1}}`)
	if _, err := runIssue(t, "claim", "12", "--agent", "me"); err == nil || !strings.Contains(err.Error(), "codex has claimed this issue until 15:04 UTC") {
		t.Fatalf("err = %v", err)
	}
}
