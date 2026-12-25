package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaicontext/kai-engine/message"
)

func TestViewShowsOnlyTheFilesOwnLines(t *testing.T) {
	file := []string{"package a", "", "func A() {}", "12: not a number"}
	for name, tc := range map[string]struct {
		content string
		want    bool
	}{
		"the whole file":              {"1: package a\n2: \n3: func A() {}\n4: 12: not a number\n5: \n", true},
		"under the tool's headers":    {"[git: clean · last commit abc 1h ago]\n[view] This file contains braces\n3: func A() {}\n", true},
		"a part":                      {"3: func A() {}\n(truncated; 1 more lines after line 3)\n", true},
		"with the harness's note":     {"1: package a\n\n[deduped: identical kai_view was called earlier this run]", true},
		"binary":                      {"(binary file: a.go — 9 bytes, not displayed; first NUL byte at offset 0)", false},
		"past the end":                {"(empty: offset 90 past end of 4-line file)", false},
		"only a blank line":           {"2: \n", false},
		"only the end of the file":    {"5: \n", false},
		"nothing":                     {"", false},
		"another version of the file": {"1: package b\n", false},
		"one line of another version": {"1: package a\n2: \n3: func B() {}\n", false},
		"lines out of order":          {"1: package a\n3: func A() {}\n", false},
		"a refusal quoting a line":    {"kai_view refused\n1: package a\n", false},
		"trimmed from the history":    {"[git: clean] [orig: 9 lines] [trimmed]", false},
		"a line number past counting": {"99999999999999999999: package a\n", false},
	} {
		if got := rcViewShows(tc.content, file); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if !rcViewShows("1: a\r\n", []string{"a\r"}) {
		t.Error("a file with CRLF line ends does not match itself")
	}
}

func TestViewsPairCallsWithTheirAnswers(t *testing.T) {
	call := func(id, name, input string) message.ToolCall {
		return message.ToolCall{ID: id, Name: name, Input: input}
	}
	answer := func(id, name, content string, isError bool) message.ToolResult {
		return message.ToolResult{ToolCallID: id, Name: name, Content: content, IsError: isError}
	}
	turn := func(parts ...message.ContentPart) message.Message { return message.Message{Parts: parts} }
	got := rcViews([]message.Message{
		turn(call("1", "kai_view", `{"file_path":"a.go"}`), call("2", "kai_grep", `{"pattern":"x","path":"b.go"}`), call("3", "view", `{"file_path":"c.go"}`)),
		turn(answer("3", "view", "C", false), answer("1", "kai_view", "A", false), answer("2", "kai_grep", "B", false)),
		// The same id again on a later turn, and a view that failed.
		turn(call("1", "kai_view", `{"file_path":"d.go"}`), call("4", "kai_view", `{"file_path":"e.go"}`)),
		turn(answer("1", "kai_view", "D", false), answer("4", "kai_view", "1: refused", true)),
		// Two calls on one id, an answer to no call, a call with no answer and
		// one with no path.
		turn(call("5", "kai_view", `{"file_path":"f.go"}`), call("5", "kai_view", `{"file_path":"g.go"}`), call("6", "kai_view", `{"path":"h.go"}`), call("7", "kai_view", `{"file_path":"i.go"}`)),
		turn(answer("5", "kai_view", "F", false), answer("5", "kai_view", "G", false), answer("6", "kai_view", "H", false), answer("8", "kai_view", "J", false)),
	})
	want := []rcView{{"c.go", "C"}, {"a.go", "A"}, {"d.go", "D"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("views = %v, want %v", got, want)
	}
}

// A view counts for the exact file it showed and for no other.
func TestMarkOpenedMatchesTheExactFile(t *testing.T) {
	root := rcChangeRepo(t, nil, map[string]string{"src/a.go": "same\n", "lib/src/a.go": "same\n", "b c.go": "other\n"})
	files := []rcFinderFile{{Path: "src/a.go"}, {Path: "b c.go"}, {Path: "gone.go", Deleted: true}}
	linesOf := func(path string) ([]string, bool) { return rcFileLines("HEAD", path) }
	for _, tc := range []struct {
		from, content string
		paths         []string
		want          string
	}{
		{root, "1: same\n", []string{"src/a.go"}, "src/a.go"},
		{root, "1: same\n", []string{"./src/../src/a.go"}, "src/a.go"},
		{root, "1: other\n", []string{filepath.Join(root, "b c.go")}, "b c.go"},
		{filepath.Join(root, "src"), "1: same\n", []string{"a.go"}, "src/a.go"},
		{root, "1: same\n", []string{"a.go"}, ""},
		{root, "1: same\n", []string{"lib/src/a.go", filepath.Join(root, "lib/src/a.go"), "/elsewhere/src/a.go"}, ""},
		{root, "1: same\n", []string{"gone.go"}, ""},
		{root, "(binary file: src/a.go — 5 bytes, not displayed; first NUL byte at offset 0)", []string{"src/a.go"}, ""},
		{root, "", nil, ""},
	} {
		var views []rcView
		for _, path := range tc.paths {
			views = append(views, rcView{Path: path, Content: tc.content})
		}
		var opened []string
		for _, file := range rcMarkOpened(files, views, tc.from, root, linesOf) {
			if file.Opened {
				opened = append(opened, file.Path)
			}
		}
		if got := strings.Join(opened, ","); got != tc.want {
			t.Errorf("views of %q from %s: opened %q, want %q", tc.paths, tc.from, got, tc.want)
		}
	}
	if files[0].Opened {
		t.Error("the caller's list was changed")
	}
}

// rcRefusedViewFixture is a change whose one unread file cannot be read:
// calc/total.go is binary. Next to it are a real picture and a script that
// starts like one. calc/calc.go and data/a.go are given whole, and
// data/b.go is cut through.
func rcRefusedViewFixture(t *testing.T) string {
	t.Helper()
	lines := func(name string, count int) string {
		body := "package data\n"
		for i := range count {
			body += fmt.Sprintf("var %s%05d = compute(%d, \"made-up padding for a long line\")\n", name, i, i)
		}
		return body
	}
	return rcChangeRepo(t,
		map[string]string{rcFakeBugFile: "package calc\n\nfunc Add(a, b int) int { return b + a }\n", "calc/total.go": "package calc\x00\n"},
		map[string]string{rcFakeBugFile: "package calc\n\nfunc Add(a, b int) int { return a + b }\n", "calc/total.go": "package calc\x00\x01\n",
			"art/logo.png": rcTestPNG(t, 1), "art/fake.gif": "GIF89a=1;alert(1)//\x00",
			"data/a.go": lines("first", 900), "data/b.go": lines("second", 1500)})
}

// rcRefusedViewCalls names calc/total.go in every way that does not show it,
// and really reads data/b.go.
var rcRefusedViewCalls = []rcFakeToolCall{
	{Name: "kai_view", Args: `{"file_path":"calc/total.go"}`},
	{Name: "kai_view", Args: `{"file_path":"calc/total.go","offset":900}`},
	{Name: "kai_grep", Args: `{"pattern":"package","path":"calc/total.go"}`},
	{Name: "kai_view", Args: `{"file_path":"data/b.go","offset":1400,"limit":20}`},
}

const rcCleanReview = "Add takes its arguments in order now.\n\n" + rcReviewDataMarker +
	"\nINTENT_MATCH: verified\nMERGE_READY: 5\nSUMMARY: Add takes its arguments in order.\nISSUES:\nDECISIONS:\n"

type rcViewBundle struct {
	Run      rcRunReport `json:"run"`
	Coverage rcCoverage  `json:"coverage"`
	// Incomplete is a review that published no verdict.
	Incomplete bool `json:"incomplete"`
}

// rcReviewRefusedViews runs the whole command on rcRefusedViewFixture.
func rcReviewRefusedViews(t *testing.T, scenario rcFakeScenario) rcViewBundle {
	t.Helper()
	scenario.MainCalls, scenario.MainAnswer = rcRefusedViewCalls, rcCleanReview
	return rcReviewViews(t, rcRefusedViewFixture(t), scenario, "z-ai/glm-5.2", nil, "")
}

// rcReviewViews runs the whole command on the repository at root.
func rcReviewViews(t *testing.T, root string, scenario rcFakeScenario, model string, stages map[string]string, partialMode string) rcViewBundle {
	t.Helper()
	scenario.Sweep = "none"
	fake := newRcFakeModelServer(t, scenario)
	fake.root = root
	t.Chdir(root)
	t.Setenv("KAI_NO_AUTOSYNC", "1")
	if err := runCapture(nil, nil); err != nil {
		t.Fatalf("capture: %v", err)
	}
	rcFakeReviewEnv(t, fake, model, stages)
	t.Setenv("KAI_REVIEW_PARTIAL", partialMode)
	out, err := rcFakeRunReview(t)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	var bundle rcViewBundle
	if err := json.Unmarshal([]byte(out), &bundle); err != nil {
		t.Fatal(err)
	}
	return bundle
}

// A file the reviewer asked for and was not shown is not opened, however
// often it was named.
func TestReviewDoesNotCountARefusedView(t *testing.T) {
	bundle := rcReviewRefusedViews(t, rcFakeScenario{})
	if got := strings.Join(bundle.Coverage.FilesRead, " "); got != "calc/total.go data/b.go" || bundle.Coverage.Turns < len(rcRefusedViewCalls)+1 {
		t.Fatalf("filesRead = %q in %d turns: the reviewer did not make every call, so this test proves nothing", got, bundle.Coverage.Turns)
	}
	rcSameFinderFiles(t, bundle.Run.Diff.FindersFiles, []rcFinderFile{
		{Path: "art/fake.gif", Status: rcFinderOmitted, Reason: rcFinderCutBinary},
		{Path: "art/logo.png", Status: rcFinderOmitted, Reason: rcFinderCutBinary, Asset: "image"},
		{Path: rcFakeBugFile, Status: rcFinderFull},
		{Path: "calc/total.go", Status: rcFinderOmitted, Reason: rcFinderCutBinary},
		{Path: "data/a.go", Status: rcFinderFull},
		{Path: "data/b.go", Status: rcFinderPartial, Reason: rcFinderCutSize, Opened: true},
	})
}

// rcShortenedFixture is a small change, far under the byte limit, that the
// finder still does not get whole: a lockfile is summarised, a generated file
// that loses a line is only named, and so is a picture.
func rcShortenedFixture(t *testing.T) string {
	t.Helper()
	lock := func(version string) string {
		return "{\n  \"packages\": {\n    \"node_modules/x\": {\n      \"version\": \"" + version + "\",\n      \"hasInstallScript\": true\n    }\n  }\n}\n"
	}
	return rcChangeRepo(t,
		map[string]string{rcFakeBugFile: "package calc\n\nfunc Add(a, b int) int { return b + a }\n", "api/api.pb.go": "package api\n\nvar checked = true\n", "web/package-lock.json": lock("1.0.0")},
		map[string]string{rcFakeBugFile: "package calc\n\nfunc Add(a, b int) int { return a + b }\n", "api/api.pb.go": "package api\n", "web/package-lock.json": lock("1.0.1"),
			"art/logo.png": rcTestPNG(t, 1)})
}

// rcShortenedCalls views both shortened files from the first line to the last.
var rcShortenedCalls = []rcFakeToolCall{
	{Name: "kai_view", Args: `{"file_path":"api/api.pb.go"}`},
	{Name: "kai_view", Args: `{"file_path":"web/package-lock.json"}`},
}

// Viewing a whole file is still not its diff: the generated file's view has
// nothing of the line it lost. The list says so, and the diff was not cut.
func TestReviewListsWhatAnUncutDiffShortened(t *testing.T) {
	scenario := rcFakeScenario{MainCalls: rcShortenedCalls, MainAnswer: rcCleanReview}
	size := rcReviewViews(t, rcShortenedFixture(t), scenario, "z-ai/glm-5.2", nil, "").Run.Diff
	if size.FindersBytes != size.Bytes || size.Bytes >= maxReviewCommitDiffBytes {
		t.Fatalf("run diff = %+v, want one that was not cut", size)
	}
	rcSameFinderFiles(t, size.FindersFiles, []rcFinderFile{
		{Path: "api/api.pb.go", Status: rcFinderOmitted, Reason: rcFinderCutGenerated, Opened: true},
		{Path: "art/logo.png", Status: rcFinderOmitted, Reason: rcFinderCutBinary, Asset: "image"},
		{Path: rcFakeBugFile, Status: rcFinderFull},
		{Path: "web/package-lock.json", Status: rcFinderPartial, Reason: rcFinderCutLockfile, Opened: true},
	})
}

// When the main finder writes nothing and the second finder's review is
// published in its place, what the main one viewed is not behind it.
func TestReviewDropsTheMainFindersViewsWhenAnotherStandsIn(t *testing.T) {
	stages := rcTestSets[2].stages
	for _, tc := range []struct {
		name, partialMode, main string
		want                    bool
	}{
		{"main wrote it", rcPartialRecord, "review", true},
		{"second stands in", rcPartialRecord, "prose", false},
		{"second stands in, partial reviews off", rcPartialOff, "prose", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle := rcReviewViews(t, rcFinderFixture(t), rcFakeScenario{Main: "review", Conclusion: "empty",
				AgentFor: map[string]string{stages[rcStageMain]: tc.main}}, stages[rcStageMain], stages, tc.partialMode)
			if !strings.Contains(strings.Join(bundle.Coverage.FilesRead, " "), "calc/total.go") || bundle.Incomplete {
				t.Fatalf("filesRead = %q, incomplete = %v: this is not the review the test is about", bundle.Coverage.FilesRead, bundle.Incomplete)
			}
			if file := rcByPath(bundle.Run.Diff.FindersFiles)["calc/total.go"]; file.Opened != tc.want {
				t.Errorf("calc/total.go: opened = %v, want %v", file.Opened, tc.want)
			}
		})
	}
}

// What only the coverage gate's second pass viewed counts when the published
// review is that pass's, and not when its answer was thrown away.
func TestReviewCountsTheSecondPassOnlyWhenItIsPublished(t *testing.T) {
	calls := []rcFakeToolCall{{Name: "kai_view", Args: `{"file_path":"data/a.go","limit":20}`}}
	for name, tc := range map[string]struct {
		answer string
		want   bool
	}{"a whole review": {rcCleanReview, true}, "no review": {"I opened the file.", false}} {
		t.Run(name, func(t *testing.T) {
			bundle := rcReviewRefusedViews(t, rcFakeScenario{GateCalls: calls, GateAnswer: tc.answer})
			if !strings.Contains(strings.Join(bundle.Coverage.FilesRead, " "), "data/a.go") {
				t.Fatalf("filesRead = %q: the second pass never ran", bundle.Coverage.FilesRead)
			}
			if file := rcByPath(bundle.Run.Diff.FindersFiles)["data/a.go"]; file.Opened != tc.want {
				t.Errorf("data/a.go: opened = %v, want %v", file.Opened, tc.want)
			}
		})
	}
}
