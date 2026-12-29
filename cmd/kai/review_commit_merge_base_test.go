package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kaicontext/kai-engine/kaipath"
	"github.com/mark3labs/mcp-go/mcp"
)

// rcMergeFixture makes a captured repository whose HEAD merges a branch of
// three files, one of them in conflict, and changes into it. git shows only
// the conflicted one when asked for the merge on its own.
func rcMergeFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitInitMain(t, dir)
	write("calc/calc.go", "package calc\n\nfunc Add(a, b int) int { return a + b }\n")
	gitCommitFixture(t, dir, "Add")
	gitIn(t, dir, "checkout", "-q", "-b", "side")
	write("calc/calc.go", "package calc\n\nfunc Add(a, b int) int { return b + a }\n")
	write("calc/double.go", "package calc\n\nfunc Double(a int) int { return Add(a, a) }\n")
	write("calc/triple.go", "package calc\n\nfunc Triple(a int) int { return Add(a, Double(a)) }\n")
	gitCommitFixture(t, dir, "Add Double and Triple")
	gitIn(t, dir, "checkout", "-q", "main")
	write("calc/calc.go", "package calc\n\nfunc Add(x, y int) int { return x + y }\n")
	gitCommitFixture(t, dir, "Rename")
	// gitIn fails the test on a conflict, so this one runs on its own. git
	// also refuses to start a merge, with no identity for one, and that must
	// not pass for a conflict.
	merge := exec.Command("git", "-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "merge", "-q", "side")
	out, mergeErr := merge.CombinedOutput()
	if conflicted := gitIn(t, dir, "diff", "--name-only", "--diff-filter=U"); conflicted != "calc/calc.go" {
		t.Fatalf("conflicted files = %q, want calc/calc.go; git merge: %v\n%s", conflicted, mergeErr, out)
	}
	write("calc/calc.go", "package calc\n\nfunc Add(x, y int) int { return y + x }\n")
	gitCommitFixture(t, dir, "Merge side")
	if parents := strings.Fields(gitIn(t, dir, "show", "-s", "--format=%P", "HEAD")); len(parents) != 2 {
		t.Fatalf("HEAD has %d parents, want a merge of 2", len(parents))
	}

	t.Chdir(dir)
	t.Setenv("KAI_NO_AUTOSYNC", "1")
	if err := runCapture(nil, nil); err != nil {
		t.Fatalf("capture: %v", err)
	}
	return dir
}

func gitCommitFixture(t *testing.T, dir, message string) {
	t.Helper()
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", message)
}

// rcSetReviewFlags sets the command's flags for one test and puts every one
// back, with the state a review leaves behind.
func rcSetReviewFlags(t *testing.T, base string, deep, local, estimate bool) {
	t.Helper()
	oldBase, oldDeep, oldLocal, oldEstimate, oldFormat := reviewCommitBase, reviewCommitDeep, reviewCommitLocal, reviewCommitEstimate, reviewCommitFormat
	oldKaiDir, oldProfile, oldActive, oldRun := kaiDir, rcActiveProfile, rcLocalActive, rcLocalRun
	t.Cleanup(func() {
		reviewCommitBase, reviewCommitDeep, reviewCommitLocal, reviewCommitEstimate, reviewCommitFormat = oldBase, oldDeep, oldLocal, oldEstimate, oldFormat
		kaiDir, rcActiveProfile, rcLocalActive, rcLocalRun = oldKaiDir, oldProfile, oldActive, oldRun
		reviewCommitCmd.SetOut(nil)
	})
	reviewCommitBase, reviewCommitDeep, reviewCommitLocal, reviewCommitEstimate, reviewCommitFormat = base, deep, local, estimate, "json"
}

// rcSuggestedBase is the base a refusal tells the reader to pass.
func rcSuggestedBase(t *testing.T, refusal string) string {
	t.Helper()
	_, after, _ := strings.Cut(refusal, `--base "`)
	base, _, found := strings.Cut(after, `"`)
	if !found {
		t.Fatalf("no quoted base in %q", refusal)
	}
	return base
}

// A merge named without a base is refused, whatever kind of review it is,
// before any model is called.
func TestReviewOfAMergeNeedsABase(t *testing.T) {
	for _, tc := range []struct {
		name            string
		base            string
		deep            bool
		local, estimate bool
	}{
		{name: "grounded", deep: true},
		{name: "fast"},
		{name: "blank base", base: " ", deep: true},
		{name: "on the user's own key", local: true, estimate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newRcFakeModelServer(t, rcFakeScenario{Main: "review"})
			fake.root = rcMergeFixture(t)
			rcFakeReviewEnv(t, fake, "z-ai/glm-5.2", nil)
			rcSetReviewFlags(t, tc.base, tc.deep, tc.local, tc.estimate)
			var stdout bytes.Buffer
			reviewCommitCmd.SetOut(&stdout)

			err := runReviewCommit(reviewCommitCmd, []string{"HEAD"})
			want := `--base "` + rcShort(gitIn(t, fake.root, "rev-parse", "HEAD")) + `^1"`
			if err == nil || !strings.Contains(err.Error(), "is a merge commit") || !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want a refusal that suggests %q", err, want)
			}
			if calls := fake.Calls(); len(calls) != 0 {
				t.Errorf("%d model calls were made", len(calls))
			}
			if stdout.Len() != 0 {
				t.Errorf("a review was written: %s", stdout.String())
			}
		})
	}
}

// The base the refusal suggests gives the reviewer every file the merge
// brought in.
func TestReviewOfAMergeWithTheSuggestedBase(t *testing.T) {
	fake := newRcFakeModelServer(t, rcFakeScenario{Main: "prose", Sweep: "none"})
	fake.root = rcMergeFixture(t)
	rcFakeReviewEnv(t, fake, "z-ai/glm-5.2", nil)

	refusal := rcCheckMergeBase("HEAD", "")
	if refusal == nil {
		t.Fatal("the merge was not refused without a base")
	}
	suggested := rcSuggestedBase(t, refusal.Error())
	alone, _, _ := rcCommitDiff("", "HEAD", maxReviewCommitDiffBytes)
	if strings.Contains(alone, "Double") {
		t.Fatalf("git shows the whole merge without a base, so this test proves nothing:\n%s", alone)
	}

	rcSetReviewFlags(t, suggested, true, false, false)
	var stdout bytes.Buffer
	reviewCommitCmd.SetOut(&stdout)
	if err := runReviewCommit(reviewCommitCmd, []string{"HEAD"}); err != nil {
		t.Fatal(err)
	}
	var bundle struct {
		Diff struct {
			Files []struct {
				Path string `json:"path"`
			} `json:"files"`
		} `json:"diff"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, file := range bundle.Diff.Files {
		paths = append(paths, file.Path)
	}
	slices.Sort(paths)
	if want := []string{"calc/calc.go", "calc/double.go", "calc/triple.go"}; !slices.Equal(paths, want) {
		t.Errorf("reviewed %q, want %q", paths, want)
	}
	prompted := slices.ContainsFunc(fake.Calls(), func(call rcFakeCall) bool {
		return strings.Contains(call.Prompt, "+func Double(") && strings.Contains(call.Prompt, "+func Triple(")
	})
	if !prompted {
		t.Error("no model was given the files that merged cleanly")
	}
}

// A local review that names no commit picks its own base, so a merge at HEAD
// doesn't stop it.
func TestLocalReviewOfAMergedBranchIsNotRefused(t *testing.T) {
	fake := newRcFakeModelServer(t, rcFakeScenario{Main: "review"})
	fake.root = rcMergeFixture(t)
	rcFakeReviewEnv(t, fake, "z-ai/glm-5.2", nil)
	gitIn(t, fake.root, "update-ref", "refs/remotes/origin/main", "HEAD^1")
	rcSetReviewFlags(t, "", false, true, true)
	var stdout bytes.Buffer
	reviewCommitCmd.SetOut(&stdout)

	if err := runReviewCommit(reviewCommitCmd, nil); err != nil {
		t.Fatal(err)
	}
	if reviewCommitBase != "origin/main" || stdout.Len() == 0 {
		t.Errorf("base = %q, estimate = %q", reviewCommitBase, stdout.String())
	}
}

func TestCheckMergeBase(t *testing.T) {
	dir := rcMergeFixture(t)
	gitIn(t, dir, "tag", "-a", "-m", "release", "v1")
	gitIn(t, dir, "checkout", "-q", "-b", "clean", "HEAD^1")
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "other work")
	gitIn(t, dir, "merge", "-q", "--no-edit", "-X", "ours", "side")
	for _, tc := range []struct {
		name, ref, base string
		refused         bool
	}{
		{"conflicted merge", "main", "", true},
		{"merge without conflicts", "clean", "", true},
		{"annotated tag of a merge", "v1", "", true},
		{"merge with a base", "main", "main^1", false},
		{"ordinary commit", "side", "", false},
		{"ordinary commit with a base", "side", "side~1", false},
		{"first commit", "side~1", "", false},
		{"no such commit", "nothing-here", "", false}, // reported when the review reads it
	} {
		if err := rcCheckMergeBase(tc.ref, tc.base); (err != nil) != tc.refused {
			t.Errorf("%s: %v, want refused %v", tc.name, err, tc.refused)
		}
	}
}

// rcMergeChildEnv holds the arguments a child process runs kai with.
const rcMergeChildEnv = "KAI_TEST_MERGE_REVIEW_ARGS"

// An assistant that names a merge gets the refusal once, on one line, from the
// real command; the base it suggests then works as the tool's base argument.
// No key is set and nothing is confirmed, so no model can be called.
func TestMCPReviewOfAMergeCommit(t *testing.T) {
	if joined := os.Getenv(rcMergeChildEnv); joined != "" {
		os.Args = append([]string{"kai"}, strings.Split(joined, "\n")...)
		main()
		return
	}
	dir := rcMergeFixture(t)
	for _, backend := range rcLocalBackends {
		t.Setenv(backend.keyEnv, "")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	// Checked just now, so the child doesn't ask GitHub for a newer release.
	checked, err := json.Marshal(updateCheck{CheckedAt: time.Now().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	checkFile := kaipath.UserPath(home, "update-check.json")
	if err := os.MkdirAll(filepath.Dir(checkFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(checkFile, checked, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KAI_TELEMETRY", "0")
	t.Setenv("KAI_NO_UPDATE_NOTICE", "1")
	asKai := func(ctx context.Context, flags []string) (string, string, error) {
		args := append([]string{"review-commit", "--local", "--format", "json"}, flags...)
		child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMCPReviewOfAMergeCommit$")
		child.Dir = dir
		child.Env = append(os.Environ(), rcMergeChildEnv+"="+strings.Join(args, "\n"))
		var stdout, stderr bytes.Buffer
		child.Stdout, child.Stderr = &stdout, &stderr
		err := child.Run()
		return strings.TrimSuffix(stdout.String(), "PASS\n"), stderr.String(), err // PASS is the test binary's own
	}
	review := func(args map[string]any) (string, bool) {
		result, err := mcpReviewHandler(asKai)(context.Background(), mcpCall(args))
		if err != nil {
			t.Fatal(err)
		}
		text, ok := result.Content[0].(mcp.TextContent)
		if !ok {
			t.Fatalf("content = %+v", result.Content)
		}
		return text.Text, result.IsError
	}

	merge := gitIn(t, dir, "rev-parse", "HEAD")
	var suggested string
	for _, depth := range []string{"fast", "deep"} {
		text, isErr := review(map[string]any{"commit": merge, "depth": depth})
		if !isErr || strings.Count(text, "is a merge commit") != 1 || strings.Count(text, "\n") != 1 {
			t.Errorf("%s: isErr=%v, want what happened and one line that says why:\n%s", depth, isErr, text)
		}
		suggested = rcSuggestedBase(t, text)
	}
	if text, isErr := review(map[string]any{"commit": merge, "depth": "deep", "base": suggested}); isErr || !strings.Contains(text, "3 file(s)") || !strings.Contains(text, "Nothing has been run") {
		t.Errorf("with base %s: isErr=%v, want an estimate for 3 files:\n%s", suggested, isErr, text)
	}
	if text, isErr := review(map[string]any{"commit": merge + "^1", "depth": "deep"}); isErr || !strings.Contains(text, "1 file(s)") {
		t.Errorf("ordinary commit: isErr=%v, want an estimate for 1 file:\n%s", isErr, text)
	}
}

// An assistant reads the rule before it calls, and a person in the help.
func TestMergeBaseIsDocumented(t *testing.T) {
	schema, err := json.Marshal(mcpReviewTool().InputSchema.Properties)
	if err != nil {
		t.Fatal(err)
	}
	var arguments map[string]struct {
		Description string `json:"description"`
	}
	if err := json.Unmarshal(schema, &arguments); err != nil {
		t.Fatal(err)
	}
	for where, text := range map[string]string{
		"the tool's commit": arguments["commit"].Description,
		"the tool's base":   arguments["base"].Description,
		"the command":       reviewCommitCmd.Long,
		"--base":            reviewCommitCmd.Flags().Lookup("base").Usage,
	} {
		if !strings.Contains(text, "merge") {
			t.Errorf("%s doesn't say what a merge needs: %q", where, text)
		}
	}
}
