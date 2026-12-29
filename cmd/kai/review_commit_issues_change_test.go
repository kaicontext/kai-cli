package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// rcSeenChange is a change of one file that the judge is shown in full.
func rcSeenChange(diff string) rcJudgeChange {
	return rcJudgeChange{Diff: diff, Manifest: &rcJudgeManifest{BaseSHA: "bbb", HeadSHA: "aaa",
		Files: []rcJudgeFile{{Path: "calc/calc.go", Change: rcChangeModified, Status: rcShownFull}}}}
}

// rcJudgeTestRepo is a repository for the test to change, as its working
// directory, and the calls that write files and commit them.
func rcJudgeTestRepo(t *testing.T, first map[string]string) (write func(name, body string), commit func() string) {
	t.Helper()
	dir := t.TempDir()
	write = func(name, body string) {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range first {
		write(name, body)
	}
	initGitRepo(t, dir)
	t.Chdir(dir)
	commit = func() string {
		gitCommitAll(t, dir, "change")
		return rcRevParse("HEAD")
	}
	return write, commit
}

func rcNumberedLines(prefix string, count int) string {
	var lines strings.Builder
	for i := 0; i < count; i++ {
		fmt.Fprintf(&lines, "%s %d\n", prefix, i)
	}
	return lines.String()
}

// Every kind of change is listed, with how much of it the judge was shown.
func TestJudgeChangeListsEveryChangedFile(t *testing.T) {
	write, commit := rcJudgeTestRepo(t, map[string]string{
		"modified.go":   "package a\n",
		"moved.go":      rcNumberedLines("// line", 40),
		"removed.go":    "package gone\n",
		"logo.bin":      "\x00\x01old",
		"kind.go":       "package kind\n",
		"api/x.pb.go":   "package api\n",
		"go.sum":        "example.com/a v1.0.0 h1:x\n",
		"untouched.txt": "same\n",
	})
	base := rcRevParse("HEAD")
	write("modified.go", "package a\n\nvar Added = 1\n")
	write("added file é.go", "package a\n")
	write("logo.bin", "\x00\x02new")
	write("api/x.pb.go", "package api\n\nvar Generated = 1\n")
	write("go.sum", "example.com/a v1.1.0 h1:y\n")
	write("sub/moved.go", rcNumberedLines("// line", 40)+"// more\n")
	for _, gone := range []string{"moved.go", "removed.go", "kind.go"} {
		if err := os.Remove(gone); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("modified.go", "kind.go"); err != nil {
		t.Fatal(err)
	}
	// Settings of the user's own git must not change the list.
	for _, setting := range [][]string{{"diff.renames", "false"}, {"diff.noprefix", "true"}, {"core.quotePath", "true"}} {
		if out, err := exec.Command("git", "config", setting[0], setting[1]).CombinedOutput(); err != nil {
			t.Fatalf("git config: %v %s", err, out)
		}
	}
	head := commit()

	change := rcBuildJudgeChange(context.Background(), base, head, "fallback", 64<<10)
	if change.Manifest == nil {
		t.Fatalf("no file list: %s", change.Problem)
	}
	if change.Manifest.BaseSHA != base || change.Manifest.HeadSHA != head {
		t.Errorf("the list is for %s..%s, want %s..%s", change.Manifest.BaseSHA, change.Manifest.HeadSHA, base, head)
	}
	want := map[string]rcJudgeFile{
		"modified.go":     {Change: "modified", Status: "full"},
		"added file é.go": {Change: "added", Status: "full"},
		"removed.go":      {Change: "deleted", Status: "full"},
		"sub/moved.go":    {OldPath: "moved.go", Change: "renamed", Status: "full"},
		"kind.go":         {Change: "type_changed", Status: "full"},
		"logo.bin":        {Change: "modified", Status: "omitted", Reason: "binary"},
		"api/x.pb.go":     {Change: "modified", Status: "omitted", Reason: "generated"},
		"go.sum":          {Change: "modified", Status: "partial", Reason: "lockfile"},
	}
	for _, file := range change.Manifest.Files {
		expected, known := want[file.Path]
		expected.Path = file.Path
		if !known || file != expected {
			t.Errorf("listed %+v, want %+v (known %v)", file, expected, known)
		}
		delete(want, file.Path)
	}
	if len(want) != 0 {
		t.Errorf("not listed: %+v", want)
	}
	for _, shown := range []string{"+var Added = 1", "-package gone", "rename from moved.go"} {
		if !strings.Contains(change.Diff, shown) {
			t.Errorf("the diff lacks %q", shown)
		}
	}
	if strings.Contains(change.Diff, "Generated") {
		t.Error("a file listed as not shown is in the diff")
	}
}

// A file that does not fit is left out whole and the next one that fits still
// goes in. Only a file larger than the whole budget is cut, at a line.
func TestJudgeChangeOverTheLimit(t *testing.T) {
	write, commit := rcJudgeTestRepo(t, map[string]string{"README": "x\n"})
	base := rcRevParse("HEAD")
	write("a_first.go", rcNumberedLines("// first", 900))
	write("b_second.go", rcNumberedLines("// second", 900))
	write("c_small.go", "package small\n")
	head := commit()

	const budget = 20 << 10
	statuses := func(change rcJudgeChange) string {
		if change.Manifest == nil {
			t.Fatalf("no file list: %s", change.Problem)
		}
		if len(change.Diff) > budget {
			t.Errorf("the diff is %d bytes, over the %d allowed", len(change.Diff), budget)
		}
		var states []string
		for _, file := range change.Manifest.Files {
			states = append(states, strings.TrimSuffix(file.Path+":"+file.Status+":"+file.Reason, ":"))
		}
		return strings.Join(states, " ")
	}
	change := rcBuildJudgeChange(context.Background(), base, head, "", budget)
	if got, want := statuses(change), "a_first.go:full b_second.go:omitted:size c_small.go:full"; got != want {
		t.Errorf("states = %s, want %s", got, want)
	}
	if strings.Contains(change.Diff, "// second") || !strings.Contains(change.Diff, "// first 899\n") || !strings.Contains(change.Diff, "package small") {
		t.Error("the diff is not the files listed as shown")
	}

	write("a_first.go", rcNumberedLines("// first", 9000))
	change = rcBuildJudgeChange(context.Background(), base, commit(), "", budget)
	if got, want := statuses(change), "a_first.go:partial:size b_second.go:full c_small.go:full"; got != want {
		t.Errorf("states = %s, want %s", got, want)
	}
	if !strings.Contains(change.Diff, "\n... (the rest of this file's change is not shown)\ndiff --git a/b_second.go") {
		t.Error("the cut file does not end at a line with a note")
	}
}

// The change is measured from where the head left the base, as GitHub does, so
// work merged into the base since is not the pull request's.
func TestJudgeChangeStartsWhereTheBranchLeft(t *testing.T) {
	write, commit := rcJudgeTestRepo(t, map[string]string{"a.go": "package a\n"})
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("branch", "base")
	write("mine.go", "package a\n")
	head := commit()
	git("checkout", "-q", "base")
	write("theirs.go", "package theirs // unlike mine.go, so git cannot call it a rename\n")
	base := commit()
	change := rcBuildJudgeChange(context.Background(), base, head, "", 64<<10)
	if change.Manifest == nil || len(change.Manifest.Files) != 1 || change.Manifest.Files[0].Path != "mine.go" || change.Manifest.BaseSHA != base {
		t.Errorf("change = %+v (%s)", change.Manifest, change.Problem)
	}
}

func TestJudgeChangeThatCannotBeListed(t *testing.T) {
	rcJudgeTestRepo(t, map[string]string{"a.go": "package a\n"})
	head := rcRevParse("HEAD")
	for name, base := range map[string]string{"unknown base": strings.Repeat("0", 40), "no change": head, "an option": "--output=x"} {
		change := rcBuildJudgeChange(context.Background(), base, head, "the review's diff", 64<<10)
		if change.Manifest != nil || change.Problem == "" || change.Diff != "the review's diff" || change.gap() == "" {
			t.Errorf("%s: change = %+v", name, change)
		}
	}
	for _, listing := range []string{"nonsense", ":100644 100644 a b M", ":100644 100644 a b R90\x00old\x00", ":100644 100644 a b U\x00x\x00", ":100644 100644 a b M\x00\xff\x00"} {
		if entries, err := rcParseRawDiff(listing); err == nil {
			t.Errorf("%q was read as %+v", listing, entries)
		}
	}
	one := []rcRawEntry{{Path: "a", Change: rcChangeModified}}
	for _, patch := range []string{"", "stray\n", "diff --git a/a b/a\ndiff --git a/b b/b\n"} {
		if _, err := rcMatchSections(one, patch); err == nil {
			t.Errorf("patch %q was matched to one file", patch)
		}
	}
}

func TestSubmoduleIsNotSeenInFull(t *testing.T) {
	section := []string{"diff --git a/lib b/lib\n", "@@ -1 +1 @@\n", "-Subproject commit 1\n", "+Subproject commit 2\n"}
	_, files := rcPackJudgeDiff([]rcRawEntry{{Path: "lib", Change: rcChangeModified, Submodule: true}}, [][]string{section}, 1<<10)
	if files[0].Status != rcShownPartial || files[0].Reason != rcUnshownSubmodule {
		t.Errorf("submodule = %+v", files[0])
	}
}

func TestIssueJudgeBase(t *testing.T) {
	for _, tc := range [][4]string{{"job", "origin/main", "head", "job"}, {" ", "origin/main", "head", "origin/main"}, {"", "", "head", "head^"}} {
		if got := rcIssueJudgeBase(tc[0], tc[1], tc[2]); got != tc[3] {
			t.Errorf("base of %q %q = %q, want %q", tc[0], tc[1], got, tc[3])
		}
	}
}

// Both runs answer yes, but the judge missed a file: nothing is met, the judge
// is told which file, and the result names it.
func TestUnseenFileMakesEveryCriterionUnsure(t *testing.T) {
	missed := rcSeenChange("+return a + b")
	missed.Manifest.Files = append(missed.Manifest.Files, rcJudgeFile{Path: "calc/big\n.go", Change: rcChangeModified, Status: rcShownOmitted, Reason: rcUnshownSize})
	for name, change := range map[string]rcJudgeChange{
		"calc/big":        missed,
		"it is not known": {Diff: "+return a + b", Problem: "git could not list the changed files"},
	} {
		var prompt string
		report := rcJudgeIssueCriteria(context.Background(), rcParseLinkedIssues(rcTestLinkedIssues), change, rcIssueJudgeAgreeingRuns, func(_ context.Context, asked string) (string, error) {
			prompt = asked
			return rcFakeIssueJudgeAnswer, nil
		})
		for _, sent := range rcIssueEvidenceCriteria(report) {
			if sent.Result != rcEvidenceUnsure || sent.Judgments != 0 || !strings.Contains(sent.Detail, name) {
				t.Errorf("%s: sent %+v, want unsure naming what was missed", name, sent)
			}
		}
		if !strings.Contains(report.Section, name) || strings.Contains(report.Section, "- Covered:") {
			t.Errorf("section:\n%s", report.Section)
		}
		if name == "calc/big" && !strings.Contains(prompt, "CHANGED FILES NOT SHOWN IN FULL:\n- \"calc/big\\n.go\" (modified; omitted: size)\n") {
			t.Errorf("the judge is not told what it was not shown:\n%s", prompt)
		}
	}
}

// Each call is reported under an id of its own with the wording and commits it
// judged, to a server that names the wording; an older one gets the old body.
func TestJudgeRunsInTheEvidenceRequest(t *testing.T) {
	linked := rcParseLinkedIssues(`{"issues":[{"number":12,"title":"t","criteria":[
		{"key":"c1","kind":"review","text":"x","revision":"r1"},{"key":"c2","kind":"review","text":"y","revision":"r2"},{"key":"c3","kind":"human","text":"z","revision":"r3"}]}]}`)
	answers := []string{
		`{"answers":[{"issue":12,"key":"c1","answer":"yes","reason":"first","files":["calc/calc.go"]},{"issue":12,"key":"c2","answer":"yes","reason":"b","files":"not a list"}]}`,
		`{"answers":[{"issue":12,"key":"c1","answer":"no","reason":"second"}]}`,
	}
	asked := 0
	ask := func(context.Context, string) (string, error) {
		asked++
		return answers[asked-1], nil
	}
	report := rcJudgeIssueCriteria(context.Background(), linked, rcSeenChange("diff"), 2, ask)
	target := rcIssueEvidenceTarget{Repo: "kai/tally", PRNumber: 7, HeadSHA: "aaa", BaseSHA: "bbb"}
	request := rcIssueEvidenceBody(target, report)
	if len(request.JudgeRuns) != 2 || request.Manifest == nil {
		t.Fatalf("request = %+v", request)
	}
	first, second := request.JudgeRuns[0], request.JudgeRuns[1]
	for _, run := range request.JudgeRuns {
		if _, err := uuid.Parse(run.RunID); err != nil {
			t.Errorf("run id %q: %v", run.RunID, err)
		}
	}
	if first.RunID == second.RunID {
		t.Error("two calls share a run id")
	}
	first.RunID, second.RunID = "one", "two"
	got, err := json.Marshal([]any{request.Manifest, first, second})
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"base_sha":"bbb","head_sha":"aaa","files":[{"path":"calc/calc.go","change":"modified","status":"full"}]},` +
		`{"run_id":"one","base_sha":"bbb","head_sha":"aaa","answers":[` +
		`{"issue":12,"key":"c1","revision":"r1","result":"met","reason":"first","relevant_files":["calc/calc.go"]},` +
		`{"issue":12,"key":"c2","revision":"r2","result":"met","reason":"b"}]},` +
		`{"run_id":"two","base_sha":"bbb","head_sha":"aaa","answers":[` +
		`{"issue":12,"key":"c1","revision":"r1","result":"unmet","reason":"second"},` +
		`{"issue":12,"key":"c2","revision":"r2","result":"unsure","reason":"` + rcIssueJudgeNoAnswer + `"}]}]`
	if string(got) != want {
		t.Errorf("sent:\n%s\nwant:\n%s", got, want)
	}

	report.Runs[1].Answers[0].Revision = ""
	if older := rcIssueEvidenceBody(target, report); older.Manifest != nil || older.JudgeRuns != nil || len(older.Criteria) != 2 {
		t.Errorf("a server that names no revision was sent %+v", older)
	}
}
