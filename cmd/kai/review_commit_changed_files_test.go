package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaicontext/kai-engine/finding"
)

const (
	rcTestPNG   = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01"
	rcTestWOFF2 = "wOF2\x00\x01\x00\x00\x00\x00\x01\x00"
)

// rcChangeRepo commits before, then after, and moves into the repository. A
// name missing from after is deleted. A value of "->target" is a link, and a
// name ending in "!" is executable.
func rcChangeRepo(t *testing.T, before, after map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(files map[string]string) {
		t.Helper()
		for name, body := range files {
			mode := os.FileMode(0o644)
			if strings.HasSuffix(name, "!") {
				name, mode = strings.TrimSuffix(name, "!"), 0o755
			}
			full := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(full); err != nil {
				t.Fatal(err)
			}
			if target, link := strings.CutPrefix(body, "->"); link {
				if err := os.Symlink(target, full); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := os.WriteFile(full, []byte(body), mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(map[string]string{"README": "x\n"})
	write(before)
	initGitRepo(t, dir)
	for name := range before {
		if err := os.Remove(filepath.Join(dir, strings.TrimSuffix(name, "!"))); err != nil {
			t.Fatal(err)
		}
	}
	write(after)
	gitCommitAll(t, dir, "change")
	t.Chdir(dir)
	return dir
}

// rcCutFinderFiles is the list for HEAD with its diff cut at limit bytes.
func rcCutFinderFiles(t *testing.T, base string, limit int) []rcFinderFile {
	t.Helper()
	_, _, size := rcCommitDiff(base, "HEAD", limit)
	_, _, listed := rcCommitDiffStat(base, "HEAD")
	files, err := rcFinderFilesOf(base, "HEAD", size.FindersFiles, listed)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func rcByPath(files []rcFinderFile) map[string]rcFinderFile {
	byPath := make(map[string]rcFinderFile, len(files))
	for _, file := range files {
		byPath[file.Path] = file
	}
	return byPath
}

// Every way git respells a name, for one commit and for a range.
func TestFinderFilesUseGitsExactPaths(t *testing.T) {
	long := strings.Repeat("a line that a rename keeps\n", 20)
	rcChangeRepo(t,
		map[string]string{"d/old one.go": long + "1", "top.go": long + "2", "x/deep/same.go": long + "3", "gone file.go": "gone\n", "link": "text\n", "tab\there.go": "a\n"},
		map[string]string{"d/new one.go": long + "1", "moved \u05d0.go": long + "2", "y/deep/same.go": long + "3", "link": "->README", "tab\there.go": "b\n",
			"a b.go": "1\n", "a c.go": "2\n", `q"uote.go`: "3\n", "\u65e5\u672c \u8a9e.go": "4\n"})
	for _, base := range []string{"", "HEAD~1"} {
		files := rcByPath(rcCutFinderFiles(t, base, 40))
		for path, want := range map[string]rcFinderFile{
			"d/new one.go":           {From: "d/old one.go", Listed: "d/{old"},
			"moved \u05d0.go":        {From: "top.go", Listed: "top.go"},
			"y/deep/same.go":         {From: "x/deep/same.go", Listed: "{x"},
			"gone file.go":           {Deleted: true, Listed: "gone"},
			"link":                   {},
			"tab\there.go":           {Listed: `"tab\there.go"`},
			"a b.go":                 {Listed: "a"},
			"a c.go":                 {Listed: "a"},
			`q"uote.go`:              {Listed: `"q\"uote.go"`},
			"\u65e5\u672c \u8a9e.go": {Listed: `"\346\227\245\346\234\254`},
		} {
			got, found := files[path]
			if !found || got.From != want.From || got.Listed != want.Listed || got.Deleted != want.Deleted {
				t.Errorf("base %q, %q = %+v (found %v), want %+v", base, path, got, found, want)
			}
		}
		if len(files) != 10 {
			t.Errorf("base %q: %d files, want 10", base, len(files))
		}
	}
}

// The same number of files is not the same files.
func TestIdentifyFinderFilesRefusesOtherFiles(t *testing.T) {
	regular := rcBlob{Mode: rcRegularFileMode, ID: "1"}
	changed := []rcChangedFile{{Path: "a.go", Old: regular, New: regular}, {Path: "b.go", Old: regular, New: rcBlob{Mode: "000000"}}}
	diff := []rcFinderFile{{Path: "a.go", Status: rcFinderFull}, {Path: "b.go", Status: rcFinderOmitted, Deleted: true}}
	listed := []finding.DiffFile{{Path: "a.go"}, {Path: "b.go"}}
	if _, err := rcIdentifyFinderFiles(diff, changed, listed); err != nil {
		t.Fatalf("the same files: %v", err)
	}
	for name, tc := range map[string]struct {
		diff   []rcFinderFile
		listed []finding.DiffFile
	}{
		"another path in the diff":    {[]rcFinderFile{diff[0], {Path: "c.go", Status: rcFinderFull, Deleted: true}}, listed},
		"a deletion shown as an edit": {[]rcFinderFile{diff[0], {Path: "b.go", Status: rcFinderFull}}, listed},
		"another path counted":        {diff, []finding.DiffFile{{Path: "a.go"}, {Path: "c.go"}}},
		"a file fewer in the diff":    {diff[:1], listed},
		"a file fewer counted":        {diff, listed[:1]},
	} {
		if got, err := rcIdentifyFinderFiles(tc.diff, changed, tc.listed); err == nil {
			t.Errorf("%s: accepted as %+v", name, got)
		}
	}
}

func TestParseChangedFilesRefusesWhatItCannotRead(t *testing.T) {
	entry := ":100644 100644 1111 2222 M\x00"
	for name, out := range map[string]string{
		"a merge's combined form": "::100644 100644 100644 1 2 3 MM\x00a.go\x00",
		"no path":                 entry,
		"a rename with one path":  ":100644 100644 1111 1111 R100\x00a.go\x00",
		"not raw output":          "1\t2\ta.go",
	} {
		if files, err := rcParseChangedFiles(out); err == nil {
			t.Errorf("%s: read as %+v", name, files)
		}
	}
	if files, err := rcParseChangedFiles(""); err != nil || len(files) != 0 {
		t.Errorf("no output: %+v, %v", files, err)
	}
}

// When git's files and the diff's can't be matched, the list is empty and not
// absent: absent would read as a kai-cli that never sent one.
func TestFinderFilesOfUnknownIsAnEmptyList(t *testing.T) {
	rcChangeRepo(t, nil, map[string]string{"a.go": "1\n"})
	files, err := rcFinderFilesOf("", "HEAD", []rcFinderFile{{Path: "z.go", Status: rcFinderFull}}, []finding.DiffFile{{Path: "a.go"}})
	if err == nil || files == nil || len(files) != 0 {
		t.Errorf("files = %#v, err = %v, want an empty list and an error", files, err)
	}
	if files, err := rcFinderFilesOf("", "no-such-ref", nil, nil); err == nil || files == nil {
		t.Errorf("git failed: files = %#v, err = %v", files, err)
	}
}

// Only a file whose content is an image, font or media on every side it exists
// on is an asset, whatever its name, and whatever git calls binary.
func TestFinderFilesVerifyAssets(t *testing.T) {
	elf := "\x7fELF\x00\x00\x00\x00"
	rcChangeRepo(t,
		map[string]string{"edited.png": rcTestPNG + "1", "was_code.png": "alert(1)\n", "was_program.png": elf, "deleted.png": rcTestPNG + "2",
			"moved_from.png": rcTestPNG + strings.Repeat("same", 50)},
		map[string]string{"edited.png": rcTestPNG + "3", "was_code.png": rcTestPNG + "4", "was_program.png": rcTestPNG + "5",
			"moved to.png": rcTestPNG + strings.Repeat("same", 50),
			"new.PNG":      rcTestPNG + "6", "font.woff2": rcTestWOFF2, "clip.mp4": "\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom",
			"run.png!": rcTestPNG + "7", "script.gif": "GIF89a=1;alert(1)\n", "wrong.png": rcTestWOFF2 + "8", "tool.png": elf + "9",
			"tool.bin": elf, "lib.wasm": "\x00asm\x01\x00\x00\x00", "doc.pdf": "%PDF-1.7\x00", "app.zip": "PK\x03\x04\x00", "drawing.svg": "<svg onload=\"x()\"/>\n",
			"link.png": "->new.PNG", "code.pb.go": "package x\n", "go.sum": "a v1 h1:x\n", "bundle.min.js": "x()\n", "zz.go": "package zz\n"})
	files := rcByPath(rcCutFinderFiles(t, "", 1))
	want := map[string]string{"edited.png": rcAssetImage, "deleted.png": rcAssetImage, "moved to.png": rcAssetImage, "new.PNG": rcAssetImage,
		"font.woff2": rcAssetFont, "clip.mp4": rcAssetMedia}
	for path, file := range files {
		if file.Asset != want[path] {
			t.Errorf("%s: asset = %q, want %q", path, file.Asset, want[path])
		}
	}
	for path := range want {
		if _, found := files[path]; !found {
			t.Errorf("%s is not in the list: %v", path, files)
		}
	}
	if len(files) != 22 {
		t.Errorf("%d files, want 22", len(files))
	}
}

// A read counts for the exact file it named and for no other.
func TestMarkOpenedMatchesTheExactFile(t *testing.T) {
	root := rcChangeRepo(t, nil, map[string]string{"src/a.go": "1\n", "lib/src/a.go": "2\n", "b c.go": "3\n"})
	files := []rcFinderFile{{Path: "src/a.go"}, {Path: "b c.go"}, {Path: "gone.go", Deleted: true}}
	opened := func(gitRoot, from string, reads ...string) string {
		var names []string
		for _, file := range rcMarkOpened(files, reads, from, gitRoot) {
			if file.Opened {
				names = append(names, file.Path)
			}
		}
		return strings.Join(names, ",")
	}
	for _, tc := range []struct {
		from  string
		reads []string
		want  string
	}{
		{root, []string{"src/a.go"}, "src/a.go"},
		{root, []string{"./src/../src/a.go"}, "src/a.go"},
		{root, []string{filepath.Join(root, "b c.go")}, "b c.go"},
		{filepath.Join(root, "src"), []string{"a.go"}, "src/a.go"},
		{root, []string{"a.go"}, ""},
		{root, []string{"lib/src/a.go", filepath.Join(root, "lib/src/a.go"), "/elsewhere/src/a.go"}, ""},
		{root, []string{"gone.go"}, ""},
		{root, nil, ""},
	} {
		if got := opened(root, tc.from, tc.reads...); got != tc.want {
			t.Errorf("reads %q from %s: opened %q, want %q", tc.reads, tc.from, got, tc.want)
		}
	}
	if files[0].Opened {
		t.Error("the caller's list was changed")
	}
}
