package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
			want := "--base " + rcShort(gitIn(t, fake.root, "rev-parse", "HEAD")) + "^1"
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
	_, suggested, _ := strings.Cut(refusal.Error(), "  --base ")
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
