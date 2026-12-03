package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/kaicontext/kai-engine/provider"
)

// ---------------------------------------------------------------------------
// The code field

func TestSplitCodeField(t *testing.T) {
	for _, tc := range []struct {
		name, in, rest, code string
		ok                   bool
	}{
		{"trailing field", "a.go:3 — total ignores qty (severity: high) ⟦code:\ttotal := amount * b.rate⟧",
			"a.go:3 — total ignores qty (severity: high)", "\ttotal := amount * b.rate", true},
		{"whitespace kept at both ends", "a.go:3 — x ⟦code:    x := 1   ⟧", "a.go:3 — x", "    x := 1   ", true},
		{"backticks, pipes and em dashes in the code", "a.go:3 — x ⟦code:\ts := `a|b` — c || d⟧",
			"a.go:3 — x", "\ts := `a|b` — c || d", true},
		{"field mid-bullet", "a.go:1 — x ⟦code:y()⟧ (severity: low)", "a.go:1 — x (severity: low)", "y()", true},
		{"no closing bracket", "a.go:1 — x ⟦code:  foo()", "a.go:1 — x", "  foo()", true},
		{"a second field is removed unread", "a.go:1 — x (also: b.go:2 ⟦code:b()⟧) ⟦code:a()⟧",
			"a.go:1 — x (also: b.go:2)", "b()", true},
		{"code holding the closing bracket", `a.go:1 — x ⟦code:	close = "⟧"⟧`, "a.go:1 — x", "\tclose = \"⟧\"", true},
		{"no field", "a.go:1 — x (severity: low)", "a.go:1 — x (severity: low)", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rest, code, ok := rcSplitCodeField(tc.in)
			if rest != tc.rest || code != tc.code || ok != tc.ok {
				t.Errorf("rcSplitCodeField(%q)\n = %q, %q, %v\nwant %q, %q, %v", tc.in, rest, code, ok, tc.rest, tc.code, tc.ok)
			}
		})
	}
}

func TestStripCodeFieldsEverywhere(t *testing.T) {
	in := "The prose quotes it ⟦code:x⟧ too.\n- a.go:1 — y ⟦code:\ty⟧\n- b.go:2 — z ⟦code:z⟧ (also: c.go:3 ⟦code:w⟧)"
	want := "The prose quotes it too.\n- a.go:1 — y\n- b.go:2 — z (also: c.go:3)"
	if got := rcStripCodeFields(in); got != want {
		t.Errorf("rcStripCodeFields =\n%q\nwant\n%q", got, want)
	}
}

// ---------------------------------------------------------------------------
// The matcher

const rcLocCalc = "package calc\n" + // 1
	"\n" + // 2
	"import \"fmt\"\n" + // 3
	"\n" + // 4
	"// Rate is the fee rate.\n" + // 5
	"func Total(amount, rate int) int {\n" + // 6
	"\ttotal := amount * rate\n" + // 7
	"\tif total < 0 {\n" + // 8
	"\t\treturn 0\n" + // 9
	"\t}\n" + // 10
	"\tfmt.Println(total)\n" + // 11
	"\treturn total\n" + // 12
	"}\n" + // 13
	"\n" + // 14
	"func Spaces(amount, rate int) int {\n" + // 15
	"    total := amount * rate\n" + // 16
	"    return total\n" + // 17
	"}\n" // 18

func rcLocFiles(files map[string]string) func(hash, path string) ([]string, bool) {
	return func(_, path string) ([]string, bool) {
		body, ok := files[path]
		if !ok {
			return nil, false
		}
		// As rcFileLines splits git's output.
		return strings.Split(strings.TrimRight(body, "\n"), "\n"), true
	}
}

func rcLocTree(paths ...string) func() []string { return func() []string { return paths } }

func TestLocateItemAgainstAFile(t *testing.T) {
	files := map[string]string{
		"pkg/calc.go": rcLocCalc,
		"win.go":      "package win\r\n\r\nfunc A() int {\r\n\treturn 1\r\n}\r\n",
		"tie.go":      "x()\ny()\nx()\n",
		"far.go":      strings.Repeat("// pad\n", 4) + "return nil\n" + strings.Repeat("// pad\n", 34) + "return nil\n" + strings.Repeat("// pad\n", 5),
	}
	repo := &rcRepo{
		changed: map[string][][2]int{"far.go": {{38, 42}}, "pkg/calc.go": {{7, 7}}},
		removed: map[string][]rcViewLine{"pkg/calc.go": {{7, "\ttotal := amount + rate"}}},
	}
	loc := rcFileLocator("h", repo, rcLocTree("pkg/calc.go", "win.go", "tie.go", "far.go"), rcLocFiles(files))
	for _, tc := range []struct {
		name, in, want   string
		line             int
		match, why, unwr string
	}{
		{"exact copy places it", "pkg/calc.go:20 — total ignores qty ⟦code:\ttotal := amount * rate⟧",
			"pkg/calc.go:7 — total ignores qty", 7, rcMatchExact, "", ""},
		{"an exact copy tells spaces from tabs", "pkg/calc.go:3 — x ⟦code:    total := amount * rate⟧",
			"pkg/calc.go:16 — x", 16, rcMatchExact, "", ""},
		{"a whitespace-only difference matches trimmed", "pkg/calc.go:9 — x ⟦code:  total := amount * rate  ⟧",
			"pkg/calc.go:7 — x", 7, rcMatchTrimmed, "", ""},
		{"repeated whitespace matches collapsed", "pkg/calc.go:15 — x ⟦code:total :=  amount   *  rate⟧",
			"pkg/calc.go:16 — x", 16, rcMatchCollapsed, "", ""},
		{"a CRLF file matches without its \\r", "win.go:9 — x ⟦code:\treturn 1⟧", "win.go:4 — x", 4, rcMatchExact, "", ""},
		{"a tie goes to the earlier line", "tie.go:2 — x ⟦code:x()⟧", "tie.go:1 — x", 1, rcMatchExact, "", ""},
		{"the change's own line beats a far one", "far.go:20 — x ⟦code:return nil⟧", "far.go:40 — x", 40, rcMatchExact, "", ""},
		{"the model's line decides within the radius", "far.go:6 — x ⟦code:return nil⟧", "far.go:5 — x", 5, rcMatchExact, "", ""},
		{"a removed line is anchored where it was", "pkg/calc.go:30 — x ⟦code:\ttotal := amount + rate⟧",
			"pkg/calc.go:7 — x", 7, rcMatchRemoved, "", ""},
		{"no match keeps the model's line", "pkg/calc.go:20 — x ⟦code:\tnothing()⟧", "pkg/calc.go:20 — x", 20, rcMatchNone, rcLocNoMatch, ""},
		{"a blank code field", "pkg/calc.go:20 — x ⟦code:   ⟧", "pkg/calc.go:20 — x", 20, rcMatchNone, rcLocBlankCode, ""},
		{"a bracket-only code field", "pkg/calc.go:20 — x ⟦code:\t});⟧", "pkg/calc.go:20 — x", 20, rcMatchNone, rcLocBlankCode, ""},
		{"no code field", "pkg/calc.go:20 — x", "pkg/calc.go:20 — x", 20, rcMatchNone, rcLocNoCode, ""},
		{"no location", "the cache goes stale ⟦code:x⟧", "the cache goes stale", 0, rcMatchNone, rcLocNoLocation, ""},
		{"a partial path resolves, and stays as written", "calc.go:20 — x ⟦code:\treturn total⟧", "calc.go:12 — x", 12, rcMatchExact, "", ""},
		{"an unreadable file", "missing.go:3 — x ⟦code:x()⟧", "missing.go:3 — x", 3, rcMatchNone, rcLocNoPath, ""},
		{"a kai_view number comes off", "pkg/calc.go:1 — x ⟦code:7: \ttotal := amount * rate⟧",
			"pkg/calc.go:7 — x", 7, rcMatchExact, "", "view_number"},
		{"a diff marker comes off", "pkg/calc.go:1 — x ⟦code:+\ttotal := amount * rate⟧",
			"pkg/calc.go:7 — x", 7, rcMatchExact, "", "diff_marker"},
		{"wrapping backticks come off", "pkg/calc.go:8 — x ⟦code:`total := amount * rate`⟧",
			"pkg/calc.go:7 — x", 7, rcMatchTrimmed, "", "backticks"},
		{"a range becomes the one line", "pkg/calc.go:20-25 — x ⟦code:\treturn total⟧", "pkg/calc.go:12 — x", 12, rcMatchExact, "", ""},
		{"a nit keeps its marker", "nit: pkg/calc.go:1 — the comment says fee ⟦code:// Rate is the fee rate.⟧",
			"nit: pkg/calc.go:5 — the comment says fee", 5, rcMatchExact, "", ""},
		{"a backticked location", "`pkg/calc.go:1` — x ⟦code:\treturn total⟧", "`pkg/calc.go:12` — x", 12, rcMatchExact, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, rec := rcLocateItem(tc.in, loc, rcFinderMain)
			if got != tc.want {
				t.Errorf("bullet = %q, want %q", got, tc.want)
			}
			if rec.Line != tc.line || rec.Match != tc.match || rec.Why != tc.why || rec.Unwrapped != tc.unwr {
				t.Errorf("record = %+v, want line %d match %q why %q unwrapped %q", rec, tc.line, tc.match, tc.why, tc.unwr)
			}
			if rec.Finder != rcFinderMain {
				t.Errorf("finder = %q", rec.Finder)
			}
		})
	}
}

func TestLocateNamesWhyAPathFailed(t *testing.T) {
	files := map[string]string{"a/calc.go": "x()\n", "b/calc.go": "x()\n"}
	loc := rcFileLocator("h", nil, rcLocTree("a/calc.go", "b/calc.go", "gone.go"), rcLocFiles(files))
	if _, rec := rcLocateItem("calc.go:4 — x ⟦code:x()⟧", loc, rcFinderMain); rec.Why != rcLocNoPath {
		t.Errorf("an ambiguous path: why = %q, want %q", rec.Why, rcLocNoPath)
	}
	if _, rec := rcLocateItem("gone.go:4 — x ⟦code:x()⟧", loc, rcFinderMain); rec.Why != rcLocUnreadable {
		t.Errorf("a file git cannot show: why = %q, want %q", rec.Why, rcLocUnreadable)
	}
	if got, rec := rcLocateItem("a.go:4 — x ⟦code:x()⟧", nil, rcFinderSweep); got != "a.go:4 — x" || rec.Why != rcLocNotShown {
		t.Errorf("no locator: %q, why %q; want the field off and %q", got, rec.Why, rcLocNotShown)
	}
}

// ---------------------------------------------------------------------------
// What a finder without tools saw

const rcLocPatch = "diff --git a/a.go b/a.go\n" +
	"--- a/a.go\n" +
	"+++ b/a.go\n" +
	"@@ -10,6 +10,6 @@ func f() {\n" +
	" \ta := 1\n" +
	"-\tb := 2\n" +
	"+\tb := 3\n" +
	"+\tc := 4\n" +
	" \td := 5\n" +
	"-\te := 6\n" +
	" \tf := 7\n" +
	" \tg := 8\n" +
	"\\ No newline at end of file\n" +
	"@@ -40,2 +40,2 @@\n" +
	" \th := 9\n" +
	"-\ti := 1\n" +
	"+\ti := 2\n" +
	"not part of any hunk\n"

func TestPatchViewNumbersTheNewSide(t *testing.T) {
	v := rcPatchView(rcLocPatch)
	want := []rcViewLine{{10, "\ta := 1"}, {11, "\tb := 3"}, {12, "\tc := 4"}, {13, "\td := 5"}, {14, "\tf := 7"}, {15, "\tg := 8"}, {40, "\th := 9"}, {41, "\ti := 2"}}
	if len(v.lines) != len(want) {
		t.Fatalf("lines = %v, want %v", v.lines, want)
	}
	for i := range want {
		if v.lines[i] != want[i] {
			t.Errorf("line %d = %+v, want %+v", i, v.lines[i], want[i])
		}
	}
	// A replaced line sits at its replacement; a pure deletion at the line
	// before it.
	removed := []rcViewLine{{11, "\tb := 2"}, {13, "\te := 6"}, {41, "\ti := 1"}}
	if len(v.removed) != len(removed) {
		t.Fatalf("removed = %v, want %v", v.removed, removed)
	}
	for i := range removed {
		if v.removed[i] != removed[i] {
			t.Errorf("removed %d = %+v, want %+v", i, v.removed[i], removed[i])
		}
	}
}

// rcLocPureDeletion is git's --unified=0 diff (rcNewRepo's) of f.txt, lines
// "line1".."line20", losing line 3 and lines 10-11, and g.txt losing its first
// line: hunks with an empty new side ("+8,0").
const rcLocPureDeletion = "diff --git a/f.txt b/f.txt\n" +
	"--- a/f.txt\n" +
	"+++ b/f.txt\n" +
	"@@ -3 +2,0 @@ line2\n" +
	"-line3\n" +
	"@@ -10,2 +8,0 @@ line9\n" +
	"-line10\n" +
	"-line11\n" +
	"diff --git a/g.txt b/g.txt\n" +
	"--- a/g.txt\n" +
	"+++ b/g.txt\n" +
	"@@ -1 +0,0 @@\n" +
	"-first\n"

func TestPatchViewAnchorsAnEmptyNewSideOnTheLineBefore(t *testing.T) {
	// An empty new side's start already names the line before the deletion,
	// so the removed lines sit on it, where rcChangedRanges records the hunk.
	// A deletion at the top of the file has no line before it: line 1.
	removed := rcRemovedLines(rcLocPureDeletion)
	want := map[string][]rcViewLine{
		"f.txt": {{2, "line3"}, {8, "line10"}, {8, "line11"}},
		"g.txt": {{1, "first"}},
	}
	for path, w := range want {
		got := removed[path]
		if len(got) != len(w) {
			t.Fatalf("%s removed = %v, want %v", path, got, w)
		}
		for i := range w {
			if got[i] != w[i] {
				t.Errorf("%s removed %d = %+v, want %+v", path, i, got[i], w[i])
			}
		}
	}
	if got, want := rcChangedRanges(rcLocPureDeletion)["f.txt"], [][2]int{{2, 2}, {8, 8}}; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("f.txt changed = %v, want %v", got, want)
	}

	// Through a finder with tools: a quoted deleted line places the finding
	// on the line the deletion follows.
	var lines []string
	for n := 1; n <= 20; n++ {
		if n != 3 && n != 10 && n != 11 {
			lines = append(lines, fmt.Sprintf("line%d", n))
		}
	}
	repo := &rcRepo{changed: rcChangedRanges(rcLocPureDeletion), removed: removed}
	loc := rcFileLocator("h", repo, rcLocTree("f.txt"), rcLocFiles(map[string]string{"f.txt": strings.Join(lines, "\n") + "\n"}))
	if got, rec := rcLocateItem("f.txt:30 — x ⟦code:line10⟧", loc, rcFinderMain); got != "f.txt:8 — x" || rec.Match != rcMatchRemoved {
		t.Errorf("got %q (%+v), want f.txt:8, removed", got, rec)
	}
}

func TestPatchLocatorSearchesOnlyWhatWasShown(t *testing.T) {
	// The same line in two hunks: only the hunks' lines count, and the
	// nearest of them to the model's number wins.
	patch := "@@ -1,2 +1,2 @@\n x := 1\n-return a\n+return nil\n@@ -50,2 +50,2 @@\n y := 2\n-return b\n+return nil\n"
	loc := rcPatchLocator(map[string]string{"a.go": patch})
	if got, rec := rcLocateItem("a.go:30 — x ⟦code:return nil⟧", loc, rcFinderSweep); got != "a.go:51 — x" || rec.Matches != 2 {
		t.Errorf("got %q (%+v), want a.go:51 of 2 matches", got, rec)
	}
	if got, rec := rcLocateItem("a.go:30 — x ⟦code:return a⟧", loc, rcFinderSweep); got != "a.go:2 — x" || rec.Match != rcMatchRemoved {
		t.Errorf("a removed line: %q (%+v), want a.go:2, removed", got, rec)
	}
	// A line the file has but the chunk never showed.
	if _, rec := rcLocateItem("a.go:30 — x ⟦code:z := 3⟧", loc, rcFinderSweep); rec.Why != rcLocNoMatch {
		t.Errorf("a line not shown: why = %q, want %q", rec.Why, rcLocNoMatch)
	}
	if _, rec := rcLocateItem("b.go:3 — x ⟦code:return nil⟧", loc, rcFinderSweep); rec.Why != rcLocNotShown {
		t.Errorf("a file not in the chunk: why = %q, want %q", rec.Why, rcLocNotShown)
	}
}

func TestSweepShownPatchSearchesOnlyUpToTheCut(t *testing.T) {
	old := rcSweepMaxFileBytes
	t.Cleanup(func() { rcSweepMaxFileBytes = old })
	patch := "@@ -1,3 +1,3 @@\n before := 1\n-x\n+cut := here\n after := 2\n"
	rcSweepMaxFileBytes = strings.Index(patch, "here") // inside the "+cut := here" line
	shown, searchable := rcSweepShownPatch(patch)
	if !strings.HasSuffix(shown, "\n... (file diff truncated)\n") {
		t.Errorf("shown = %q, want the truncation marker", shown)
	}
	loc := rcPatchLocator(map[string]string{"a.go": searchable})
	if got, _ := rcLocateItem("a.go:9 — x ⟦code: before := 1⟧", loc, rcFinderSweep); got != "a.go:1 — x" {
		t.Errorf("a line before the cut: %q, want a.go:1", got)
	}
	for _, code := range []string{"cut := here", "cut := ", "after := 2"} {
		if _, rec := rcLocateItem("a.go:9 — x ⟦code:"+code+"⟧", loc, rcFinderSweep); rec.Match != rcMatchNone {
			t.Errorf("%q, at or past the cut, matched: %+v", code, rec)
		}
	}
}

func TestDiffLocatorDropsTheCutLine(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,3 @@\n keep := 1\n-x\n+partial := li" + "\n... (diff truncated)\n"
	loc := rcDiffLocator(diff)
	if got, _ := rcLocateItem("a.go:5 — x ⟦code:keep := 1⟧", loc, rcStageQuickDraft); got != "a.go:1 — x" {
		t.Errorf("got %q, want a.go:1", got)
	}
	if _, rec := rcLocateItem("a.go:5 — x ⟦code:partial := li⟧", loc, rcStageQuickDraft); rec.Match != rcMatchNone {
		t.Errorf("the cut line matched: %+v", rec)
	}
}

// ---------------------------------------------------------------------------
// A whole review's coda

func TestLocateDraftRewritesTheIssuesList(t *testing.T) {
	files := map[string]string{"pkg/calc.go": rcLocCalc}
	loc := rcFileLocator("h", nil, nil, rcLocFiles(files))
	raw := "## Review\nThe total ignores qty ⟦code:x⟧ — see below.\n\n" + rcReviewDataMarker + "\n" +
		"INTENT_MATCH: partial\nMERGE_READY: 3\nSUMMARY: one bug\n" +
		"ISSUES:\n- pkg/calc.go:1 — example block, superseded ⟦code:\treturn total⟧\n" +
		"ISSUES:\n" +
		"- pkg/calc.go:30 — total ignores qty (severity: high) ⟦code:\ttotal := amount * rate⟧\n" +
		"- nit: pkg/calc.go:2 — the comment says fee ⟦code:// Rate is the fee rate.⟧\n" +
		"- pkg/calc.go:4 — no code given (severity: low)\n" +
		"DECISIONS:\n- [money] the rate changes ⟦code:stray⟧\n"
	got, located, recs := rcLocateDraft(raw, loc, rcFinderMain)
	if strings.Contains(got, rcCodeFieldOpen) {
		t.Errorf("a code field survived:\n%s", got)
	}
	_, issues, decisions, _, _, _ := rcParseReviewOutput(got)
	want := []string{"pkg/calc.go:7 — total ignores qty (severity: high)", "nit: pkg/calc.go:5 — the comment says fee", "pkg/calc.go:4 — no code given (severity: low)"}
	if strings.Join(issues, "\n") != strings.Join(want, "\n") {
		t.Errorf("issues =\n%s\nwant\n%s", strings.Join(issues, "\n"), strings.Join(want, "\n"))
	}
	if len(decisions) != 1 || decisions[0] != "[money] the rate changes" {
		t.Errorf("decisions = %q", decisions)
	}
	if !strings.Contains(got, "- pkg/calc.go:1 — example block, superseded\n") {
		t.Errorf("the superseded block should keep its line and lose its field:\n%s", got)
	}
	if len(recs) != 3 {
		t.Fatalf("records = %+v, want one per bullet of the last ISSUES list", recs)
	}
	// The record is found again from the bullet as the check states it:
	// tags off, and a nit marker the comment check may add.
	for issue, line := range map[string]int{"pkg/calc.go:7 — total ignores qty": 7, "pkg/calc.go:5 — the comment says fee": 5} {
		if r, ok := located.of(issue); !ok || r.Line != line {
			t.Errorf("of(%q) = %+v, %v; want line %d", issue, r, ok, line)
		}
	}
}

func TestRecordLocationsOnAllegations(t *testing.T) {
	located := rcLocated{}
	located.put("a.go:7 — x (severity: high)", rcLocRecord{Finder: rcFinderSweep, Cited: 30, Line: 7, Match: rcMatchExact})
	res := &rcChallengeResult{Allegations: []rcAllegationResult{{ID: 1, Issue: "a.go:7 — x"}, {ID: 2, Issue: "b.go:1 — y"}}}
	if n := rcRecordLocations(res, located); n != 1 {
		t.Errorf("known = %d, want 1", n)
	}
	if l := res.Allegations[0].Location; l == nil || l.Cited != 30 || l.Line != 7 || l.Finder != rcFinderSweep {
		t.Errorf("location = %+v", l)
	}
	if res.Allegations[1].Location != nil {
		t.Errorf("an unknown bullet got a location: %+v", res.Allegations[1].Location)
	}
	b, _ := json.Marshal(res.Allegations[0])
	if !strings.Contains(string(b), `"location":{"finder":"sweep","cited":30,"line":7,"match":"exact"}`) {
		t.Errorf("record JSON = %s", b)
	}
}

// ---------------------------------------------------------------------------
// From a sweep chunk to the posted line

// rcLocNew is a.go at the reviewed commit, and rcLocNewPatch its sweep patch.
const rcLocNew = "package a\n" + // 1
	"\n" + // 2
	"// f returns the total.\n" + // 3
	"func f() int {\n" + // 4
	"\ta := 1\n" + // 5
	"\tb := 3\n" + // 6
	"\tc := 4\n" + // 7
	"\treturn a + b + c\n" + // 8
	"}\n" // 9

const rcLocNewPatch = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,8 +1,9 @@\n" +
	" package a\n \n // f returns the total.\n func f() int {\n \ta := 1\n" +
	"-\tb := 2\n+\tb := 3\n+\tc := 4\n-\treturn a + b\n+\treturn a + b + c\n }\n"

// The sweep's numbers are deliberately wrong: line 1 is five lines from the
// change, and line 3 is a comment.
const rcLocSweepReply = "ISSUES:\n" +
	"- a.go:3 — the return now adds c, so f returns 8 where callers expect 4 (severity: high) ⟦code:\treturn a + b + c⟧\n" +
	"- a.go:1 — b starts at 3 instead of 2, so every total is one too high (severity: high) ⟦code:\tb := 3⟧\n"

func TestSweepChunkLocatesItsIssues(t *testing.T) {
	t.Setenv("KAI_REVIEW_FALLBACK_MODELS", "")
	prov := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		return rcTextReply(rcLocSweepReply), nil
	}}
	res := rcRunSweep(context.Background(), prov, "m", "", []string{"a.go"}, map[string]string{"a.go": rcLocNewPatch}, nil)
	want := []string{
		"a.go:8 — the return now adds c, so f returns 8 where callers expect 4 (severity: high)",
		"a.go:6 — b starts at 3 instead of 2, so every total is one too high (severity: high)",
	}
	if strings.Join(res.Issues, "\n") != strings.Join(want, "\n") {
		t.Fatalf("issues =\n%s\nwant\n%s", strings.Join(res.Issues, "\n"), strings.Join(want, "\n"))
	}
	for _, is := range res.Issues {
		r, ok := res.Located.of(is)
		if !ok || r.Finder != rcFinderSweep || r.Match != rcMatchExact || r.Cited == r.Line {
			t.Errorf("record for %q = %+v, %v", is, r, ok)
		}
	}
}

// The gate's distance rule, the nit marker and the grounded claim (where the
// inline comment lands) all read the located line. Run unlocated, the same
// bullets fail all three, so the test cannot pass by accident.
func TestLocatedSweepLineReachesTheGateTheNitMarkerAndTheComment(t *testing.T) {
	t.Setenv("KAI_REVIEW_PUBLISH_GATE", "")
	read := func(path string) ([]string, bool) { return rcLocFiles(map[string]string{"a.go": rcLocNew})("h", path) }
	repo := &rcRepo{hash: "h", changed: map[string][][2]int{"a.go": {{6, 8}}}}
	draft := "Review.\n" + rcReviewDataMarker + "\nINTENT_MATCH: partial\nMERGE_READY: 3\nSUMMARY: s\nISSUES:\n- (none)\n"
	bullets := func(located bool) []string {
		var items []string
		for _, ln := range strings.Split(rcLocSweepReply, "\n")[1:] {
			if ln != "" {
				items = append(items, strings.TrimPrefix(ln, "- "))
			}
		}
		var loc rcLocator
		if located {
			loc = rcPatchLocator(map[string]string{"a.go": rcLocNewPatch})
		}
		out, _, _ := rcLocateIssues(items, loc, rcFinderSweep)
		for i := range out {
			out[i], _ = rcSplitTags(out[i])
			out[i] = strings.TrimSpace(out[i])
		}
		return out
	}
	run := func(located bool) (issues []string, res *rcChallengeResult) {
		merged := rcMarkCommentNits(rcDraftWithSweep(draft, bullets(located)), read)
		issues = rcIssuesOf(merged)
		res = &rcChallengeResult{}
		for i, is := range issues {
			res.Allegations = append(res.Allegations, rcAllegationResult{ID: i + 1, Issue: is, Status: rcStatusSupported})
		}
		rcPublishGate(res, repo, false)
		return issues, res
	}

	issues, res := run(true)
	for _, is := range issues {
		if _, nit := rcSplitNit(is); nit {
			t.Errorf("located: %q was marked a nit", is)
		}
	}
	for _, a := range res.Allegations {
		if a.Status != rcStatusSupported {
			t.Errorf("located: the gate withheld %q: %s", a.Issue, a.Reason)
		}
	}
	lookups := map[string]string{}
	for _, is := range issues {
		c := rcGroundIssue("h", is, nil, rcLocFiles(map[string]string{"a.go": rcLocNew}))
		lookups[is[:strings.Index(is, " ")]] = c.Lookup
	}
	if !strings.Contains(lookups["a.go:8"], "→ return a + b + c") || !strings.Contains(lookups["a.go:6"], "→ b := 3") {
		t.Errorf("the claims ground on the wrong lines: %v", lookups)
	}

	// The control: with the model's own numbers, a.go:3 is a comment line and
	// becomes a nit, and a.go:1 is outside the change and is withheld.
	issues, res = run(false)
	nits, withheld := 0, 0
	for _, is := range issues {
		if _, nit := rcSplitNit(is); nit {
			nits++
		}
	}
	for _, a := range res.Allegations {
		if a.Status != rcStatusSupported {
			withheld++
		}
	}
	if nits != 1 || withheld != 1 {
		t.Errorf("unlocated control: %d nit(s), %d withheld; want 1 and 1 (issues %q)", nits, withheld, issues)
	}
}

// ---------------------------------------------------------------------------
// The saved review, as the renderer reads it
//
// The renderer that posts a review (kai-render-review, on the benchmark and in
// production) reads each finding as one line of text, "path:line — text": the
// path:line at the front places the comment and the rest is posted. So the
// located line must be the one at the front of every finding text the review
// saves, and no code field may be left in any of them. These tests run whole
// reviews whose finders cite the wrong line and check the saved JSON.

// rcPosted is the saved review's finding texts.
type rcPosted struct {
	Review string `json:"review"`
	Intent struct {
		Risks []string `json:"risks"`
	} `json:"intent"`
	Claims []struct {
		Statement string `json:"statement"`
		Lookup    string `json:"lookup"`
	} `json:"claims"`
	Challenge struct {
		Allegations []struct {
			Issue    string       `json:"issue"`
			Status   string       `json:"status"`
			Location *rcLocRecord `json:"location"`
			Original *struct {
				Issue string `json:"issue"`
			} `json:"original"`
		} `json:"allegations"`
	} `json:"challenge"`
}

// rcLeadOf is a finding text's leading "path:line", or "".
func rcLeadOf(text string) string {
	path, line, ok := rcLeadLocation(strings.TrimSpace(text))
	if !ok {
		return ""
	}
	return fmt.Sprintf("%s:%d", path, line)
}

// rcCheckPosted fails t unless every finding text in the saved review leads
// with one of want's locations, the published findings (claims, intent risks
// and the review's headings) number exactly want[loc] at each, and no code
// field's bracket is left anywhere in the JSON.
func rcCheckPosted(t *testing.T, out string, want map[string]int) rcPosted {
	t.Helper()
	var b rcPosted
	if err := json.Unmarshal([]byte(out), &b); err != nil {
		t.Fatalf("bundle: %v\n%s", err, out)
	}
	var all any
	_ = json.Unmarshal([]byte(out), &all)
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				walk(path+"."+k, x)
			}
		case []any:
			for i, x := range v {
				walk(fmt.Sprintf("%s[%d]", path, i), x)
			}
		case string:
			if strings.ContainsAny(v, "⟦⟧") {
				t.Errorf("a code field is left in %s: %q", path, v)
			}
		}
	}
	walk("bundle", all)

	posted := map[string]map[string]int{"claims": {}, "intent.risks": {}, "review": {}}
	check := func(where, text string) {
		lead := rcLeadOf(text)
		if _, ok := want[lead]; !ok {
			t.Errorf("%s leads with %q, not a located line: %q", where, lead, text)
		}
	}
	for _, c := range b.Claims {
		check("claims[].statement", c.Statement)
		check("claims[].lookup", c.Lookup)
		posted["claims"][rcLeadOf(c.Statement)]++
	}
	for _, r := range b.Intent.Risks {
		check("intent.risks[]", r)
		posted["intent.risks"][rcLeadOf(r)]++
	}
	for _, ln := range strings.Split(b.Review, "\n") {
		if h, ok := strings.CutPrefix(ln, "### "); ok {
			check("review heading", h)
			posted["review"][rcLeadOf(h)]++
		}
	}
	for _, a := range b.Challenge.Allegations {
		check("challenge.allegations[].issue", a.Issue)
		if a.Original != nil {
			check("challenge.allegations[].original.issue", a.Original.Issue)
		}
	}
	for where, got := range posted {
		for loc, n := range want {
			if got[loc] != n {
				t.Errorf("%s: %d finding(s) posted at %s, want %d (posted: %v)", where, got[loc], loc, n, got)
			}
		}
	}
	return b
}

// rcCheckLocated fails t unless finder's allegations carry location records
// moving each cited line to the line given.
func rcCheckLocated(t *testing.T, b rcPosted, finder string, moved map[int]int) {
	t.Helper()
	got := map[int]int{}
	for _, a := range b.Challenge.Allegations {
		if l := a.Location; l != nil && l.Finder == finder {
			if l.Match != rcMatchExact {
				t.Errorf("%s: %q matched %q, want exact", finder, a.Issue, l.Match)
			}
			got[l.Cited] = l.Line
		}
	}
	for cited, line := range moved {
		if got[cited] != line {
			t.Errorf("%s: line %d was located at %d, want %d (records %v)", finder, cited, got[cited], line, got)
		}
	}
}

// The seeded bugs cited on the wrong lines: calc/calc.go:2 is blank and five
// lines from the change, calc/total.go:9 is past the change.
const rcLocWrongReview = "Add now subtracts; the prose quotes it too ⟦code:\treturn a - b⟧.\n\n" + rcReviewDataMarker +
	"\nINTENT_MATCH: partial\nMERGE_READY: 2\nSUMMARY: Add subtracts and Total skips an element.\nISSUES:\n" +
	"- calc/calc.go:2 — Add subtracts b instead of adding it, so every total built on it is wrong (severity: high) ⟦code:\treturn a - b⟧\n" +
	"- calc/total.go:9 — Total ranges over xs[1:], so the first element is never added (severity: high) ⟦code:\tfor _, x := range xs[1:] {⟧\n" +
	"DECISIONS:\n"

var rcLocRight = map[string]int{"calc/calc.go:5": 1, "calc/total.go:6": 1}

// A sweep proposes both seeded bugs with the right code lines and wrong
// numbers, beside a main finder that cites them correctly. Both versions of
// each are posted, at the right line; with the model's numbers the check
// would refute the sweep's, and line 3 would be marked a nit.
func TestReviewLocatesASweepFindingCitedOnTheWrongLine(t *testing.T) {
	reply := "ISSUES:\n" +
		"- calc/calc.go:1 — Add now returns the difference of its arguments, a total-breaking regression (severity: high) ⟦code:\treturn a - b⟧\n" +
		"- calc/total.go:3 — the loop starts at the second element, skipping xs[0] (severity: high) ⟦code:\tfor _, x := range xs[1:] {⟧\n"
	f := newRcFakeModelServer(t, rcFakeScenario{Main: "review", SweepReply: reply})
	f.root = rcFakeRepo(t)
	rcFakeReviewEnv(t, f, "z-ai/glm-5.2", nil)
	out, err := rcFakeRunReview(t)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	b := rcCheckPosted(t, out, map[string]int{"calc/calc.go:5": 2, "calc/total.go:6": 2})
	rcCheckLocated(t, b, rcFinderSweep, map[int]int{1: 5, 3: 6})
	for _, a := range b.Challenge.Allegations {
		if a.Location != nil && a.Location.Finder == rcFinderSweep {
			if a.Status != rcStatusSupported {
				t.Errorf("the sweep's %q: status %q, want supported", a.Issue, a.Status)
			}
			if _, nit := rcSplitNit(a.Issue); nit {
				t.Errorf("the sweep's %q was marked a nit", a.Issue)
			}
		}
	}
}

// The main finder (and the second finder, which runs the same fake agent)
// cites both bugs on the wrong lines with the right code lines, and quotes a
// code field in its prose. The saved review posts each once, at the right
// line, with no field left anywhere.
func TestReviewLocatesTheMainFindersLines(t *testing.T) {
	f := newRcFakeModelServer(t, rcFakeScenario{Main: "review", Sweep: "none", Review: rcLocWrongReview})
	f.root = rcFakeRepo(t)
	rcFakeReviewEnv(t, f, "z-ai/glm-5.2", nil)
	out, err := rcFakeRunReview(t)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	b := rcCheckPosted(t, out, rcLocRight)
	rcCheckLocated(t, b, rcFinderMain, map[int]int{2: 5, 9: 6})
}

// The fast pass, the same way: its draft's lines are set from the diff it was
// shown before its check, and the saved review posts them there.
func TestFastPassLocatesItsLines(t *testing.T) {
	f := newRcFakeModelServer(t, rcFakeScenario{Review: rcLocWrongReview})
	f.root = rcFakeRepo(t)
	rcFakeReviewEnv(t, f, "z-ai/glm-5.2", nil)
	out, err := rcFakeRunReviewAt(t, false)
	if err != nil {
		t.Fatalf("fast review: %v", err)
	}
	if !strings.Contains(strings.Join(func() []string {
		var steps []string
		for _, c := range f.Calls() {
			steps = append(steps, c.Step)
		}
		return steps
	}(), " "), rcFakeQuickDraft) {
		t.Fatalf("no fast draft call was made: %+v", f.Calls())
	}
	b := rcCheckPosted(t, out, rcLocRight)
	rcCheckLocated(t, b, rcStageQuickDraft, map[int]int{2: 5, 9: 6})
}
