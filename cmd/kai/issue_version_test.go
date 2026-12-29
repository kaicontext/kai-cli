package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kaicontext/kai-engine/remote"
)

const (
	issueSeenVersion  = "85129bb0b36074c18d80d292dd8e668b"
	issueNewerVersion = "507a257c777362c8d90820377624edce"
)

// issueVersionServer is a control plane with one issue and one criterion, c1.
// It keeps every request, and counts the changes it made.
type issueVersionServer struct {
	version  string // what c1 is now
	knows    bool   // whether it knows versions; one that does not looks up the whole key
	requests []string
	changes  int
}

func (server *issueVersionServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	server.requests = append(server.requests, r.Method+" "+r.URL.Path)
	body, _ := io.ReadAll(r.Body) // only looked at when the request is a change
	refuse := func(status int, message string) {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error": %q}`, message) // a failed write shows up as the test's own failure
	}
	if rest, isCriterion := strings.CutPrefix(r.URL.Path, "/api/v1/orgs/acme/repos/api/issues/12/criteria/"); isCriterion {
		name, _, _ := strings.Cut(rest, "/")
		key, version, versioned := strings.Cut(name, ".")
		switch {
		case !server.knows && name != "c1", key != "c1":
			refuse(http.StatusNotFound, "no such criterion")
			return
		case versioned && version != server.version:
			refuse(http.StatusConflict, "c1 has changed since you opened it. Look at it again, then try once more.")
			return
		case strings.Contains(string(body), "version"):
			refuse(http.StatusBadRequest, "the version belongs in the path")
			return
		}
		server.changes++
	}
	shown := ""
	if server.knows {
		shown = fmt.Sprintf(`"version": %q, `, server.version)
	}
	_, _ = fmt.Fprintf(w, `{"number": 12, "title": "T", "state": "open", "criteria": [{"key": "c1", %s"text": "Legal signed off", "kind": "human", "status": "accepted", "verdict": "unchecked"}]}`, shown) // as above
}

func startIssueVersionServer(t *testing.T, server *issueVersionServer) *issueVersionServer {
	t.Helper()
	listener := httptest.NewServer(server)
	t.Cleanup(listener.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KAI_SERVER", listener.URL)
	if err := remote.SaveCredentials(&remote.Credentials{AccessToken: "tok", ServerURL: listener.URL, ExpiresAt: time.Now().Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	return server
}

// issueCriterionCommands is every command that changes one criterion, with the
// request it makes of the criterion named ref.
var issueCriterionCommands = map[string]struct {
	args   func(ref string) []string
	method string
	action string
}{
	"edit":    {func(ref string) []string { return []string{"criteria", "edit", "12", ref, "--text", "Other words"} }, http.MethodPatch, ""},
	"rm":      {func(ref string) []string { return []string{"criteria", "rm", "12", ref} }, http.MethodDelete, ""},
	"accept":  {func(ref string) []string { return []string{"criteria", "accept", "12", ref} }, http.MethodPost, "/accept"},
	"waive":   {func(ref string) []string { return []string{"waive", "12", ref, "--reason", "out of scope"} }, http.MethodPost, "/waive"},
	"unwaive": {func(ref string) []string { return []string{"unwaive", "12", ref} }, http.MethodPost, "/unwaive"},
	"met":     {func(ref string) []string { return []string{"met", "12", ref} }, http.MethodPost, "/evidence"},
	"unmet":   {func(ref string) []string { return []string{"unmet", "12", ref, "--note", "no"} }, http.MethodPost, "/evidence"},
}

func TestIssueCriterionCommandsActOnTheVersionTheyAreGiven(t *testing.T) {
	const seen = "c1." + issueSeenVersion
	cases := map[string]struct {
		server  issueVersionServer
		ref     string
		changes int
		says    []string // of the error, or of the output when it goes through
	}{
		"as shown":           {issueVersionServer{version: issueSeenVersion, knows: true}, seen, 1, []string{"#12: criterion c1 ", "as shown: c1." + issueSeenVersion}},
		"changed since":      {issueVersionServer{version: issueNewerVersion, knows: true}, seen, 0, []string{"nothing was changed", "c1 has changed since you opened it", "kai issue show 12"}},
		"an older server":    {issueVersionServer{version: issueSeenVersion}, seen, 0, []string{"nothing was changed", "no such criterion", "cannot check versions", "kai issue show 12"}},
		"the key alone":      {issueVersionServer{version: issueNewerVersion, knows: true}, "c1", 1, []string{"#12: criterion c1 "}},
		"the key alone, old": {issueVersionServer{version: issueSeenVersion}, "c1", 1, []string{"#12: criterion c1 "}},
	}
	for command, want := range issueCriterionCommands {
		for name, tc := range cases {
			for _, asJSON := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/json=%t", command, name, asJSON), func(t *testing.T) {
					state := tc.server
					server := startIssueVersionServer(t, &state)
					args := want.args(tc.ref)
					if asJSON {
						args = append(args, "--json")
					}
					output, err := runIssue(t, args...)
					// One request and no other: nothing is looked up first, and a
					// refused command is not tried again in another form.
					request := want.method + " /api/v1/orgs/acme/repos/api/issues/12/criteria/" + tc.ref + want.action
					if len(server.requests) != 1 || server.requests[0] != request {
						t.Errorf("requests = %q, want only %q", server.requests, request)
					}
					if server.changes != tc.changes {
						t.Errorf("%d changes made, want %d", server.changes, tc.changes)
					}
					if tc.changes == 0 {
						if err == nil || output != "" {
							t.Fatalf("a refused command must fail and print nothing: err = %v, output:\n%s", err, output)
						}
						issueMustContain(t, err.Error(), tc.says...)
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if asJSON {
						if !json.Valid([]byte(output)) {
							t.Errorf("not JSON:\n%s", output)
						}
						return
					}
					issueMustContain(t, output, tc.says...)
				})
			}
		}
	}
}

// What kai issue show printed is what a later command sends, whatever has
// happened in between.
func TestIssueShowPrintsTheVersionACommandTakes(t *testing.T) {
	server := startIssueVersionServer(t, &issueVersionServer{version: issueSeenVersion, knows: true})
	output, err := runIssue(t, "show", "12")
	if err != nil {
		t.Fatal(err)
	}
	_, shown, found := strings.Cut(output, "as shown: ")
	if !found {
		t.Fatalf("no version:\n%s", output)
	}
	ref, _, _ := strings.Cut(shown, "\n")

	server.version = issueNewerVersion // somebody else changes it
	if _, err := runIssue(t, "waive", "12", ref, "--reason", "why"); err == nil || server.changes != 0 {
		t.Fatalf("err = %v with %d changes, want a refusal", err, server.changes)
	}
	server.version = issueSeenVersion
	if _, err := runIssue(t, "waive", "12", ref, "--reason", "why"); err != nil || server.changes != 1 {
		t.Fatalf("err = %v with %d changes, want it done", err, server.changes)
	}
}

func TestIssueShowFromAServerWithoutVersions(t *testing.T) {
	startIssueVersionServer(t, &issueVersionServer{version: issueSeenVersion})
	output, err := runIssue(t, "show", "12")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output, "as shown") {
		t.Errorf("a version nobody gave:\n%s", output)
	}
}

func TestIssueCriterionRef(t *testing.T) {
	for arg, want := range map[string]issueCriterionRef{
		"c1":       {key: "c1"},
		" c1 ":     {key: "c1"},
		"c1.ab12":  {key: "c1", version: "ab12"},
		"c1.a.b":   {key: "c1", version: "a.b"}, // opaque: the server says whether it is one
		"c1.a/b ?": {key: "c1", version: "a/b ?"},
	} {
		if got, err := parseIssueCriterionRef(arg); err != nil || got != want {
			t.Errorf("%q = %+v, %v; want %+v", arg, got, err, want)
		}
	}
	server := startIssueVersionServer(t, &issueVersionServer{version: issueSeenVersion, knows: true})
	for _, bad := range []string{"", " ", ".", "..", "c1.", "." + issueSeenVersion} {
		for command, tc := range issueCriterionCommands {
			if _, err := runIssue(t, tc.args(bad)...); err == nil || !strings.Contains(err.Error(), "is not a criterion") {
				t.Errorf("%s %q: error = %v", command, bad, err)
			}
		}
	}
	if len(server.requests) != 0 {
		t.Errorf("requests = %q, want none", server.requests)
	}
}

// Only a refusal that says so is told as "nothing was changed".
func TestIssueVersionRefusalClaimsNoMoreThanTheServer(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError, http.StatusBadGateway} {
		startIssueServer(t, status, "application/json", `{"error": "it said this"}`)
		_, err := runIssue(t, "unwaive", "12", "c1."+issueSeenVersion)
		if err == nil || err.Error() != "it said this" {
			t.Errorf("%d: error = %v", status, err)
		}
	}
}
