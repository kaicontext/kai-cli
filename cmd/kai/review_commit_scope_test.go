package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kaicontext/kai-engine/agent"
	"github.com/kaicontext/kai-engine/boundary"
	"github.com/kaicontext/kai-engine/projects"
)

func rcScopeWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func rcScopeLink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
}

// rcScopeGo is a Go file whose one function body names marker.
func rcScopeGo(pkg, marker string) string {
	return fmt.Sprintf("package %s\n\n// %s marks this file.\nfunc %s() string { return %q }\n", pkg, marker, marker, marker)
}

// rcScopeWorkspace is a folder holding the reviewed repository (app), two
// captured projects beside it (lib and near) and a loose file. It returns the
// workspace and leaves the test inside app.
func rcScopeWorkspace(t *testing.T) (workspace, app string) {
	t.Helper()
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, sibling := range []string{"lib", "near"} {
		dir := filepath.Join(workspace, sibling)
		rcScopeWrite(t, filepath.Join(dir, sibling+".go"), rcScopeGo(sibling, "Marker"+sibling))
		initGitRepo(t, dir)
		t.Chdir(dir)
		t.Setenv("KAI_NO_AUTOSYNC", "1")
		if err := runCapture(nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	rcScopeWrite(t, filepath.Join(workspace, "loose.go"), rcScopeGo("loose", "Markerloose"))
	app = filepath.Join(workspace, "app")
	rcFakeRepoIn(t, app, func() {
		rcScopeWrite(t, filepath.Join(app, "own/own.go"), rcScopeGo("own", "Markerown"))
		rcScopeLink(t, "../own/own.go", filepath.Join(app, "links/inside.go"))
		rcScopeLink(t, "../../loose.go", filepath.Join(app, "links/outside.go"))
		rcScopeLink(t, "../../near", filepath.Join(app, "links/near"))
	})
	return workspace, app
}

// rcScopeReview reviews the repository the test is in with finders that make
// calls, and returns every request sent to a model.
func rcScopeReview(t *testing.T, app string, profile map[string]string, calls ...rcFakeToolCall) (*rcFakeModelServer, string) {
	t.Helper()
	// The two changed files last, so the fact-check can confirm the bugs in them.
	for _, changed := range []string{rcFakeBugFile, "calc/total.go"} {
		calls = append(calls, rcScopeView(filepath.Join(app, changed)))
	}
	fake := newRcFakeModelServer(t, rcFakeScenario{MainCalls: calls})
	fake.root = app
	rcFakeReviewEnv(t, fake, "z-ai/glm-5.2", profile)
	raw, err := rcFakeRunReview(t)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	var bundle rcFakeBundle
	if err := json.Unmarshal([]byte(raw), &bundle); err != nil {
		t.Fatal(err)
	}
	if bundle.Incomplete || len(bundle.Intent.Risks) == 0 {
		t.Errorf("the review did not go on to report a bug: %+v", bundle)
	}
	return fake, strings.Join(fake.Bodies(), "\n")
}

func rcScopeView(path string) rcFakeToolCall {
	return rcFakeToolCall{Name: "kai_view", Args: fmt.Sprintf(`{"file_path":%q}`, path)}
}

// rcScopeExpect checks which marked files reached a model.
func rcScopeExpect(t *testing.T, sent string, want map[string]bool) {
	t.Helper()
	for marker, reached := range want {
		if got := strings.Contains(sent, marker+" marks this file"); got != reached {
			t.Errorf("%s reached a model = %v, want %v", marker, got, reached)
		}
	}
}

// Every finder reads the repository and the project the user listed beside it,
// and nothing else, however the path is spelled.
func TestDeepReviewReadsTheRepositoryAndListedProjects(t *testing.T) {
	workspace, app := rcScopeWorkspace(t)
	rcScopeWrite(t, filepath.Join(workspace, projects.ProjectsFileName), "projects:\n  - path: app\n  - path: lib\n")
	profile := map[string]string{rcStageMain: "main/model", rcStageFinder2: "second/model"}
	for i, stage := range rcSpecialistStages {
		profile[stage] = fmt.Sprintf("specialist/model-%d", i)
	}
	calls := []rcFakeToolCall{
		rcScopeView(filepath.Join(app, "links/inside.go")),
		rcScopeView(filepath.Join(workspace, "lib/lib.go")),
		rcScopeView(filepath.Join(app, "links/outside.go")),
		rcScopeView(filepath.Join(app, "links/near/near.go")),
		rcScopeView(filepath.Join(workspace, "near/near.go")),
		rcScopeView(filepath.Join(workspace, "loose.go")),
		{Name: "kai_grep", Args: `{"query":"marks this file"}`},
	}
	fake, sent := rcScopeReview(t, app, profile, calls...)
	rcScopeExpect(t, sent, map[string]bool{"Markerown": true, "Markerlib": true, "Markernear": false, "Markerloose": false})

	finders := map[string]bool{}
	for _, call := range fake.Calls() {
		if call.Step == rcFakeAgent {
			finders[call.Model] = true
		}
	}
	if len(finders) != len(profile) {
		t.Errorf("finders that ran = %v, want all %d", finders, len(profile))
	}
}

// A project only the repository's own list names is not read, and its graph is
// not opened: lib's is damaged here, which would stop the review.
func TestDeepReviewLeavesOutTheRepositorysOwnList(t *testing.T) {
	workspace, app := rcScopeWorkspace(t)
	rcScopeWrite(t, filepath.Join(app, projects.ProjectsFileName), "projects:\n  - path: .\n  - path: ../lib\n")
	rcScopeWrite(t, filepath.Join(workspace, "lib/.kai/db.sqlite"), "not a database")
	_, sent := rcScopeReview(t, app, nil,
		rcScopeView(filepath.Join(app, "own/own.go")),
		rcScopeView(filepath.Join(workspace, "lib/lib.go")),
		rcScopeView("../lib/lib.go"))
	rcScopeExpect(t, sent, map[string]bool{"Markerown": true, "Markerlib": false})
}

// The shell's spelling of the folder does not matter: a repository reached
// through a link is still the repository.
func TestDeepReviewRunsFromALinkedFolder(t *testing.T) {
	workspace, app := rcScopeWorkspace(t)
	alias := filepath.Join(workspace, "alias")
	rcScopeLink(t, app, alias)
	t.Chdir(alias)
	_, sent := rcScopeReview(t, app, nil, rcScopeView("own/own.go"), rcScopeView("links/outside.go"))
	rcScopeExpect(t, sent, map[string]bool{"Markerown": true, "Markerloose": false})
}

// A package manifest that is a link out of the repository is not read on the
// review's own account either; one inside it is.
func TestDeepReviewReadsManifestsInTheRepositoryOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		linked bool
		want   bool
	}{"in the repository": {false, true}, "a link out": {true, false}} {
		t.Run(name, func(t *testing.T) {
			workspace, app := rcScopeWorkspace(t)
			manifest := filepath.Join(app, "web/package.json")
			body := `{"dependencies":{"left":"1.2.3"}}`
			if tc.linked {
				rcScopeWrite(t, filepath.Join(workspace, "outside.json"), body)
				rcScopeLink(t, "../../outside.json", manifest)
			} else {
				rcScopeWrite(t, manifest, body)
			}
			rcScopeWrite(t, filepath.Join(app, "web/app.ts"), "import { pad } from \"left\";\n\nexport const x = pad(1);\n")
			gitCommitAll(t, app, "Pad the value")

			var asked atomic.Bool
			registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "left@1.2.3") {
					asked.Store(true)
				}
				http.NotFound(w, r)
			}))
			defer registry.Close()
			oldRegistry := rcNpmCDN
			rcNpmCDN = registry.URL
			defer func() { rcNpmCDN = oldRegistry }()

			fake := newRcFakeModelServer(t, rcFakeScenario{Main: "review"})
			rcFakeReviewEnv(t, fake, "z-ai/glm-5.2", nil)
			if _, err := rcFakeRunReview(t); err != nil {
				t.Fatal(err)
			}
			if asked.Load() != tc.want {
				t.Errorf("the version in the manifest was used = %v, want %v", asked.Load(), tc.want)
			}
		})
	}
}

// A .kai folder that leads out of the repository stops the review, with a
// reason, before a model is asked anything.
func TestDeepReviewStopsWhenTheKaiFolderLeadsOutside(t *testing.T) {
	workspace, app := rcScopeWorkspace(t)
	moved := filepath.Join(workspace, "elsewhere")
	if err := os.Rename(filepath.Join(app, ".kai"), moved); err != nil {
		t.Fatal(err)
	}
	rcScopeLink(t, moved, filepath.Join(app, ".kai"))
	fake := newRcFakeModelServer(t, rcFakeScenario{})
	rcFakeReviewEnv(t, fake, "z-ai/glm-5.2", nil)
	raw, err := rcFakeRunReview(t)
	if err == nil || !strings.Contains(err.Error(), ".kai folder, leads outside the repository") {
		t.Errorf("error = %v, want one naming the .kai folder", err)
	}
	if err != nil && !strings.Contains(err.Error(), "KAI_DIR") {
		t.Errorf("error = %v, want one that says how to use a .kai folder kept elsewhere", err)
	}
	if raw != "" || len(fake.Calls()) != 0 {
		t.Errorf("the review went on: %d model calls, bundle %q", len(fake.Calls()), raw)
	}
}

// No finder is offered a browser.
func TestDeepReviewOffersNoBrowserTools(t *testing.T) {
	_, app := rcScopeWorkspace(t)
	_, sent := rcScopeReview(t, app, nil)
	for _, tool := range []string{"kai_screenshot", "kai_console", "kai_read_page", "kai_browse"} {
		if strings.Contains(sent, `"name":"`+tool) {
			t.Errorf("a finder was offered %s", tool)
		}
	}
	if !strings.Contains(sent, `"name":"kai_view"`) {
		t.Error("no finder was offered kai_view: this test is not looking at the tool list")
	}
}

// The test lane's agents read within the same folders as the review's.
func TestTestLaneReadsWithinTheReviewsFolders(t *testing.T) {
	readable, err := boundary.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer readable.Close()
	review := agent.Options{Boundary: readable}
	if got := rcTestFinderOptions(review, rcTestLaneConfig{}, nil).Boundary; got != readable {
		t.Error("the test finder lost the review's boundary")
	}
	if got := rcTestCheckOptions(review, rcTestLaneConfig{}, nil).Boundary; got != readable {
		t.Error("the test check lost the review's boundary")
	}
}

// The files the CLI opens for itself follow the same rule.
func TestReviewsOwnReadsStayInTheRepository(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "app")
	manifest := `{"dependencies":{"left":"1.2.3"}}`
	rcScopeWrite(t, filepath.Join(workspace, "outside.json"), manifest)
	rcScopeWrite(t, filepath.Join(workspace, "caller.go"), "package x\n\nfunc f() { Target() }\n")
	rcScopeWrite(t, filepath.Join(root, "ok/package.json"), manifest)
	rcScopeWrite(t, filepath.Join(root, "ok/caller.go"), "package x\n\nfunc f() { Target() }\n")
	rcScopeLink(t, "../../outside.json", filepath.Join(root, "bad/package.json"))
	rcScopeLink(t, "../../caller.go", filepath.Join(root, "bad/caller.go"))
	rcScopeLink(t, "..", filepath.Join(root, "up"))
	readable, err := boundary.New(root)
	if err != nil {
		t.Fatal(err)
	}
	defer readable.Close()

	chain := &rcGraphChain{root: root, readable: readable, text: map[string]string{}}
	for dir, want := range map[string]bool{"ok": true, "bad": false} {
		if got := rcNpmVersion(root, dir+"/a.ts", "left", readable) != ""; got != want {
			t.Errorf("%s/package.json read = %v, want %v", dir, got, want)
		}
		if got := chain.read(dir+"/caller.go") != ""; got != want {
			t.Errorf("%s/caller.go read = %v, want %v", dir, got, want)
		}
	}
	if !rcIsDir(root, "ok", readable) {
		t.Error("a folder in the repository is not recognised as one")
	}
	if rcIsDir(root, "up", readable) {
		t.Error("a folder outside the repository was confirmed to exist")
	}
}

func TestLeftOutNote(t *testing.T) {
	two := projects.New("/w", []*projects.Project{{Path: "/w/a"}, {Path: "/w/b"}})
	one := projects.New("/w", []*projects.Project{{Path: "/w/a"}})
	if note := rcLeftOutNote(two, two); note != "" {
		t.Errorf("nothing left out, but the note is %q", note)
	}
	if note := rcLeftOutNote(two, one); !strings.Contains(note, "1 other project(s) not read") {
		t.Errorf("note = %q", note)
	}
}
