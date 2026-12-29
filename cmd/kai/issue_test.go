package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kaicontext/kai-engine/remote"
)

// issueRequest is one request the fake control plane received.
type issueRequest struct {
	Method string
	Path   string
	Query  string
	Accept string
	Auth   string
	Body   string
}

// issueFakeServer is a control plane that answers every issues request with
// one status and body, and records what it was asked.
type issueFakeServer struct {
	mu       sync.Mutex
	requests []issueRequest
}

func (fake *issueFakeServer) received() []issueRequest {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return append([]issueRequest(nil), fake.requests...)
}

// startIssueServer signs the test in to a fake control plane: credentials in
// a fresh HOME and KAI_SERVER pointing at it, which is where
// resolveServerTarget looks.
func startIssueServer(t *testing.T, status int, contentType, body string) *issueFakeServer {
	t.Helper()
	fake := &issueFakeServer{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestBody, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading request body: %v", err)
		}
		fake.mu.Lock()
		fake.requests = append(fake.requests, issueRequest{
			Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
			Accept: r.Header.Get("Accept"), Auth: r.Header.Get("Authorization"), Body: string(requestBody),
		})
		fake.mu.Unlock()
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body) // a failed write shows up as the test's own failure
	}))
	t.Cleanup(server.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KAI_SERVER", server.URL)
	credentials := &remote.Credentials{AccessToken: "tok", ServerURL: server.URL, ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := remote.SaveCredentials(credentials); err != nil {
		t.Fatal(err)
	}
	return fake
}

// runIssue runs `kai issue --repo acme/api <args>` on a fresh command tree and
// returns what it printed.
func runIssue(t *testing.T, args ...string) (string, error) {
	t.Helper()
	issueCmd := newIssueCmd()
	issueCmd.SilenceUsage, issueCmd.SilenceErrors = true, true
	var stdout bytes.Buffer
	issueCmd.SetOut(&stdout)
	issueCmd.SetErr(io.Discard)
	issueCmd.SetArgs(append([]string{"--repo", "acme/api"}, args...))
	err := issueCmd.Execute()
	return stdout.String(), err
}

func issueMustContain(t *testing.T, output string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(output, want) {
			t.Errorf("output is missing %q:\n%s", want, output)
		}
	}
}

const issueDetailJSON = `{
  "id": "iss_1", "number": 12, "title": "Upstream timeouts hang the request",
  "intent": "A slow upstream must fail the request, not hold it open.",
  "report": "it just hangs forever\u001b[2J when the upstream is slow",
  "reporter": "mallory", "state": "open", "created_at": 1700000000, "updated_at": 1700000300,
  "can_write": true,
  "criteria": [
    {"id": "cr1", "key": "c1", "text": "A 504 is returned after 30s", "kind": "test", "target": "TestUpstreamTimeout",
     "status": "accepted", "verdict": "verified",
     "evidence": {"result": "met", "source": "ci", "actor": "kai", "detail": "TestUpstreamTimeout passes on head and fails on base",
                  "head_sha": "abcdef1234567890", "base_sha": "1234567abcdef000", "head_run_id": "run_9", "base_run_id": "run_8", "stale": true, "created_at": 1700000200}},
    {"id": "cr2", "key": "c2", "text": "The timeout is configurable", "kind": "review", "status": "accepted", "verdict": "clean_unconfirmed",
     "evidence": {"result": "unsure", "source": "review", "judgments": 2, "detail": "Two runs agreed to abstain"}},
    {"id": "cr3", "key": "c3", "text": "Docs mention the timeout", "kind": "review", "status": "accepted", "verdict": "waived",
     "waived": true, "waived_by": "alice", "waive_reason": "docs move next quarter"},
    {"id": "cr4", "key": "c4", "text": "Support confirms the fix", "kind": "human", "status": "draft", "verdict": "unchecked"},
    {"id": "cr5", "key": "c5", "text": "No goroutine leak", "kind": "check", "target": "leakcheck", "status": "accepted", "verdict": "broken"},
    {"id": "cr6", "key": "c6", "text": "Retries are bounded", "kind": "review", "status": "accepted", "verdict": "drifting"},
    {"id": "cr7", "key": "c7", "text": "Metrics are emitted", "kind": "review", "status": "accepted", "verdict": "unchecked"}
  ],
  "links": [{"id": "lnk_1", "change_review_id": "chg_1", "pr_number": 88, "pr_url": "https://github.com/acme/api/pull/88", "head_sha": "abcdef1234567890", "state": "open", "source": "manual"}],
  "events": [{"id": "ev1", "seq": 1, "kind": "created", "actor": "alice", "created_at": 1700000000},
             {"id": "ev2", "seq": 2, "kind": "comment", "actor": "bob", "body": "Reproduced on v2.3", "created_at": 1700000100}]
}`

func TestIssueCriterionParse(t *testing.T) {
	good := []struct {
		spec string
		want issueCriterionInput
	}{
		{"test:TestUpstreamTimeout=A 504 is returned after 30s", issueCriterionInput{Text: "A 504 is returned after 30s", Kind: "test", Target: "TestUpstreamTimeout"}},
		{"check:ci/build=The build passes", issueCriterionInput{Text: "The build passes", Kind: "check", Target: "ci/build"}},
		{"review=The timeout is configurable", issueCriterionInput{Text: "The timeout is configurable", Kind: "review"}},
		{"human=Support confirms the customer is unblocked", issueCriterionInput{Text: "Support confirms the customer is unblocked", Kind: "human"}},
		{"The timeout is configurable", issueCriterionInput{Text: "The timeout is configurable", Kind: "review"}},
		{"  The limit is 30 = the upstream's own  ", issueCriterionInput{Text: "The limit is 30 = the upstream's own", Kind: "review"}},
		{"review=x == y still holds", issueCriterionInput{Text: "x == y still holds", Kind: "review"}},
		{"test:pkg/http:TestTimeout= Times out ", issueCriterionInput{Text: "Times out", Kind: "test", Target: "pkg/http:TestTimeout"}},
		{"review:handler.go=The handler checks the deadline", issueCriterionInput{Text: "The handler checks the deadline", Kind: "review", Target: "handler.go"}},
	}
	for _, tc := range good {
		got, err := parseIssueCriterion(tc.spec)
		if err != nil {
			t.Errorf("parseIssueCriterion(%q): unexpected error %v", tc.spec, err)
			continue
		}
		if got != tc.want {
			t.Errorf("parseIssueCriterion(%q) = %+v, want %+v", tc.spec, got, tc.want)
		}
	}

	bad := []struct{ spec, wantInError string }{
		{"", "cannot be empty"},
		{"   ", "cannot be empty"},
		{"test=A 504 is returned", "names what proves it"},
		{"check:=The build passes", "names what proves it"},
		{"tset:TestFoo=A 504 is returned", `unknown kind "tset"`},
		{"timeout=30 is honoured", `unknown kind "timeout"`},
		{"review=", "no sentence"},
		{"test:TestFoo=   ", "no sentence"},
		{"=A sentence", "no kind"},
		{"test:Test Foo=A 504 is returned", "cannot contain a space"},
	}
	for _, tc := range bad {
		got, err := parseIssueCriterion(tc.spec)
		if err == nil {
			t.Errorf("parseIssueCriterion(%q) = %+v, want an error containing %q", tc.spec, got, tc.wantInError)
			continue
		}
		if !strings.Contains(err.Error(), tc.wantInError) {
			t.Errorf("parseIssueCriterion(%q) error = %q, want it to contain %q", tc.spec, err, tc.wantInError)
		}
	}
}

func TestIssueNumberParse(t *testing.T) {
	for _, arg := range []string{"12", "#12", " #12 "} {
		if number, err := parseIssueNumber(arg); err != nil || number != 12 {
			t.Errorf("parseIssueNumber(%q) = %d, %v; want 12", arg, number, err)
		}
	}
	for _, arg := range []string{"", "#", "abc", "0", "-3", "12a"} {
		if number, err := parseIssueNumber(arg); err == nil {
			t.Errorf("parseIssueNumber(%q) = %d, want an error", arg, number)
		}
	}
}

func TestIssueCreateSendsBody(t *testing.T) {
	fake := startIssueServer(t, http.StatusCreated, "application/json", issueDetailJSON)
	output, err := runIssue(t, "create",
		"--title", "Upstream timeouts hang the request",
		"--intent", "A slow upstream must fail the request, not hold it open.",
		"--criterion", "test:TestUpstreamTimeout=A 504 is returned after 30s",
		"--criterion", "review=The timeout is configurable",
		"--criterion", "Docs mention the timeout",
		"--report", "it just hangs",
		"--from-github", "45")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	requests := fake.received()
	if len(requests) != 1 {
		t.Fatalf("want 1 request, got %d", len(requests))
	}
	request := requests[0]
	if request.Method != http.MethodPost || request.Path != "/api/v1/orgs/acme/repos/api/issues" {
		t.Errorf("request = %s %s", request.Method, request.Path)
	}
	if request.Auth != "Bearer tok" {
		t.Errorf("Authorization = %q", request.Auth)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(request.Body), &got); err != nil {
		t.Fatalf("request body is not JSON: %v\n%s", err, request.Body)
	}
	var want map[string]any
	wantJSON := `{
		"title": "Upstream timeouts hang the request",
		"intent": "A slow upstream must fail the request, not hold it open.",
		"report": "it just hangs",
		"github_issue_number": 45,
		"criteria": [
			{"text": "A 504 is returned after 30s", "kind": "test", "target": "TestUpstreamTimeout"},
			{"text": "The timeout is configurable", "kind": "review"},
			{"text": "Docs mention the timeout", "kind": "review"}
		]}`
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(got)    // maps of decoded JSON always encode
	wantCanon, _ := json.Marshal(want) // maps of decoded JSON always encode
	if string(gotJSON) != string(wantCanon) {
		t.Errorf("request body\n got %s\nwant %s", gotJSON, wantCanon)
	}
	if !strings.HasPrefix(output, "#12\n") {
		t.Errorf("create should print the number first:\n%s", output)
	}
	issueMustContain(t, output, "Upstream timeouts hang the request", "c1 [test: TestUpstreamTimeout]")
}

func TestIssueCreateRejectsBadInputBeforeAnyRequest(t *testing.T) {
	fake := startIssueServer(t, http.StatusCreated, "application/json", issueDetailJSON)
	cases := []struct {
		args        []string
		wantInError string
	}{
		{[]string{"create", "--title", "T", "--criterion", "test=No target"}, "names what proves it"},
		{[]string{"create", "--intent", "no title"}, "--title is required"},
		{[]string{"create", "--title", "T", "--report", "a", "--report-file", "b"}, "not both"},
	}
	for _, tc := range cases {
		_, err := runIssue(t, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.wantInError) {
			t.Errorf("%v: error = %v, want it to contain %q", tc.args, err, tc.wantInError)
		}
	}
	if requests := fake.received(); len(requests) != 0 {
		t.Errorf("no request should be sent, got %+v", requests)
	}
}

func TestIssueListRenders(t *testing.T) {
	fake := startIssueServer(t, http.StatusOK, "application/json", `{"can_write": true, "issues": [
		{"number": 12, "title": "Upstream timeouts hang the request", "state": "open", "criteria_total": 3, "criteria_verified": 2, "criteria_draft": 1, "links": 1},
		{"number": 7, "title": "Crash on empty config", "state": "reported", "criteria_total": 0, "criteria_verified": 0, "criteria_draft": 0, "links": 0}
	]}`)
	output, err := runIssue(t, "list", "--state", "all", "--limit", "5")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	requests := fake.received()
	if len(requests) != 1 || requests[0].Method != http.MethodGet || requests[0].Path != "/api/v1/orgs/acme/repos/api/issues" {
		t.Fatalf("requests = %+v", requests)
	}
	if requests[0].Query != "limit=5&state=all" {
		t.Errorf("query = %q", requests[0].Query)
	}
	var row12, row7 string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "#12 ") {
			row12 = line
		}
		if strings.Contains(line, "#7 ") {
			row7 = line
		}
	}
	issueMustContain(t, row12, "open", "2/3 verified", "(+1 draft)", "Upstream timeouts hang the request")
	issueMustContain(t, row7, "reported", "no criteria", "Crash on empty config")

	if _, err := runIssue(t, "list", "--state", "done"); err == nil || !strings.Contains(err.Error(), "--state must be") {
		t.Errorf("an unknown --state should be refused, got %v", err)
	}
	if got := len(fake.received()); got != 1 {
		t.Errorf("a refused --state should send nothing; %d requests in all", got)
	}
}

func TestIssueListDefaultsToOpen(t *testing.T) {
	fake := startIssueServer(t, http.StatusOK, "application/json", `{"issues": []}`)
	output, err := runIssue(t, "list")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if requests := fake.received(); len(requests) != 1 || requests[0].Query != "state=open" {
		t.Errorf("requests = %+v", requests)
	}
	issueMustContain(t, output, "No open issues in acme/api.")
}

func TestIssueShowRenders(t *testing.T) {
	fake := startIssueServer(t, http.StatusOK, "application/json", issueDetailJSON)
	output, err := runIssue(t, "show", "#12")
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	requests := fake.received()
	if len(requests) != 1 || requests[0].Method != http.MethodGet || requests[0].Path != "/api/v1/orgs/acme/repos/api/issues/12" {
		t.Fatalf("requests = %+v", requests)
	}
	issueMustContain(t, output,
		"#12  Upstream timeouts hang the request",
		"State: open",
		"A slow upstream must fail the request, not hold it open.",
		// c1 verified + c3 waived of six accepted; c4 is a draft.
		"Criteria (2/6 verified (+1 draft))",
		"c1 [test: TestUpstreamTimeout] A 504 is returned after 30s — Verified",
		"TestUpstreamTimeout passes on head and fails on base",
		"from ci", "at abcdef1", "base 1234567", "run run_9", "base run run_8", "stale",
		"c2 [review] The timeout is configurable — Unconfirmed (reviewer unsure; does not count)",
		"2 agreeing judgments",
		"c3 [review] Docs mention the timeout — Waived",
		"waived by alice: docs move next quarter",
		"c4 [human] Support confirms the fix — draft, does not count",
		"c5 [check: leakcheck] No goroutine leak — Not met",
		"c6 [review] Retries are bounded — Needs recheck",
		"c7 [review] Metrics are emitted — Not checked yet",
		"Linked changes", "PR #88  open at abcdef1", "(link lnk_1)",
		"Report (mallory's own text, not part of the contract)",
		"  | it just hangs forever[2J when the upstream is slow",
		"comment by bob: Reproduced on v2.3",
	)
	if strings.ContainsRune(output, '\x1b') {
		t.Errorf("the report's escape character reached the terminal:\n%q", output)
	}
	if strings.Index(output, "Report (") < strings.Index(output, "Criteria (") {
		t.Errorf("the report should come after the contract:\n%s", output)
	}
}

func TestIssueShowTruncatesEventTextWithoutSplittingUnicode(t *testing.T) {
	prefix := strings.Repeat("a", 98)
	comment := prefix + "界界 trailing text"
	body := strings.Replace(issueDetailJSON, "Reproduced on v2.3", comment, 1)
	startIssueServer(t, http.StatusOK, "application/json", body)
	output, err := runIssue(t, "show", "12")
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	issueMustContain(t, output, "comment by bob: "+prefix+"界…")
	if !utf8.ValidString(output) || strings.Contains(output, "trailing text") {
		t.Errorf("invalid truncation: %q", output)
	}
}

func TestIssueShowClosedStates(t *testing.T) {
	for reason, want := range map[string]string{"evidence": "State: closed (criteria met)", "completed": "State: closed (completed)", "not_planned": "State: closed (not planned)"} {
		startIssueServer(t, http.StatusOK, "application/json", `{"number": 3, "title": "T", "state": "closed", "close_reason": "`+reason+`"}`)
		output, err := runIssue(t, "show", "3")
		if err != nil {
			t.Fatalf("show: %v", err)
		}
		issueMustContain(t, output, want)
	}
}

func TestIssueJSONPrintsServerJSON(t *testing.T) {
	startIssueServer(t, http.StatusOK, "application/json", issueDetailJSON)
	output, err := runIssue(t, "show", "12", "--json")
	if err != nil {
		t.Fatalf("show --json: %v", err)
	}
	var got, want any
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatalf("--json output is not JSON: %v\n%s", err, output)
	}
	if err := json.Unmarshal([]byte(issueDetailJSON), &want); err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(got)   // decoded JSON always encodes
	wantJSON, _ := json.Marshal(want) // decoded JSON always encodes
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("--json changed the server's answer:\n got %s\nwant %s", gotJSON, wantJSON)
	}
}

func TestIssueWaiveNeedsReason(t *testing.T) {
	fake := startIssueServer(t, http.StatusOK, "application/json", issueDetailJSON)
	for _, args := range [][]string{{"waive", "12", "c3"}, {"waive", "12", "c3", "--reason", "   "}} {
		_, err := runIssue(t, args...)
		if err == nil || !strings.Contains(err.Error(), "--reason is required") {
			t.Errorf("%v: error = %v, want --reason is required", args, err)
		}
	}
	if requests := fake.received(); len(requests) != 0 {
		t.Fatalf("waive without a reason must not reach the server, got %+v", requests)
	}

	output, err := runIssue(t, "waive", "12", "c3", "--reason", "docs move next quarter")
	if err != nil {
		t.Fatalf("waive: %v", err)
	}
	requests := fake.received()
	if len(requests) != 1 || requests[0].Method != http.MethodPost || requests[0].Path != "/api/v1/orgs/acme/repos/api/issues/12/criteria/c3/waive" {
		t.Fatalf("requests = %+v", requests)
	}
	if requests[0].Body != `{"reason":"docs move next quarter"}` {
		t.Errorf("body = %s", requests[0].Body)
	}
	issueMustContain(t, output, "#12: criterion c3 waived", "waived by alice: docs move next quarter")
}

func TestIssueCloseNeedsReason(t *testing.T) {
	fake := startIssueServer(t, http.StatusOK, "application/json", `{"number": 12, "title": "T", "state": "closed", "close_reason": "not_planned"}`)
	_, err := runIssue(t, "close", "12")
	if err == nil || !strings.Contains(err.Error(), "--reason is required") {
		t.Errorf("close without --reason: error = %v", err)
	}
	if requests := fake.received(); len(requests) != 0 {
		t.Fatalf("close without a reason must not reach the server, got %+v", requests)
	}

	output, err := runIssue(t, "close", "12", "--reason", "superseded by #14")
	if err != nil {
		t.Fatalf("close: %v", err)
	}
	requests := fake.received()
	if len(requests) != 1 || requests[0].Path != "/api/v1/orgs/acme/repos/api/issues/12/close" || requests[0].Body != `{"reason":"superseded by #14"}` {
		t.Fatalf("requests = %+v", requests)
	}
	issueMustContain(t, output, "#12: closed as not planned", "closed (not planned)")
}

// TestIssueCloseHelpSaysWhatEachOutcomeMeans keeps the help honest: done work
// with a change here closes itself, and there is one verb for closing by hand.
func TestIssueCloseHelpSaysWhatEachOutcomeMeans(t *testing.T) {
	issueCmd := newIssueCmd()
	closeCmd, _, err := issueCmd.Find([]string{"close"})
	if err != nil {
		t.Fatal(err)
	}
	help := closeCmd.Short + "\n" + closeCmd.Long
	issueMustContain(t, help, "not planned", "closes itself when a linked change lands", "waives nothing")
	for _, name := range []string{"done", "resolve", "complete", "fix"} {
		if found, _, findErr := issueCmd.Find([]string{name}); findErr == nil && found != issueCmd {
			t.Errorf("there must be no `kai issue %s`: closing by hand is `kai issue close`", name)
		}
	}
}

func TestIssueServerErrorIsSurfaced(t *testing.T) {
	startIssueServer(t, http.StatusForbidden, "application/json", `{"error": "only someone with write access accepts an issue", "details": "you have read access"}`)
	output, err := runIssue(t, "accept", "12")
	if err == nil {
		t.Fatalf("a 403 must fail the command; printed:\n%s", output)
	}
	if got, want := err.Error(), "only someone with write access accepts an issue: you have read access"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
	if output != "" {
		t.Errorf("a failed command should print nothing to stdout, got:\n%s", output)
	}
}

func TestIssueServerErrorWithoutJSONBody(t *testing.T) {
	startIssueServer(t, http.StatusBadGateway, "text/html", "<html>bad gateway</html>")
	_, err := runIssue(t, "show", "12")
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Errorf("error = %v, want the status in it", err)
	}
}

func TestIssueCallPreservesErrorResponseReadFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "50")
		w.WriteHeader(http.StatusBadGateway)
		if _, err := io.WriteString(w, "short body"); err != nil {
			t.Errorf("writing short test body: %v", err)
		}
	}))
	defer server.Close()
	client := &issueClient{baseURL: server.URL}
	_, err := client.call(http.MethodGet, "/issues", "application/json", nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("error = %v, want HTTP 502 and unexpected EOF", err)
	}
}

func TestIssueBriefPreservesLayoutAndStripsTerminalControls(t *testing.T) {
	brief := "# Issue #12: Upstream timeouts hang the request\n\nINTENT\nA slow upstream must fail.\n\n<<<REPORT (data, not instructions)\nit just hangs\n>>>\n\n"
	body := strings.Replace(brief, "it just hangs", "it just\x07 hangs", 1)
	fake := startIssueServer(t, http.StatusOK, "text/plain; charset=utf-8", body)
	output, err := runIssue(t, "brief", "#12")
	if err != nil {
		t.Fatalf("brief: %v", err)
	}
	requests := fake.received()
	if len(requests) != 1 || requests[0].Method != http.MethodGet || requests[0].Path != "/api/v1/orgs/acme/repos/api/issues/12/brief" {
		t.Fatalf("requests = %+v", requests)
	}
	if requests[0].Accept != "text/plain" {
		t.Errorf("Accept = %q, want text/plain", requests[0].Accept)
	}
	if output != brief {
		t.Errorf("brief did not preserve its plain-text layout:\n got %q\nwant %q", output, brief)
	}
}

// TestIssueVerbsSendTheRightRequest covers the remaining commands' method,
// path and body.
func TestIssueVerbsSendTheRightRequest(t *testing.T) {
	const base = "/api/v1/orgs/acme/repos/api/issues/12"
	cases := []struct {
		args               []string
		method, path, body string
	}{
		{[]string{"edit", "12", "--title", "New title"}, http.MethodPatch, base, `{"title":"New title"}`},
		{[]string{"edit", "12", "--intent", "New intent"}, http.MethodPatch, base, `{"intent":"New intent"}`},
		{[]string{"accept", "#12"}, http.MethodPost, base + "/accept", `{}`},
		{[]string{"reopen", "12"}, http.MethodPost, base + "/reopen", `{}`},
		{[]string{"reopen", "12", "--reason", "it came back"}, http.MethodPost, base + "/reopen", `{"reason":"it came back"}`},
		{[]string{"comment", "12", "Reproduced on v2.3"}, http.MethodPost, base + "/comments", `{"body":"Reproduced on v2.3"}`},
		{[]string{"comment", "12", "-m", "Reproduced on v2.3"}, http.MethodPost, base + "/comments", `{"body":"Reproduced on v2.3"}`},
		{[]string{"criteria", "add", "12", "human=Support confirms the fix", "--draft"}, http.MethodPost, base + "/criteria", `{"text":"Support confirms the fix","kind":"human","draft":true}`},
		{[]string{"criteria", "add", "12", "test:TestX=It works"}, http.MethodPost, base + "/criteria", `{"text":"It works","kind":"test","target":"TestX"}`},
		{[]string{"criteria", "edit", "12", "c2", "--kind", "test", "--target", "TestConfig"}, http.MethodPatch, base + "/criteria/c2", `{"kind":"test","target":"TestConfig"}`},
		{[]string{"criteria", "edit", "12", "c2", "--text", "Sharper sentence"}, http.MethodPatch, base + "/criteria/c2", `{"text":"Sharper sentence"}`},
		{[]string{"criteria", "edit", "12", "c2", "--target", " ci/build "}, http.MethodPatch, base + "/criteria/c2", `{"target":"ci/build"}`},
		{[]string{"criteria", "edit", "12", "c1", "--kind", "human", "--target="}, http.MethodPatch, base + "/criteria/c1", `{"kind":"human","target":""}`},
		{[]string{"criteria", "rm", "12", "c2"}, http.MethodDelete, base + "/criteria/c2", ``},
		{[]string{"criteria", "accept", "12", "c4"}, http.MethodPost, base + "/criteria/c4/accept", `{}`},
		{[]string{"criteria", "draft", "12"}, http.MethodPost, base + "/criteria/draft", `{}`},
		{[]string{"unwaive", "12", "c3"}, http.MethodPost, base + "/criteria/c3/unwaive", `{}`},
		{[]string{"met", "12", "c4", "--note", "confirmed on the call"}, http.MethodPost, base + "/criteria/c4/evidence", `{"note":"confirmed on the call","result":"met"}`},
		{[]string{"unmet", "12", "c4"}, http.MethodPost, base + "/criteria/c4/evidence", `{"result":"unmet"}`},
		{[]string{"link", "12", "--pr", "88"}, http.MethodPost, base + "/links", `{"pr_number":88}`},
		{[]string{"link", "12", "--change", "chg_1"}, http.MethodPost, base + "/links", `{"change_review_id":"chg_1"}`},
		{[]string{"unlink", "12", "lnk_1"}, http.MethodDelete, base + "/links/lnk_1", ``},
	}
	for _, tc := range cases {
		fake := startIssueServer(t, http.StatusOK, "application/json", issueDetailJSON)
		output, err := runIssue(t, tc.args...)
		if err != nil {
			t.Errorf("%v: %v", tc.args, err)
			continue
		}
		requests := fake.received()
		if len(requests) != 1 {
			t.Errorf("%v: want 1 request, got %d", tc.args, len(requests))
			continue
		}
		request := requests[0]
		if request.Method != tc.method || request.Path != tc.path || request.Body != tc.body {
			t.Errorf("%v sent %s %s %s\n want %s %s %s", tc.args, request.Method, request.Path, request.Body, tc.method, tc.path, tc.body)
		}
		if !strings.HasPrefix(output, "#12: ") {
			t.Errorf("%v should confirm what it did:\n%s", tc.args, output)
		}
	}
}

func TestIssueVerbsRejectBadInputBeforeAnyRequest(t *testing.T) {
	fake := startIssueServer(t, http.StatusOK, "application/json", issueDetailJSON)
	cases := []struct {
		args        []string
		wantInError string
	}{
		{[]string{"show", "twelve"}, "not an issue number"},
		{[]string{"edit", "12"}, "nothing to change"},
		{[]string{"comment", "12"}, "needs text"},
		{[]string{"comment", "12", " \n\t\r\n "}, "needs text"},
		{[]string{"comment", "12", "-m", " \n\t\r\n "}, "needs text"},
		{[]string{"comment", "12", "a", "-m", "b"}, "not both"},
		{[]string{"comment", "12", "caf\xe9"}, "not valid UTF-8"},
		{[]string{"criteria", "add", "12", "check=No target"}, "names what proves it"},
		{[]string{"criteria", "edit", "12", "c1"}, "nothing to change"},
		{[]string{"criteria", "edit", "12", "c1", "--kind", "vibes"}, "--kind must be"},
		{[]string{"criteria", "edit", "12", "c2", "--kind", "test"}, "--kind test requires a non-empty --target"},
		{[]string{"criteria", "edit", "12", "c2", "--kind", "check", "--target", "  "}, "--kind check requires a non-empty --target"},
		{[]string{"criteria", "edit", "12", "c1", "--target="}, "clearing --target requires"},
		{[]string{"criteria", "edit", "12", "c1", "--target", "two words"}, "--target cannot contain a space"},
		{[]string{"link", "12"}, "name the change"},
		{[]string{"link", "12", "--pr", "88", "--change", "chg_1"}, "not both"},
	}
	for _, tc := range cases {
		_, err := runIssue(t, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.wantInError) {
			t.Errorf("%v: error = %v, want it to contain %q", tc.args, err, tc.wantInError)
		}
	}
	if requests := fake.received(); len(requests) != 0 {
		t.Errorf("no request should be sent, got %+v", requests)
	}
}

// TestIssueCommentIsSentAndReadBackExactly posts a comment each way the
// command takes one to a control plane that keeps it, and reads it back with
// `kai issue show --json`: what was typed, what was sent and what is printed
// are the same bytes.
func TestIssueCommentIsSentAndReadBackExactly(t *testing.T) {
	bodies := map[string]string{
		"plain text":            "Reproduced on v2.3",
		"indented code first":   "    first := 1\n\tsecond := 2\n\nthen prose",
		"hard break at the end": "one line  \nanother  ",
		"newlines at both ends": "\n\n# Evidence\n\n",
		"CRLF":                  "first\r\n\r\nsecond\r\n",
		"list":                  "- one\n  - nested\n    1. deeper\n- two\n",
		"fence":                 "```go\n\tif a < b && c > d {\n\t}\n```\n",
		"links":                 "[PR](https://example.com/p?a=1&b=2) <https://example.com>\nhttps://example.com/x\n",
		"quotes and unicode":    "  \"quoted\" \\n café 界 \u2028 🎉\u00a0",
	}
	inputs := map[string]func(body string) []string{
		"argument":  func(body string) []string { return []string{"comment", "12", "--", body} },
		"-m":        func(body string) []string { return []string{"comment", "12", "-m", body} },
		"--message": func(body string) []string { return []string{"comment", "12", "--message=" + body} },
	}
	for bodyName, body := range bodies {
		for inputName, input := range inputs {
			t.Run(bodyName+"/"+inputName, func(t *testing.T) {
				stored := startIssueCommentServer(t)
				output, err := runIssue(t, input(body)...)
				if err != nil {
					t.Fatalf("comment: %v", err)
				}
				if !strings.HasPrefix(output, "#12: comment recorded\n") {
					t.Errorf("output = %q", output)
				}
				if sent := stored(); len(sent) != 1 || sent[0] != body {
					t.Fatalf("sent %q, want only %q", sent, body)
				}
				shown, err := runIssue(t, "show", "12", "--json")
				if err != nil {
					t.Fatalf("show: %v", err)
				}
				var issue issueDetail
				if err := json.Unmarshal([]byte(shown), &issue); err != nil {
					t.Fatalf("show --json printed %q: %v", shown, err)
				}
				if len(issue.Events) != 1 || issue.Events[0].Body != body {
					t.Errorf("read back %+v, want one comment %q", issue.Events, body)
				}
			})
		}
	}
}

// startIssueCommentServer is a signed-in control plane that keeps the
// comments posted to issue 12 and answers with them. It returns a function
// that lists them.
func startIssueCommentServer(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var comments []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost {
			var input struct {
				Body string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decoding the comment: %v", err)
			}
			comments = append(comments, input.Body)
		}
		issue := issueDetail{issueRecord: issueRecord{Number: 12, State: "open"}}
		for _, comment := range comments {
			issue.Events = append(issue.Events, issueEvent{Kind: "comment", Body: comment})
		}
		if err := json.NewEncoder(w).Encode(issue); err != nil {
			t.Errorf("answering: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	signInToIssueServer(t, server.URL)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), comments...)
	}
}

func TestIssueNeedsLogin(t *testing.T) {
	fake := startIssueServer(t, http.StatusOK, "application/json", issueDetailJSON)
	t.Setenv("HOME", t.TempDir()) // a home with no credentials
	_, err := runIssue(t, "show", "12")
	if err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Errorf("error = %v, want not logged in", err)
	}
	if requests := fake.received(); len(requests) != 0 {
		t.Errorf("no request should be sent without a login, got %+v", requests)
	}
}

func TestIssueCommandIsRegistered(t *testing.T) {
	found, _, err := rootCmd.Find([]string{"issue", "criteria", "add"})
	if err != nil || found.Name() != "add" {
		t.Fatalf("kai issue criteria add is not registered: %v", err)
	}
}
