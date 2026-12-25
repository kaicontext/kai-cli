package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rcFinderFixture is a real git repository whose last commit changes files of
// every kind, about 200 KiB of reviewable diff. In git's order: files the
// 120 KiB limit keeps, one it cuts through, and files past it. The two files
// rcFakeRepo's finder opens are on both sides: calc/calc.go is given whole,
// calc/total.go is past the cut.
func rcFinderFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lines := func(name string, count int) string {
		var body strings.Builder
		fmt.Fprintf(&body, "package %s\n\n", name)
		for i := 0; i < count; i++ {
			fmt.Fprintf(&body, "var %s%05d = compute(%d, \"made-up padding for a long line\")\n", name, i, i)
		}
		return body.String()
	}
	write("api/old name.go", lines("moved", 30))
	write("api/removed.go", lines("removed", 5))
	write(rcFakeBugFile, "package calc\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n")
	write("calc/total.go", "package calc\n\nfunc Total(xs []int) int {\n\tt := 0\n\tfor _, x := range xs {\n\t\tt = Add(t, x)\n\t}\n\treturn t\n}\n")
	write("web/removed_late.go", lines("late", 5))
	initGitRepo(t, dir)

	write("api/api.pb.go", lines("generated", 2000))
	write("api/logo.png", rcTestPNG(t, 1))
	write("api/program.png", "MZ\x00\x01 a program, whatever its name says")
	write("web/zz_font.woff2", rcTestWOFF2())
	write("api/data.bin", "\x00\x01\x02\x03")
	write("api/package-lock.json", "{\n  \"packages\": {\n    \"node_modules/x\": {\n      \"version\": \"1.2.3\"\n    }\n  }\n}\n")
	write("api/small.go", lines("small", 3))
	if err := os.Rename(filepath.Join(dir, "api/old name.go"), filepath.Join(dir, "api/new name.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "api/removed.go")); err != nil {
		t.Fatal(err)
	}
	write(rcFakeBugFile, "package calc\n\nfunc Add(a, b int) int {\n\treturn a - b\n}\n")
	write("calc/large.go", lines("large", 1200))
	write("calc/larger.go", lines("larger", 1800))
	write("calc/total.go", "package calc\n\nfunc Total(xs []int) int {\n\tt := 0\n\tfor _, x := range xs[1:] {\n\t\tt = Add(t, x)\n\t}\n\treturn t\n}\n")
	write("web/caf\u00e9.go", lines("cafe", 3))
	write("web/last.go", lines("last", 3))
	if err := os.Remove(filepath.Join(dir, "web/removed_late.go")); err != nil {
		t.Fatal(err)
	}
	gitCommitAll(t, dir, "Rework the calculator")
	return dir
}

// rcFinderWant is what the finder is given of each of the fixture's files.
var rcFinderWant = []rcFinderFile{
	{Path: "api/api.pb.go", Status: rcFinderOmitted, Reason: rcFinderCutGenerated},
	{Path: "api/data.bin", Status: rcFinderOmitted, Reason: rcFinderCutBinary},
	{Path: "api/logo.png", Status: rcFinderOmitted, Reason: rcFinderCutBinary, Asset: "image"},
	{Path: "api/new name.go", From: "api/old name.go", Listed: "api/{old", Status: rcFinderFull},
	{Path: "api/package-lock.json", Status: rcFinderPartial, Reason: rcFinderCutLockfile},
	{Path: "api/program.png", Status: rcFinderOmitted, Reason: rcFinderCutBinary},
	{Path: "api/removed.go", Status: rcFinderFull, Deleted: true},
	{Path: "api/small.go", Status: rcFinderFull},
	{Path: "calc/calc.go", Status: rcFinderFull, Opened: true},
	{Path: "calc/large.go", Status: rcFinderFull},
	{Path: "calc/larger.go", Status: rcFinderPartial, Reason: rcFinderCutSize},
	{Path: "calc/total.go", Status: rcFinderOmitted, Reason: rcFinderCutSize, Opened: true},
	{Path: "web/caf\u00e9.go", Listed: `"web/caf\303\251.go"`, Status: rcFinderOmitted, Reason: rcFinderCutSize},
	{Path: "web/last.go", Status: rcFinderOmitted, Reason: rcFinderCutSize},
	{Path: "web/removed_late.go", Status: rcFinderOmitted, Reason: rcFinderCutSize, Deleted: true},
	{Path: "web/zz_font.woff2", Status: rcFinderOmitted, Reason: rcFinderCutBinary, Asset: "font"},
}

func rcSameFinderFiles(t *testing.T, got, want []rcFinderFile) {
	t.Helper()
	for i := range max(len(got), len(want)) {
		var gotFile, wantFile rcFinderFile
		if i < len(got) {
			gotFile = got[i]
		}
		if i < len(want) {
			wantFile = want[i]
		}
		if gotFile != wantFile {
			t.Errorf("file %d = %+v, want %+v", i, gotFile, wantFile)
		}
	}
}

// The whole command on a real repository: the bundle's list agrees with the
// diff the main finder's request really carried, and keeps the files the
// finder opened apart from it.
func TestReviewBundleListsWhatTheMainFinderWasGiven(t *testing.T) {
	// "loop" opens both of its files, on either side of the cut.
	fake := newRcFakeModelServer(t, rcFakeScenario{Main: "loop", Sweep: "none"})
	fake.root = rcFinderFixture(t)
	t.Chdir(fake.root)
	t.Setenv("KAI_NO_AUTOSYNC", "1")
	if err := runCapture(nil, nil); err != nil {
		t.Fatalf("capture: %v", err)
	}
	rcFakeReviewEnv(t, fake, "z-ai/glm-5.2", nil)
	out, err := rcFakeRunReview(t)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	var bundle struct {
		Run      rcRunReport `json:"run"`
		Coverage rcCoverage  `json:"coverage"`
		Diff     struct {
			Files []struct {
				Path string `json:"path"`
			} `json:"files"`
		} `json:"diff"`
	}
	if err := json.Unmarshal([]byte(out), &bundle); err != nil {
		t.Fatal(err)
	}
	size := bundle.Run.Diff
	if size == nil || size.FindersBytes != maxReviewCommitDiffBytes || size.Bytes <= size.FindersBytes {
		t.Fatalf("run diff = %+v, want a diff cut at %d", size, maxReviewCommitDiffBytes)
	}
	rcSameFinderFiles(t, size.FindersFiles, rcFinderWant)
	// A reader matches the two lists by name to know they are the same files.
	if len(bundle.Diff.Files) != len(size.FindersFiles) {
		t.Fatalf("the bundle has %d changed files and lists %d", len(bundle.Diff.Files), len(size.FindersFiles))
	}
	for i, file := range size.FindersFiles {
		listed := file.Listed
		if listed == "" {
			listed = file.Path
		}
		if bundle.Diff.Files[i].Path != listed {
			t.Errorf("file %d is %q in diff.files and %q in the list", i, bundle.Diff.Files[i].Path, listed)
		}
	}
	if got := strings.Join(bundle.Coverage.FilesRead, " "); got != "calc/calc.go calc/total.go" {
		t.Errorf("opened = %q", got)
	}

	var sent string
	for _, call := range fake.Calls() {
		if call.Step != rcFakeAgent {
			continue
		}
		// The engine may add its own notes as a later user message.
		if _, diff, found := strings.Cut(call.Prompt, "\nDIFF:\n"); found {
			sent = diff
			break
		}
	}
	if sent == "" {
		t.Fatal("no finder request carried the diff")
	}
	// The last added line of each file is there exactly when the list says so.
	for text, wantSent := range map[string]bool{
		"var small00002 ":     true,  // whole
		"-var removed00004 ":  true,  // a deletion, whole
		"+\treturn a - b":     true,  // whole, and opened
		"var large01199 ":     true,  // whole
		"var larger00000 ":    true,  // cut through
		"var larger01799 ":    false, // cut through
		"xs[1:]":              false, // past the cut
		"var last00002 ":      false, // past the cut
		"var late00004 ":      false, // a deletion past the cut
		"var generated00000 ": false, // generated
	} {
		if strings.Contains(sent, text) != wantSent {
			t.Errorf("main finder's diff contains %q = %v, want %v", text, !wantSent, wantSent)
		}
	}
}

// The list is only sent when some file's diff was not there whole.
func TestFinderFilesOnlyWhenSomethingWasLeftOut(t *testing.T) {
	_, _, size := rcSplitCommitDiff(rcTestCodeDiff(3000), maxReviewCommitDiffBytes)
	encoded, err := json.Marshal(size)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "finders_files") {
		t.Errorf("an uncut diff lists files: %s", encoded)
	}
	// Cut, but with no file to be told apart: an empty list, not none.
	_, _, size = rcSplitCommitDiff(strings.Repeat("not a git diff\n", 50), 100)
	encoded, err = json.Marshal(size)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"finders_files":[]`) {
		t.Errorf("want an empty list, got %s", encoded)
	}
}

// A diff well under the limit still leaves out most of a lockfile, all of a
// generated file, removed lines included, and any binary.
func TestFinderFilesOfAShortenedDiff(t *testing.T) {
	rcChangeRepo(t,
		map[string]string{"a.go": "package a\n", "old.pb.go": "package a\n\nvar secret = 1\n", "yarn.lock": "x@^1:\n  version \"1.0.0\"\n  integrity sha512-a\n"},
		map[string]string{"a.go": "package a\n\nvar b = 1\n", "old.pb.go": "package a\n", "yarn.lock": "x@^1:\n  version \"1.0.1\"\n  integrity sha512-b\n",
			"doc.pdf": "%PDF-1.7\x00", "logo.png": rcTestPNG(t, 1)})
	rcSameFinderFiles(t, rcCutFinderFiles(t, "", maxReviewCommitDiffBytes), []rcFinderFile{
		{Path: "a.go", Status: rcFinderFull},
		{Path: "doc.pdf", Status: rcFinderOmitted, Reason: rcFinderCutBinary},
		{Path: "logo.png", Status: rcFinderOmitted, Reason: rcFinderCutBinary, Asset: "image"},
		{Path: "old.pb.go", Status: rcFinderOmitted, Reason: rcFinderCutGenerated},
		{Path: "yarn.lock", Status: rcFinderPartial, Reason: rcFinderCutLockfile},
	})
}

// A file whose last byte is the limit's is whole; one byte less and it is not.
func TestFinderFilesAtTheCutsEdge(t *testing.T) {
	first := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-x\n+y\n"
	second := "diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n-x\n+y\n"
	for _, tc := range []struct {
		limit                 int
		firstWant, secondWant string
	}{
		{len(first) - 1, rcFinderPartial, rcFinderOmitted},
		{len(first), rcFinderFull, rcFinderOmitted},
		{len(first) + 1, rcFinderFull, rcFinderPartial},
	} {
		_, _, size := rcSplitCommitDiff(first+second, tc.limit)
		if len(size.FindersFiles) != 2 || size.FindersFiles[0].Status != tc.firstWant || size.FindersFiles[1].Status != tc.secondWant {
			t.Errorf("cut at %d: %+v, want %s then %s", tc.limit, size.FindersFiles, tc.firstWant, tc.secondWant)
		}
	}
}

// git writes a file replaced by a symlink as a removal and an addition of the
// same path: one file, not deleted, whole only when both parts are.
func TestFinderFilesMergeATypeChange(t *testing.T) {
	removal := "diff --git a/link b/link\ndeleted file mode 100644\n--- a/link\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n"
	addition := "diff --git a/link b/link\nnew file mode 120000\n--- /dev/null\n+++ b/link\n@@ -0,0 +1 @@\n+target\n"
	rest := "diff --git a/z.go b/z.go\n--- a/z.go\n+++ b/z.go\n@@ -1 +1 @@\n-x\n+y\n"
	_, _, size := rcSplitCommitDiff(removal+addition+rest, len(removal)+len(addition))
	rcSameFinderFiles(t, size.FindersFiles, []rcFinderFile{
		{Path: "link", Status: rcFinderFull},
		{Path: "z.go", Status: rcFinderOmitted, Reason: rcFinderCutSize},
	})
	_, _, size = rcSplitCommitDiff(removal+addition+rest, len(removal))
	rcSameFinderFiles(t, size.FindersFiles[:1], []rcFinderFile{{Path: "link", Status: rcFinderPartial, Reason: rcFinderCutSize}})
}

func TestSectionFileReadsQuotedNames(t *testing.T) {
	for header, want := range map[string]string{
		`diff --git "a/caf\303\251 x.go" "b/caf\303\251 x.go"`: "caf\u00e9 x.go",
		`diff --git a/plain.go "b/tab\there.go"`:               "tab\there.go",
		`diff --git "a/q\"b/x.go" "b/q\"b/x.go"`:               `q"b/x.go`,
		`diff --git a/a b.go b/a b.go`:                         "a b.go",
	} {
		if got, _ := rcSectionFile([]string{header + "\n"}); got != want {
			t.Errorf("%s: path = %q, want %q", header, got, want)
		}
	}
}
