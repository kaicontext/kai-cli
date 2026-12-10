package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaicontext/kai-engine/finding"
)

func rcRiskFiles(paths ...string) []finding.DiffFile {
	out := make([]finding.DiffFile, 0, len(paths))
	for _, p := range paths {
		out = append(out, finding.DiffFile{Path: p, Added: 10, Removed: 2})
	}
	return out
}

// rcRiskFile is one changed file with its line counts and, optionally, its
// patch.
func rcRiskFile(filePath string, added, removed int, patch string) finding.DiffFile {
	return finding.DiffFile{Path: filePath, Added: added, Removed: removed, Patch: patch}
}

// rcRiskGraph is a walked graph: the changed file as its root and n files
// depending on it directly.
func rcRiskGraph(direct int) finding.Blast {
	blast := finding.Blast{Nodes: []finding.BlastNode{{File: "changed", Category: finding.CategoryChanged, Hops: 0}}}
	for i := 0; i < direct; i++ {
		blast.Nodes = append(blast.Nodes, finding.BlastNode{File: "dep", Category: finding.CategoryDirect, Hops: 1})
	}
	return blast
}

// Every level and every reason. A change is S only on evidence; with none it
// is M, and the reasons say what was missing.
func TestPreReviewRisk(t *testing.T) {
	noGraph := finding.Blast{}
	cases := []struct {
		name      string
		files     []finding.DiffFile
		blast     finding.Blast
		sensitive []string
		want      string
		reasons   []string
	}{
		{name: "no files", want: ""},

		// S: nothing that ships changes.
		{name: "tests and docs only", files: rcRiskFiles("pkg/auth/login_test.go", "docs/billing.md"), blast: noGraph,
			want: "S", reasons: []string{"tests and docs only"}},
		{name: "asciidoc is a doc", files: rcRiskFiles("guides/server.adoc"), blast: noGraph,
			want: "S", reasons: []string{"tests and docs only"}},
		{name: "styles only, even under a login path", files: rcRiskFiles("app/assets/stylesheets/login/header.scss", "public/logo.png"), blast: noGraph,
			want: "S", reasons: []string{"styles and assets only"}},
		{name: "generated and vendored only", files: rcRiskFiles("api/v1/service.pb.go", "vendor/github.com/x/y/z.go", "web/__snapshots__/app.snap"), blast: noGraph,
			want: "S", reasons: []string{"generated and vendored files only"}},
		{name: "housekeeping only", files: rcRiskFiles(".gitignore", ".github/CODEOWNERS"), blast: noGraph,
			want: "S", reasons: []string{"repository housekeeping files only"}},
		{name: "comments only", blast: noGraph,
			files: []finding.DiffFile{rcRiskFile("pkg/auth/store.go", 2, 1, "@@ -1,3 +1,4 @@\n package auth\n-// old words\n+// new words\n+// and more\n func f() {}")},
			want:  "S", reasons: []string{"comments and formatting only"}},
		{name: "formatting only", blast: noGraph,
			files: []finding.DiffFile{rcRiskFile("src/pay.ts", 4, 1, "@@ -1 +1,4 @@\n-call(a, b)\n+call(\n+  a,\n+  b\n+)")},
			want:  "S", reasons: []string{"comments and formatting only"}},
		{name: "several kinds that do not ship", blast: noGraph,
			files: []finding.DiffFile{rcRiskFile("README.md", 3, 0, ""), rcRiskFile("web/app.css", 4, 4, ""),
				rcRiskFile("lib/util.go", 1, 1, "@@ -1 +1 @@\n-// a\n+// b")},
			want: "S", reasons: []string{"only tests and docs, styles and assets, comments and formatting"}},

		// S: a small change the graph shows little depends on.
		{name: "small, nothing depends on it", files: rcRiskFiles("cmd/tool/main.go"), blast: rcRiskGraph(0),
			want: "S", reasons: []string{"small change: 12 lines of shipped code and config in 1 file", "no file depends on it directly"}},
		{name: "small, one dependent", files: rcRiskFiles("lib/topic.rb"), blast: rcRiskGraph(1),
			want: "S", reasons: []string{"small change: 12 lines of shipped code and config in 1 file", "1 file depends on it directly"}},
		{name: "small at both limits", blast: rcRiskGraph(5),
			files: []finding.DiffFile{rcRiskFile("a.ts", 10, 0, ""), rcRiskFile("b.ts", 10, 0, ""), rcRiskFile("c.ts", 5, 5, ""), rcRiskFile("c.test.ts", 300, 0, "")},
			want:  "S", reasons: []string{"small change: 30 lines of shipped code and config in 3 files", "5 files depend on it directly"}},

		// M: shipped code or config, with no evidence that it is small and contained.
		{name: "more lines than small", files: []finding.DiffFile{rcRiskFile("lib/topic.rb", 31, 0, "")}, blast: rcRiskGraph(0),
			want: "M", reasons: []string{"changes 31 lines of shipped code and config in 1 file"}},
		{name: "more files than small", files: rcRiskFiles("a.go", "b.go", "c.go", "d.go"), blast: rcRiskGraph(0),
			want: "M", reasons: []string{"changes 48 lines of shipped code and config in 4 files"}},
		{name: "large change in ordinary files", files: []finding.DiffFile{rcRiskFile("src/engine/matching.py", 900, 400, "")}, blast: noGraph,
			want: "M", reasons: []string{"changes 1300 lines of shipped code and config in 1 file"}},
		{name: "small, six dependents", files: rcRiskFiles("lib/util.go"), blast: rcRiskGraph(6),
			want: "M", reasons: []string{"changes 12 lines of shipped code and config in 1 file", "6 files depend on it directly"}},
		{name: "small, no graph", files: rcRiskFiles("lib/util.go"), blast: noGraph,
			want: "M", reasons: []string{"changes 12 lines of shipped code and config in 1 file", "no dependency graph to show what depends on it"}},
		{name: "small, a language the graph does not resolve", files: rcRiskFiles("src/engine/matching.py"), blast: rcRiskGraph(0),
			want: "M", reasons: []string{"changes 12 lines of shipped code and config in 1 file", "the graph does not resolve dependents of .py files"}},
		{name: "small, no extension", files: rcRiskFiles("Makefile"), blast: rcRiskGraph(0),
			want: "M", reasons: []string{"changes 12 lines of shipped code and config in 1 file", "the graph does not resolve dependents of files with no extension"}},
		{name: "small config only", files: rcRiskFiles("config/limits.yaml"), blast: rcRiskGraph(0),
			want: "M", reasons: []string{"changes 12 lines of shipped code and config in 1 file", "config has no dependents in the graph to bound its reach"}},
		{name: "small config with code", files: rcRiskFiles("config/limits.yaml", "lib/limits.go"), blast: rcRiskGraph(0),
			want: "M", reasons: []string{"changes 24 lines of shipped code and config in 2 files", "changes config with code"}},
		{name: "dependencies", files: rcRiskFiles("go.mod", "go.sum", "main.go"), blast: rcRiskGraph(0),
			want: "M", reasons: []string{"changes dependencies"}},
		{name: "a lockfile's length is not size", files: []finding.DiffFile{rcRiskFile("package-lock.json", 4000, 3900, "")}, blast: rcRiskGraph(40),
			want: "M", reasons: []string{"changes dependencies", "40 files depend on it directly"}},
		{name: "ci", files: rcRiskFiles(".github/workflows/ci.yml"), blast: noGraph,
			want: "M", reasons: []string{"changes CI or the build"}},
		{name: "helm chart", files: rcRiskFiles("infra/helm/terminal/values.yaml"), blast: noGraph,
			want: "M", reasons: []string{"changes deploy config"}},
		{name: "terraform", files: rcRiskFiles("infra/terraform/main.tf"), blast: noGraph, want: "M", reasons: []string{"changes deploy config"}},
		{name: "deploy dir", files: rcRiskFiles("deploy/gvisor/Dockerfile"), blast: noGraph,
			want: "M", reasons: []string{"changes deploy config", "changes CI or the build"}},
		{name: "30 direct dependents", files: rcRiskFiles("lib/util.go"), blast: rcRiskGraph(30),
			want: "M", reasons: []string{"changes 12 lines of shipped code and config in 1 file", "30 files depend on it directly"}},
		{name: "31 direct dependents", files: rcRiskFiles("lib/util.go"), blast: rcRiskGraph(31),
			want: "M", reasons: []string{"31 files depend on it directly"}},
		{name: "reaches fallback", files: rcRiskFiles("lib/util.go"), blast: finding.Blast{Reaches: 101},
			want: "M", reasons: []string{"reached from 101 places"}},
		{name: "medium reason and not small", files: []finding.DiffFile{rcRiskFile("lib/util.go", 200, 0, "")}, blast: rcRiskGraph(31),
			want: "M", reasons: []string{"31 files depend on it directly", "changes 200 lines of shipped code and config in 1 file"}},
		{name: "large, few dependents", files: []finding.DiffFile{rcRiskFile("lib/util.go", 501, 0, "")}, blast: rcRiskGraph(3),
			want: "M", reasons: []string{"changes 501 lines of shipped code and config in 1 file"}},
		{name: "author is not auth", files: rcRiskFiles("pkg/author.go"), blast: rcRiskGraph(0), want: "S"},
		{name: "session is not auth", files: rcRiskFiles("ui/terminal/packages/session-titles/list.tsx"), blast: rcRiskGraph(0), want: "S"},
		{name: "a directive is not a comment", blast: rcRiskGraph(0),
			files: []finding.DiffFile{rcRiskFile("pkg/sys/linux.py", 1, 1, "@@ -1 +1 @@\n-# type: ignore\n+# plain words")},
			want:  "M"},
		{name: "a build constraint is not a comment", blast: noGraph,
			files: []finding.DiffFile{rcRiskFile("pkg/sys/linux.go", 1, 0, "@@ -1 +1,2 @@\n+//go:build linux\n package sys")},
			want:  "M"},
		{name: "indentation is not formatting in Python", blast: noGraph,
			files: []finding.DiffFile{rcRiskFile("job.py", 1, 1, "@@ -2 +2 @@\n-        done()\n+    done()")},
			want:  "M"},
		{name: "a string's spacing is not formatting", blast: noGraph,
			files: []finding.DiffFile{rcRiskFile("msg.go", 1, 1, "@@ -2 +2 @@\n-	s := \"a b\"\n+	s := \"ab\"")},
			want:  "M"},
		{name: "a cut patch is not read as comments", blast: noGraph,
			files: []finding.DiffFile{rcRiskFile("big.go", 1, 0, "@@ -1 +1,2 @@\n+// words\n"+rcPatchCutNote)},
			want:  "M"},
		{name: "a patch that does not account for every line", blast: noGraph,
			files: []finding.DiffFile{rcRiskFile("big.go", 9, 0, "@@ -1 +1,2 @@\n+// words")},
			want:  "M"},

		// L: a sensitive area, a path the repository marks, or large and widely used.
		{name: "auth path", files: rcRiskFiles("services/keycloak/authz/policy.java"), blast: noGraph, want: "L", reasons: []string{"touches auth"}},
		{name: "sql file", files: rcRiskFiles("db/2026_add_column.sql"), blast: noGraph, want: "L", reasons: []string{"touches migrations"}},
		{name: "billing word", files: rcRiskFiles("src/billing/invoice_total.ts"), blast: noGraph, want: "L", reasons: []string{"touches billing"}},
		{name: "high beats medium", files: rcRiskFiles("go.mod", "pkg/auth/store.go"), blast: noGraph,
			want: "L", reasons: []string{"touches auth", "changes dependencies"}},
		{name: "deploy config with auth", files: rcRiskFiles("infra/helm/auth/values.yaml"), blast: noGraph,
			want: "L", reasons: []string{"touches auth", "changes deploy config"}},
		{name: "repository sensitive path", files: rcRiskFiles("src/engine/matching.py"), blast: noGraph, sensitive: []string{"src/engine/matching.py"},
			want: "L", reasons: []string{"touches a path the repository marks sensitive"}},
		{name: "a test under a sensitive path", files: rcRiskFiles("src/engine/matching_test.py"), blast: noGraph, sensitive: []string{"src/engine/matching_test.py"},
			want: "S", reasons: []string{"tests and docs only"}},
		{name: "a generated file under a sensitive path", files: rcRiskFiles("src/engine/orders.pb.go"), blast: noGraph, sensitive: []string{"src/engine/orders.pb.go"},
			want: "L", reasons: []string{"touches a path the repository marks sensitive"}},
		{name: "large and widely depended on", files: []finding.DiffFile{rcRiskFile("lib/util.go", 400, 200, "")}, blast: rcRiskGraph(31),
			want: "L", reasons: []string{"large change: 600 lines of shipped code and config in 1 file", "31 files depend on it directly"}},
		{name: "a renamed file is read at its new path", files: rcRiskFiles("pkg/{util => auth}/store.go"), blast: noGraph,
			want: "L", reasons: []string{"touches auth"}},
	}
	for _, c := range cases {
		got := rcPreReviewRisk(c.files, c.blast, c.sensitive)
		if got.Level != c.want {
			t.Errorf("%s: risk %s, want %q", c.name, got, c.want)
			continue
		}
		if c.reasons != nil && strings.Join(got.Reasons, "; ") != strings.Join(c.reasons, "; ") {
			t.Errorf("%s: reasons %q, want %q", c.name, got.Reasons, c.reasons)
		}
		if got.Level != "" && len(got.Reasons) == 0 {
			t.Errorf("%s: rated %s with no reason", c.name, got.Level)
		}
	}
}

func TestRiskPath(t *testing.T) {
	for numstat, want := range map[string]string{
		"lib/a.go":                    "lib/a.go",
		"old.go => new.go":            "new.go",
		"pkg/{util => auth}/store.go": "pkg/auth/store.go",
		"pkg/{ => auth}/store.go":     "pkg/auth/store.go",
		"pkg/{auth => }/store.go":     "pkg/store.go",
	} {
		if got := rcRiskPath(numstat); got != want {
			t.Errorf("rcRiskPath(%q) = %q, want %q", numstat, got, want)
		}
	}
}

// A change rated S runs on KAI_REVIEW_PROFILE_LOW_RISK; anything else, or any
// change when it is unset, on KAI_REVIEW_PROFILE.
func TestLoadProfileForRisk(t *testing.T) {
	dir := t.TempDir()
	write := func(name, model string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(`{"stages":{"main":{"model":"`+model+`"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	strong, cheap := write("strong.json", "claude-sonnet-5-5"), write("cheap.json", "zai-org/GLM-5.3-Flash")
	t.Setenv("GITHUB_REPOSITORY_FULLNAME", "acme/app")
	t.Setenv("KAI_REVIEW_PROFILE", strong)
	defer func() { rcActiveProfile = nil }()

	check := func(risk rcRisk, want string) {
		t.Helper()
		if err := rcLoadProfileForRisk("main", risk); err != nil {
			t.Fatal(err)
		}
		if got := rcStageModel(rcStageMain, "default"); got != want {
			t.Errorf("risk %q: main runs on %s, want %s", risk.Level, got, want)
		}
	}

	check(rcRisk{Level: "S"}, "claude-sonnet-5-5") // no low-risk profile named
	t.Setenv("KAI_REVIEW_PROFILE_LOW_RISK", cheap)
	check(rcRisk{Level: "S"}, "zai-org/GLM-5.3-Flash")
	check(rcRisk{Level: "M"}, "claude-sonnet-5-5")
	check(rcRisk{Level: "L"}, "claude-sonnet-5-5")
	check(rcRisk{}, "claude-sonnet-5-5") // no file list: not rated, not routed

	// The job can route more levels to the low-risk profile.
	t.Setenv("KAI_REVIEW_LOW_RISK_LEVELS", "S, m")
	check(rcRisk{Level: "S"}, "zai-org/GLM-5.3-Flash")
	check(rcRisk{Level: "M"}, "zai-org/GLM-5.3-Flash")
	check(rcRisk{Level: "L"}, "claude-sonnet-5-5")
	check(rcRisk{}, "claude-sonnet-5-5")
	t.Setenv("KAI_REVIEW_LOW_RISK_LEVELS", "")

	t.Setenv("KAI_REVIEW_PROFILE_LOW_RISK", filepath.Join(dir, "missing.json"))
	if err := rcLoadProfileForRisk("main", rcRisk{Level: "S"}); err == nil {
		t.Error("a missing low-risk profile loaded without an error")
	}
}

// A small profile takes the levels in KAI_REVIEW_SMALL_LEVELS (default S) ahead
// of the low-risk profile, so S can run small while M runs low-risk.
func TestLoadProfileForRiskSmall(t *testing.T) {
	dir := t.TempDir()
	write := func(name, model string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(`{"stages":{"main":{"model":"`+model+`"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Setenv("GITHUB_REPOSITORY_FULLNAME", "acme/app")
	t.Setenv("KAI_REVIEW_PROFILE", write("high.json", "deep"))
	t.Setenv("KAI_REVIEW_PROFILE_LOW_RISK", write("low.json", "mid"))
	t.Setenv("KAI_REVIEW_LOW_RISK_LEVELS", "S,M")
	defer func() { rcActiveProfile = nil }()

	check := func(level, want string) {
		t.Helper()
		if err := rcLoadProfileForRisk("main", rcRisk{Level: level}); err != nil {
			t.Fatal(err)
		}
		if got := rcStageModel(rcStageMain, "default"); got != want {
			t.Errorf("risk %q: main runs on %s, want %s", level, got, want)
		}
	}
	check("S", "mid") // no small profile named: unchanged
	t.Setenv("KAI_REVIEW_PROFILE_SMALL", write("small.json", "tiny"))
	check("S", "tiny")
	check("M", "mid")
	check("L", "deep")
	check("", "deep")
	t.Setenv("KAI_REVIEW_SMALL_LEVELS", "s, m")
	check("M", "tiny")
	check("L", "deep")
	t.Setenv("KAI_REVIEW_PROFILE_SMALL", filepath.Join(dir, "missing.json"))
	if err := rcLoadProfileForRisk("main", rcRisk{Level: "S"}); err == nil {
		t.Error("a missing small profile loaded without an error")
	}
}
