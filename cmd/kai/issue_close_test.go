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
		"links": [], "events": [], "completion": {"allowed": true, "total": 2, "met": 2, "accepts_note": true}}`
	issueCompletedJSON = `{"number": 12, "title": "Publish the pricing page", "state": "closed", "close_reason": "completed", "closed_at": 1700000400,
		"criteria": [{"id": "cr1", "key": "c1", "text": "Published", "kind": "human", "status": "accepted", "verdict": "verified"},
		             {"id": "cr2", "key": "c2", "text": "Translated", "kind": "human", "status": "accepted", "verdict": "waived", "waived": true}],
		"links": [], "events": [], "completion": {"allowed": false, "total": 2, "met": 2, "reason": "The issue is already closed."}}`
	issueCompletedWithNoteJSON = `{"number": 12, "title": "Publish the pricing page", "state": "closed", "close_reason": "completed",
		"criteria": [{"id": "cr1", "key": "c1", "status": "accepted", "verdict": "verified"}, {"id": "cr2", "key": "c2", "status": "accepted", "verdict": "waived"}],
		"events": [{"seq": 1, "kind": "closed", "actor": "alice", "data": {"reason": "completed", "note": "Published in marketing-site"}}]}`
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
	signInToIssueServer(t, server.URL)
	return fake
}

func signInToIssueServer(t *testing.T, serverURL string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KAI_SERVER", serverURL)
	credentials := &remote.Credentials{AccessToken: "tok", ServerURL: serverURL, ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err := remote.SaveCredentials(credentials); err != nil {
		t.Fatal(err)
	}
}

func TestIssueCloseCompletedSendsTheExactRequest(t *testing.T) {
	cases := []struct {
		name, body string
		args       []string
	}{
		{"no note", `{"outcome":"completed"}`, nil},
		{"blank note", `{"outcome":"completed"}`, []string{"--note", "  "}},
		{"note", `{"outcome":"completed","note":"Published in marketing-site"}`, []string{"--note", " Published in marketing-site "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := startIssueCloseServer(t, issueAnswer{http.StatusOK, issueEligibleJSON}, issueAnswer{http.StatusOK, issueCompletedWithNoteJSON})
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
		{"closed on evidence", `{"number": 12, "state": "closed", "close_reason": "evidence"}`, "recorded #12 as closed (criteria met), not completed"},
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
				offersReopen := err != nil && strings.Contains(err.Error(), "kai issue reopen")
				if wantReopen := tc.answer == issueNotPlannedJSON; offersReopen != wantReopen {
					t.Errorf("%v: offers reopen = %v, want %v: %v", extra, offersReopen, wantReopen, err)
				}
			}
		})
	}
}

// issueServerVersion is a kai-server as far as closing by hand goes.
type issueServerVersion int

const (
	issueServerLegacy     issueServerVersion = iota // before kai-server#909: a close is not planned and needs a reason
	issueServerCompletes                            // kai-server#909: takes an outcome, ignores "note"
	issueServerTakesNotes                           // also takes "note", and says so
)

// mixedIssueServer is one eligible issue behind two server versions, as during
// a rollout or a rollback: one answers the read and the other the close. The
// close follows that version's own rules for the body it is sent.
type mixedIssueServer struct {
	mu                 sync.Mutex
	reads, closes      issueServerVersion
	state, closeReason string
	note               string
	closeBodies        []string
}

func (mixed *mixedIssueServer) issueJSON(version issueServerVersion) string {
	issue := map[string]any{"number": 12, "title": "T", "state": mixed.state, "close_reason": mixed.closeReason}
	if mixed.state == "closed" {
		issue["events"] = []any{map[string]any{"kind": "closed", "data": map[string]string{"reason": mixed.closeReason, "note": mixed.note}}}
	}
	if version >= issueServerCompletes {
		completion := map[string]any{"allowed": mixed.state == "open"}
		if version >= issueServerTakesNotes {
			completion["accepts_note"] = true
		}
		issue["completion"] = completion
	}
	encoded, _ := json.Marshal(issue) // maps of plain values always encode
	return string(encoded)
}

func (mixed *mixedIssueServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mixed.mu.Lock()
	defer mixed.mu.Unlock()
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, mixed.issueJSON(mixed.reads)) // a failed write shows up as the test's own failure
		return
	}
	raw, _ := io.ReadAll(r.Body) // a short body fails to decode below
	mixed.closeBodies = append(mixed.closeBodies, string(raw))
	var input struct{ Outcome, Reason, Note string }
	if err := json.Unmarshal(raw, &input); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if mixed.closes >= issueServerCompletes && input.Outcome == "completed" {
		mixed.state, mixed.closeReason, mixed.note = "closed", "completed", input.Reason
		if mixed.closes >= issueServerTakesNotes && input.Note != "" {
			mixed.note = input.Note
		}
	} else if strings.TrimSpace(input.Reason) == "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error": "closing an issue as not planned needs a reason"}`) // as above
		return
	} else {
		mixed.state, mixed.closeReason = "closed", "not_planned"
	}
	_, _ = io.WriteString(w, mixed.issueJSON(mixed.closes)) // as above
}

// Whichever versions answer the read and the close, a completed close never
// closes the issue as not planned, and a note is never dropped in silence.
func TestIssueCloseCompletedAcrossServerVersions(t *testing.T) {
	names := map[issueServerVersion]string{issueServerLegacy: "legacy", issueServerCompletes: "completes", issueServerTakesNotes: "takes notes"}
	const unsupported = "cannot close an issue as completed yet; nothing was changed"
	cases := []struct {
		reads, closes issueServerVersion
		note          string
		wantState     string
		wantInError   string
	}{
		{issueServerTakesNotes, issueServerLegacy, "Published", "open", unsupported},
		{issueServerTakesNotes, issueServerLegacy, "", "open", unsupported},
		{issueServerCompletes, issueServerLegacy, "Published", "open", "cannot record a note with a completed close yet; nothing was changed"},
		{issueServerCompletes, issueServerLegacy, "", "open", unsupported},
		{issueServerLegacy, issueServerTakesNotes, "Published", "open", unsupported},
		{issueServerCompletes, issueServerCompletes, "Published", "open", "cannot record a note with a completed close yet; nothing was changed"},
		{issueServerCompletes, issueServerCompletes, "", "closed", ""},
		{issueServerTakesNotes, issueServerCompletes, "Published", "closed", "closed as completed, but the server did not record the note"},
		{issueServerTakesNotes, issueServerCompletes, "", "closed", ""},
		{issueServerTakesNotes, issueServerTakesNotes, "Published", "closed", ""},
		{issueServerTakesNotes, issueServerTakesNotes, "", "closed", ""},
	}
	for _, tc := range cases {
		t.Run(names[tc.reads]+" then "+names[tc.closes]+" note="+tc.note, func(t *testing.T) {
			mixed := &mixedIssueServer{reads: tc.reads, closes: tc.closes, state: "open"}
			server := httptest.NewServer(mixed)
			t.Cleanup(server.Close)
			signInToIssueServer(t, server.URL)
			args := []string{"close", "12", "--completed"}
			if tc.note != "" {
				args = append(args, "--note", tc.note)
			}
			output, err := runIssue(t, args...)
			if tc.wantInError == "" && err != nil {
				t.Errorf("close --completed: %v", err)
			}
			if tc.wantInError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantInError) || output != "") {
				t.Errorf("error = %v, output = %q, want an error containing %q and no output", err, output, tc.wantInError)
			}
			mixed.mu.Lock()
			defer mixed.mu.Unlock()
			if mixed.state != tc.wantState || mixed.closeReason == "not_planned" {
				t.Errorf("issue is %s (%s), want %s and never not_planned", mixed.state, mixed.closeReason, tc.wantState)
			}
			for _, body := range mixed.closeBodies {
				if strings.Contains(body, `"reason"`) {
					t.Errorf("a completed close carried a reason: %s", body)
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

// One issue is closed, reopened and closed again on a server that keeps its
// state: closed it refuses completion, reopened it is open with nothing left
// of how it was closed, and it can be closed as completed again.
func TestIssueCloseCompletedAfterReopen(t *testing.T) {
	var mu sync.Mutex
	current, closes := issueEligibleJSON, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET " + issueClosePath:
		case "POST " + issueClosePath + "/close":
			current = issueCompletedJSON
			closes++
		case "POST " + issueClosePath + "/reopen":
			current = issueEligibleJSON
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, current) // a failed write shows up as the test's own failure
	}))
	t.Cleanup(server.Close)
	signInToIssueServer(t, server.URL)

	const closedLine, openLine = "closed (completed), 2/2 verified\n", "open, 2/2 verified\n"
	steps := []struct {
		args        []string
		wantOutput  string
		wantInError string
		wantCloses  int
	}{
		{[]string{"close", "12", "--completed"}, "#12: closed as completed\n  " + closedLine, "", 1},
		{[]string{"close", "12", "--completed"}, "", "The issue is already closed.", 1},
		{[]string{"reopen", "12", "--reason", "the redirect broke"}, "#12: reopened\n  " + openLine, "", 1},
		{[]string{"close", "12", "--completed"}, "#12: closed as completed\n  " + closedLine, "", 2},
	}
	for index, step := range steps {
		output, err := runIssue(t, step.args...)
		if step.wantInError == "" && err != nil {
			t.Fatalf("step %d %v: %v", index, step.args, err)
		}
		if step.wantInError != "" && (err == nil || !strings.Contains(err.Error(), step.wantInError)) {
			t.Errorf("step %d %v: error = %v, want it to contain %q", index, step.args, err, step.wantInError)
		}
		if output != step.wantOutput {
			t.Errorf("step %d %v: output = %q, want %q", index, step.args, output, step.wantOutput)
		}
		mu.Lock()
		gotCloses := closes
		mu.Unlock()
		if gotCloses != step.wantCloses {
			t.Errorf("step %d %v: %d closes sent in all, want %d", index, step.args, gotCloses, step.wantCloses)
		}
	}
}

func TestIssueListSaysHowAnIssueClosed(t *testing.T) {
	startIssueServer(t, http.StatusOK, "application/json", `{"issues": [
		{"number": 1, "title": "One", "state": "closed", "close_reason": "completed"},
		{"number": 2, "title": "Two", "state": "closed", "close_reason": "not_planned"},
		{"number": 3, "title": "Three", "state": "closed", "close_reason": "evidence"},
		{"number": 4, "title": "Four", "state": "open"},
		{"number": 5, "title": "Five", "state": "closed", "close_reason": "new\u001b[31m"}]}`)
	output, err := runIssue(t, "list", "--state", "all")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	issueMustContain(t, output,
		"#1  closed (completed)     no criteria  One\n",
		"#2  closed (not planned)   no criteria  Two\n",
		"#3  closed (criteria met)  no criteria  Three\n",
		"#4  open                   no criteria  Four\n",
		"#5  closed (new[31m)       no criteria  Five\n")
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
