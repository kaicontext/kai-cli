package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaicontext/kai-engine/remote"
)

const (
	issueClosePath = "/api/v1/orgs/acme/repos/api/issues/12"

	// Every criterion met, no linked change: what completed closes exist for.
	issueEligibleJSON = `{"number": 12, "title": "Publish the pricing page", "state": "open", "can_write": true,
		"criteria": [{"id": "cr1", "key": "c1", "text": "Published", "kind": "human", "status": "accepted", "verdict": "verified"},
		             {"id": "cr2", "key": "c2", "text": "Translated", "kind": "human", "status": "accepted", "verdict": "waived", "waived": true}],
		"links": [], "events": [], "completion": {"allowed": true, "total": 2, "met": 2}}`
	issueCompletedJSON = `{"number": 12, "title": "Publish the pricing page", "state": "closed", "close_reason": "completed", "closed_at": 1700000400,
		"criteria": [{"id": "cr1", "key": "c1", "text": "Published", "kind": "human", "status": "accepted", "verdict": "verified"},
		             {"id": "cr2", "key": "c2", "text": "Translated", "kind": "human", "status": "accepted", "verdict": "waived", "waived": true}],
		"links": [], "events": [], "completion": {"allowed": false, "total": 2, "met": 2, "reason": "The issue is already closed."}}`
	issueNotPlannedJSON = `{"number": 12, "title": "Publish the pricing page", "state": "closed", "close_reason": "not_planned"}`
)

type issueAnswer struct {
	status int
	body   string
}

// issueCloseServer answers the read of issue 12 and the close of it, each with
// its own answer, and records what it was asked. Anything else is a 500.
type issueCloseServer struct {
	mu       sync.Mutex
	requests []issueRequest
}

func (fake *issueCloseServer) received() []issueRequest {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return append([]issueRequest(nil), fake.requests...)
}

// startIssueCloseServer signs the test in to the fake, as startIssueServer does.
func startIssueCloseServer(t *testing.T, read, closing issueAnswer) *issueCloseServer {
	t.Helper()
	fake := &issueCloseServer{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestBody, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading request body: %v", err)
		}
		fake.mu.Lock()
		fake.requests = append(fake.requests, issueRequest{Method: r.Method, Path: r.URL.Path,
			Auth: r.Header.Get("Authorization"), Body: string(requestBody)})
		fake.mu.Unlock()
		answer := issueAnswer{http.StatusInternalServerError, `{"error": "unexpected request"}`}
		switch r.Method + " " + r.URL.Path {
		case "GET " + issueClosePath:
			answer = read
		case "POST " + issueClosePath + "/close":
			answer = closing
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body) // a failed write shows up as the test's own failure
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

func TestIssueCloseCompletedSendsTheExactRequest(t *testing.T) {
	cases := []struct {
		name, body string
		args       []string
	}{
		{"no note", `{"outcome":"completed"}`, nil},
		{"blank note", `{"outcome":"completed"}`, []string{"--note", "  "}},
		{"note", `{"outcome":"completed","reason":"Published in marketing-site"}`, []string{"--note", " Published in marketing-site "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := startIssueCloseServer(t, issueAnswer{http.StatusOK, issueEligibleJSON}, issueAnswer{http.StatusOK, issueCompletedJSON})
			output, err := runIssue(t, append([]string{"close", "#12", "--completed"}, tc.args...)...)
			if err != nil {
				t.Fatalf("close --completed: %v", err)
			}
			requests := fake.received()
			want := []issueRequest{
				{Method: http.MethodGet, Path: issueClosePath, Auth: "Bearer tok"},
				{Method: http.MethodPost, Path: issueClosePath + "/close", Auth: "Bearer tok", Body: tc.body},
			}
			if len(requests) != len(want) || requests[0] != want[0] || requests[1] != want[1] {
				t.Fatalf("requests\n got %+v\nwant %+v", requests, want)
			}
			if wantOutput := "#12: closed as completed\n  closed (completed), 2/2 verified\n"; output != wantOutput {
				t.Errorf("output = %q, want %q", output, wantOutput)
			}
		})
	}
}

func TestIssueCloseCompletedJSONPrintsTheClosedIssueOnce(t *testing.T) {
	startIssueCloseServer(t, issueAnswer{http.StatusOK, issueEligibleJSON}, issueAnswer{http.StatusOK, issueCompletedJSON})
	output, err := runIssue(t, "close", "12", "--completed", "--json")
	if err != nil {
		t.Fatalf("close --completed --json: %v", err)
	}
	var issue issueRecord
	if err := json.Unmarshal([]byte(output), &issue); err != nil {
		t.Fatalf("output is not one JSON document: %v\n%s", err, output)
	}
	if issue.State != "closed" || issue.CloseReason != "completed" {
		t.Errorf("printed issue = %+v", issue)
	}
}

// Without a plain yes from the server nothing is sent that could change the
// issue: an older server would take the note as the reason for a not-planned
// close.
func TestIssueCloseCompletedStopsBeforeTheCloseUnlessAllowed(t *testing.T) {
	open := func(completion string) string {
		return `{"number": 12, "title": "T", "state": "open"` + completion + `}`
	}
	cases := []struct {
		name        string
		read        issueAnswer
		wantInError string
	}{
		{"old server", issueAnswer{http.StatusOK, open("")}, "cannot close an issue as completed yet; nothing was changed"},
		{"null completion", issueAnswer{http.StatusOK, open(`, "completion": null`)}, "cannot close an issue as completed yet; nothing was changed"},
		{"completion without allowed", issueAnswer{http.StatusOK, open(`, "completion": {}`)}, "the server does not allow it"},
		{"criterion not met", issueAnswer{http.StatusOK, open(`, "completion": {"allowed": false, "reason": "2 of 3 criteria met or waived; c3 is not."}`)},
			"#12 cannot be closed as completed: 2 of 3 criteria met or waived; c3 is not."},
		{"no criteria", issueAnswer{http.StatusOK, open(`, "completion": {"allowed": false, "reason": "There are no accepted criteria, so nothing shows the work is done."}`)},
			"There are no accepted criteria"},
		{"draft", issueAnswer{http.StatusOK, open(`, "completion": {"allowed": false, "reason": "c2 is still a draft: accept or remove it first."}`)},
			"c2 is still a draft"},
		{"open linked change", issueAnswer{http.StatusOK, open(`, "completion": {"allowed": false, "reason": "PR #88 is still open; the issue closes when it lands with the criteria met."}`)},
			"PR #88 is still open"},
		{"already closed", issueAnswer{http.StatusOK, issueCompletedJSON}, "The issue is already closed."},
		{"signed out", issueAnswer{http.StatusUnauthorized, ``}, "unauthorized (401)"},
		{"no such issue", issueAnswer{http.StatusNotFound, `{"error": "no such issue"}`}, "no such issue"},
		{"not JSON", issueAnswer{http.StatusOK, `<html>`}, "decoding the issue"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A close that did get through would answer as an old server does.
			fake := startIssueCloseServer(t, tc.read, issueAnswer{http.StatusOK, issueNotPlannedJSON})
			for _, extra := range [][]string{nil, {"--json"}} {
				before := len(fake.received())
				output, err := runIssue(t, append([]string{"close", "12", "--completed", "--note", "Published"}, extra...)...)
				if err == nil || !strings.Contains(err.Error(), tc.wantInError) {
					t.Errorf("%v: error = %v, want it to contain %q", extra, err, tc.wantInError)
				}
				if output != "" {
					t.Errorf("%v: a refused close should print nothing to stdout, got:\n%s", extra, output)
				}
				requests := fake.received()[before:]
				if len(requests) != 1 || requests[0].Method != http.MethodGet {
					t.Errorf("%v: want only the read of the issue, got %+v", extra, requests)
				}
			}
		})
	}
}

// The server decides again when it closes; its refusal is passed on as it is.
func TestIssueCloseCompletedSurfacesTheServersRefusal(t *testing.T) {
	cases := []struct {
		name    string
		closing issueAnswer
		want    string
	}{
		{"not a writer", issueAnswer{http.StatusForbidden, `{"error": "only someone with write access closes an issue"}`}, "only someone with write access closes an issue"},
		{"changed since the read", issueAnswer{http.StatusConflict, `{"error": "1 of 2 criteria met or waived; c2 is not."}`}, "1 of 2 criteria met or waived; c2 is not."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			startIssueCloseServer(t, issueAnswer{http.StatusOK, issueEligibleJSON}, tc.closing)
			output, err := runIssue(t, "close", "12", "--completed")
			if err == nil || err.Error() != tc.want {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if output != "" {
				t.Errorf("a refused close should print nothing to stdout, got:\n%s", output)
			}
		})
	}
}

// During a rollout the read can reach a new server and the close an old one.
// The command must not report a not-planned close as a completed one.
func TestIssueCloseCompletedChecksWhatWasRecorded(t *testing.T) {
	cases := []struct{ name, answer, wantInError string }{
		{"closed as not planned", issueNotPlannedJSON, "recorded #12 as closed (not planned), not completed; undo it with `kai issue reopen 12`"},
		{"still open", issueEligibleJSON, `#12 is "open", not closed as completed`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			startIssueCloseServer(t, issueAnswer{http.StatusOK, issueEligibleJSON}, issueAnswer{http.StatusOK, tc.answer})
			for _, extra := range [][]string{nil, {"--json"}} {
				output, err := runIssue(t, append([]string{"close", "12", "--completed", "--note", "Published"}, extra...)...)
				if err == nil || !strings.Contains(err.Error(), tc.wantInError) {
					t.Errorf("%v: error = %v, want it to contain %q", extra, err, tc.wantInError)
				}
				if output != "" {
					t.Errorf("%v: nothing should claim success on stdout, got:\n%s", extra, output)
				}
			}
		})
	}
}

func TestIssueCloseRejectsMixedOutcomesBeforeAnyRequest(t *testing.T) {
	fake := startIssueCloseServer(t, issueAnswer{http.StatusOK, issueEligibleJSON}, issueAnswer{http.StatusOK, issueCompletedJSON})
	cases := []struct {
		args        []string
		wantInError string
	}{
		{[]string{"close", "12", "--completed", "--reason", "superseded"}, "use --completed or --reason, not both"},
		{[]string{"close", "12", "--completed", "--reason", ""}, "use --completed or --reason, not both"},
		{[]string{"close", "12", "--note", "Published"}, "--note goes with --completed"},
		{[]string{"close", "12", "--reason", "superseded", "--note", "Published"}, "--note goes with --completed"},
		{[]string{"close", "12", "--completed=false"}, "--reason is required"},
		{[]string{"close", "twelve", "--completed"}, "not an issue number"},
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

// A reopened issue is open again, with nothing left of how it was closed, and
// can be closed as completed again.
func TestIssueCloseCompletedAfterReopen(t *testing.T) {
	startIssueServer(t, http.StatusOK, "application/json", issueEligibleJSON)
	output, err := runIssue(t, "reopen", "12", "--reason", "the redirect broke")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if want := "#12: reopened\n  open, 2/2 verified\n"; output != want {
		t.Errorf("reopen output = %q, want %q", output, want)
	}

	fake := startIssueCloseServer(t, issueAnswer{http.StatusOK, issueEligibleJSON}, issueAnswer{http.StatusOK, issueCompletedJSON})
	if _, err := runIssue(t, "close", "12", "--completed"); err != nil {
		t.Fatalf("closing a reopened issue: %v", err)
	}
	if got := len(fake.received()); got != 2 {
		t.Errorf("want a read and a close, got %d requests", got)
	}
}

func TestIssueListSaysHowAnIssueClosed(t *testing.T) {
	startIssueServer(t, http.StatusOK, "application/json", `{"issues": [
		{"number": 1, "title": "One", "state": "closed", "close_reason": "completed"},
		{"number": 2, "title": "Two", "state": "closed", "close_reason": "not_planned"},
		{"number": 3, "title": "Three", "state": "closed", "close_reason": "evidence"},
		{"number": 4, "title": "Four", "state": "open"}]}`)
	output, err := runIssue(t, "list", "--state", "all")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	issueMustContain(t, output,
		"#1  closed (completed)     no criteria  One\n",
		"#2  closed (not planned)   no criteria  Two\n",
		"#3  closed (criteria met)  no criteria  Three\n",
		"#4  open                   no criteria  Four\n")
}

// issueExitChildEnv marks the re-run of this test binary that acts as kai.
const issueExitChildEnv = "KAI_TEST_ISSUE_EXIT_ARGS"

// TestIssueCloseExitCodes runs the real main in a child process: 0 when the
// issue closed as completed, 1 with the reason on standard error when not.
func TestIssueCloseExitCodes(t *testing.T) {
	if childArgs := os.Getenv(issueExitChildEnv); childArgs != "" {
		os.Args = append([]string{"kai"}, strings.Split(childArgs, "\n")...)
		main()
		os.Exit(0)
	}
	oldServer := `{"number": 12, "title": "T", "state": "open"}`
	cases := []struct {
		name          string
		read, closing issueAnswer
		args          []string
		wantCode      int
		wantStdout    string
		wantInStderr  string
	}{
		{"completed", issueAnswer{http.StatusOK, issueEligibleJSON}, issueAnswer{http.StatusOK, issueCompletedJSON},
			[]string{"--completed"}, 0, "#12: closed as completed", ""},
		{"not planned", issueAnswer{http.StatusOK, issueEligibleJSON}, issueAnswer{http.StatusOK, issueNotPlannedJSON},
			[]string{"--reason", "superseded"}, 0, "#12: closed as not planned", ""},
		{"old server", issueAnswer{http.StatusOK, oldServer}, issueAnswer{http.StatusOK, issueNotPlannedJSON},
			[]string{"--completed"}, 1, "", "nothing was changed"},
		{"not a writer", issueAnswer{http.StatusOK, issueEligibleJSON}, issueAnswer{http.StatusForbidden, `{"error": "only someone with write access closes an issue"}`},
			[]string{"--completed"}, 1, "", "only someone with write access closes an issue"},
		{"both outcomes", issueAnswer{http.StatusOK, issueEligibleJSON}, issueAnswer{http.StatusOK, issueCompletedJSON},
			[]string{"--completed", "--reason", "superseded"}, 1, "", "not both"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			startIssueCloseServer(t, tc.read, tc.closing)
			childArgs := append([]string{"issue", "close", "12", "--repo", "acme/api"}, tc.args...)
			child := exec.Command(os.Args[0], "-test.run=^TestIssueCloseExitCodes$")
			child.Dir = t.TempDir()
			child.Env = append(os.Environ(), issueExitChildEnv+"="+strings.Join(childArgs, "\n"))
			var stdout, stderr bytes.Buffer
			child.Stdout, child.Stderr = &stdout, &stderr
			runErr := child.Run()
			var exitErr *exec.ExitError
			if runErr != nil && !errors.As(runErr, &exitErr) {
				t.Fatalf("running kai: %v", runErr)
			}
			if code := child.ProcessState.ExitCode(); code != tc.wantCode {
				t.Errorf("exit code = %d, want %d\nstdout: %s\nstderr: %s", code, tc.wantCode, stdout.String(), stderr.String())
			}
			if tc.wantStdout == "" && stdout.Len() != 0 {
				t.Errorf("a failed close should print nothing to stdout, got %q", stdout.String())
			}
			issueMustContain(t, stdout.String(), tc.wantStdout)
			issueMustContain(t, stderr.String(), tc.wantInStderr)
		})
	}
}
