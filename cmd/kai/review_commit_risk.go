package main

// Risk routing: a low-risk change is reviewed on a cheaper review profile.
//
// The review job can name two profiles: KAI_REVIEW_PROFILE for every change and
// KAI_REVIEW_PROFILE_LOW_RISK for a change rated at one of the levels in
// KAI_REVIEW_LOW_RISK_LEVELS (default S) before the review starts. The rating has to come before any model runs, so it is the part of
// kai-server's risk label (kailab-control/internal/api/review_size_risk.go,
// changeRisk) that reads only the change: where it lands, what it changes,
// how much of it ships and how many files depend on it directly. Since
// 2026-12-10 the two differ: changeRisk still rates S whatever trips no rule. The server's label also reads the
// review's own decisions ("Decision: [money] ..."), which do not exist yet; a
// change this rates S can still be labelled M or L on the published review.
//
// Benchmarked 2026-11-05 on the Martian bench (50 PRs, saved judge verdicts):
// 20 of 50 PRs rate S; reviewing those on the hybrid profile (run50's Sonnet
// finder and Opus rank, the fact-check, second finder and second sweep on
// Doubleword) and the rest on run50 scored Opus-judge F1 53.6 against 56.4 for
// run50 everywhere, at about $2.22 a review against $2.90.
//
// 2026-11-06: deploy config (Helm, k8s, Terraform, deploy/) rates M instead of
// L, and "session" no longer counts as auth. Re-rated, the first 81 production
// reviews go from 43 S / 11 M / 27 L to 43 S / 27 M / 11 L. With the job routing
// M to the low-risk profile too (KAI_REVIEW_LOW_RISK_LEVELS=S,M), that is about
// $1.58 a review against $2.24; the bench scored routing S and M that way at
// Opus-judge F1 52.2.
//
// 2026-12-10: S is no longer what remains when no rule fires. Under that rule
// a change rated S for tripping no path word, whatever its size: 20 of the 50
// bench PRs rated S, with a median of 220 changed lines and 17 of the bench's
// 66 High or Critical known defects among them, and 231 of 300 recent
// kaicontext PRs did (43 of those over 500 lines). A customer's open-weight
// org had 9 of 21 Auto reviews in six hours run on the lightest set. S now
// needs evidence (rcPreReviewRisk); without it a change to shipped code is M.
// Re-rated, the bench goes from 20 S / 12 M / 18 L to 4 S / 26 M / 20 L, and
// the 4 S carry 1 High defect. Routed from saved Opus verdicts the F1 is
// unchanged within the bench's 4 to 5 point run-to-run swing (free sets 49.0
// to 49.7 and 52.5 to 51.2; open sets on 20 PRs 52.4 to 50.0; S and M on
// hybrid, L on run50, 52.2 to 51.5), so this is a safer rating, not a
// measured better score. No review has been run on it.

import (
	"fmt"
	"path"
	"strings"

	"github.com/kaicontext/kai-engine/finding"
)

// rcRiskMediumDirect mirrors the server's riskMediumDirect: more files than
// this depending on a changed file directly makes the change M.
const rcRiskMediumDirect = 30

// rcRiskMediumReaches mirrors riskMediumReachesFallback, used when the blast
// radius has no node list.
const rcRiskMediumReaches = 100

var rcRiskLockfiles = map[string]bool{
	"go.sum": true, "package-lock.json": true, "yarn.lock": true, "pnpm-lock.yaml": true,
	"cargo.lock": true, "poetry.lock": true, "gemfile.lock": true, "composer.lock": true, "uv.lock": true,
}

var rcRiskManifests = map[string]bool{
	"go.mod": true, "package.json": true, "cargo.toml": true, "pyproject.toml": true, "gemfile": true,
	"pom.xml": true, "build.gradle": true, "build.gradle.kts": true, "composer.json": true, "setup.py": true,
}

// rcRiskAreas are the server's sensitiveAreas: a changed file whose path names
// one makes the change L. Matched against whole path words.
//
// 2026-11-06: "session" and "sessions" are no longer auth words. In the first
// 81 production reviews they matched UI packages and a session-titles backfill
// script, never authentication.
var rcRiskAreas = map[string]string{
	"auth": "auth", "authn": "auth", "authz": "auth", "oauth": "auth", "login": "auth",
	"permission": "auth", "permissions": "auth", "rbac": "auth", "acl": "auth", "sso": "auth",
	"billing": "billing", "payment": "billing", "payments": "billing", "stripe": "billing", "invoice": "billing",
	"invoices": "billing", "pricing": "billing", "credits": "billing", "subscription": "billing", "subscriptions": "billing",
	"migration": "migrations", "migrations": "migrations", "schema": "migrations",
}

// rcRiskDeployWords name deploy configuration: a changed file whose path names
// one makes the change M, like a CI change. They made a change L until
// 2026-11-06; in the first 81 production reviews Helm charts alone put 13 of
// 27 L reviews there, routine chart edits that run50's review did not need.
var rcRiskDeployWords = map[string]bool{
	"terraform": true, "k8s": true, "kubernetes": true, "helm": true, "deploy": true,
}

// rcRisk is a pre-review risk level, S, M or L, with what set it. Level is ""
// when the change has no file list to read.
type rcRisk struct {
	Level   string
	Reasons []string
}

func (r rcRisk) String() string {
	if len(r.Reasons) == 0 {
		return r.Level
	}
	return r.Level + " (" + strings.Join(r.Reasons, ", ") + ")"
}

// rcRiskTestOrDoc mirrors the server's isTestOrDoc: a file that cannot change
// what ships.
func rcRiskTestOrDoc(p string) bool {
	l := strings.ToLower(p)
	base := path.Base(l)
	switch {
	case strings.HasSuffix(base, "_test.go"), strings.Contains(base, ".test."), strings.Contains(base, ".spec."),
		strings.HasSuffix(base, "_test.py"), strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py"),
		strings.HasSuffix(base, "_spec.rb"), strings.HasSuffix(base, "_test.rb"),
		strings.HasSuffix(base, "_test.exs"), rcRiskCamelTest(path.Base(p)):
		return true
	case strings.HasSuffix(base, ".md"), strings.HasSuffix(base, ".rst"), strings.HasSuffix(base, ".mdx"):
		return true
	}
	for _, seg := range strings.Split(path.Dir(l), "/") {
		switch {
		case seg == "docs" || seg == "doc" || seg == "documentation" || strings.HasPrefix(seg, "docs-") || strings.HasPrefix(seg, "docs_"):
			return true
		case seg == "test" || seg == "tests" || seg == "__tests__" || seg == "testdata":
			return true
		case (seg == "spec" || seg == "specs") && strings.HasSuffix(base, ".rb"):
			return true
		}
	}
	return false
}

// rcRiskCamelTest reports FooTest.java, InvoiceTests.cs, LedgerSpec.scala.
func rcRiskCamelTest(base string) bool {
	ext := path.Ext(base)
	switch strings.ToLower(ext) {
	case ".java", ".kt", ".cs", ".swift", ".php", ".scala":
	default:
		return false
	}
	name := strings.TrimSuffix(base, ext)
	return strings.HasSuffix(name, "Test") || strings.HasSuffix(name, "Tests") || strings.HasSuffix(name, "Spec")
}

// What a changed file is, for the rating. Only code and config can change
// what the product does; the rest are the kinds a change can consist of and
// still rate S.
const (
	rcRiskKindTestDoc   = "tests and docs"
	rcRiskKindGenerated = "generated and vendored files"
	rcRiskKindAsset     = "styles and assets"
	rcRiskKindHouse     = "repository housekeeping files"
	rcRiskKindInert     = "comments and formatting"
	rcRiskKindConfig    = "config"
	rcRiskKindCode      = "code"
)

// rcRiskSmall is the most shipped code a change can touch and still rate S:
// changed lines (added plus removed) and files. Small is a quarter of the
// server's size S (100 lines, 5 files): size S says how much there is to
// read, this says the lightest set is enough to read it.
const (
	rcRiskSmallLines = 30
	rcRiskSmallFiles = 3
)

// rcRiskFewDirect is the most files that can depend directly on a small
// change for it to rate S. Production reviews had a median of 4 direct
// dependents (review_size_risk.go, 2026-10-13).
const rcRiskFewDirect = 5

// rcRiskLarge mirrors the server's size L: more shipped lines or files than
// this is a large change.
const (
	rcRiskLargeLines = 500
	rcRiskLargeFiles = 20
)

// rcRiskGraphExts are the languages the graph resolves dependents for. A
// change in any other language has an empty blast radius whatever depends on
// it: on the Martian bench every Java change (10 PRs) and every Python-only
// change (9 PRs) reached nothing, while Go, TypeScript, JavaScript and Ruby
// changes reached their importers. Zero dependents is evidence of a small
// blast radius only for these.
var rcRiskGraphExts = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true, ".rb": true,
}

var rcRiskAssetExts = map[string]bool{
	".css": true, ".scss": true, ".sass": true, ".less": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".svg": true, ".ico": true, ".webp": true, ".avif": true,
	".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".eot": true,
	".mp3": true, ".mp4": true, ".webm": true, ".wav": true, ".pdf": true,
}

var rcRiskConfigExts = map[string]bool{
	".json": true, ".yaml": true, ".yml": true, ".toml": true, ".ini": true, ".cfg": true, ".conf": true,
	".env": true, ".properties": true, ".xml": true, ".plist": true,
}

// rcRiskHouseFiles say how the repository is kept, not what it builds.
var rcRiskHouseFiles = map[string]bool{
	".gitignore": true, ".gitattributes": true, ".editorconfig": true, ".dockerignore": true, ".kaiignore": true,
	".prettierignore": true, ".eslintignore": true, ".npmignore": true,
	"license": true, "license.txt": true, "notice": true, "codeowners": true, "authors": true,
}

// rcRiskPath is the path a numstat line names. A rename is written
// "old => new" or "dir/{old => new}/file"; the rating reads the new path.
func rcRiskPath(filePath string) string {
	if !strings.Contains(filePath, " => ") {
		return filePath
	}
	if open, end := strings.Index(filePath, "{"), strings.Index(filePath, "}"); open >= 0 && end > open {
		if parts := strings.SplitN(filePath[open+1:end], " => ", 2); len(parts) == 2 {
			return path.Clean(filePath[:open] + parts[1] + filePath[end+1:])
		}
	}
	return filePath[strings.Index(filePath, " => ")+len(" => "):]
}

// rcRiskGenerated reports a file a tool wrote or a copy of somebody else's
// code: a reviewer reads the source it came from, which is in the change too
// when it matters. Lockfiles are not here: they are a dependency change.
func rcRiskGenerated(filePath string) bool {
	lower := strings.ToLower(filePath)
	base := path.Base(lower)
	for _, seg := range strings.Split(path.Dir(lower), "/") {
		switch seg {
		case "vendor", "node_modules", "third_party", "__snapshots__", "__generated__":
			return true
		}
	}
	switch {
	case strings.HasSuffix(base, ".pb.go"), strings.HasSuffix(base, "_pb2.py"), strings.HasSuffix(base, "_pb2_grpc.py"),
		strings.HasSuffix(base, ".pb.ts"), strings.HasSuffix(base, ".gen.go"), strings.HasSuffix(base, ".snap"),
		strings.HasSuffix(base, ".min.js"), strings.HasSuffix(base, ".min.css"), strings.HasSuffix(base, ".map"),
		strings.HasPrefix(base, "zz_generated"), strings.Contains(base, ".generated."), strings.Contains(base, "_generated."):
		return true
	}
	return false
}

// rcRiskKind says what a changed file is.
func rcRiskKind(filePath string) string {
	lower := strings.ToLower(filePath)
	base := path.Base(lower)
	ext := path.Ext(base)
	switch {
	case rcRiskTestOrDoc(filePath), ext == ".adoc", ext == ".asciidoc":
		return rcRiskKindTestDoc
	case rcRiskLockfiles[base] || rcRiskManifests[base]:
		return rcRiskKindConfig
	case rcRiskGenerated(filePath):
		return rcRiskKindGenerated
	case rcRiskAssetExts[ext]:
		return rcRiskKindAsset
	case rcRiskHouseFiles[base]:
		return rcRiskKindHouse
	case rcRiskConfigExts[ext] || strings.HasPrefix(base, ".env"):
		return rcRiskKindConfig
	}
	return rcRiskKindCode
}

// Comment syntax by extension, for rcRiskInertPatch. A file in neither set
// is never read as comments only.
var (
	rcRiskSlashComments = map[string]bool{
		".go": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true,
		".java": true, ".kt": true, ".kts": true, ".scala": true, ".swift": true, ".cs": true, ".rs": true,
		".c": true, ".h": true, ".cc": true, ".cpp": true, ".cxx": true, ".hpp": true, ".php": true, ".dart": true, ".proto": true,
	}
	rcRiskHashComments = map[string]bool{
		".py": true, ".rb": true, ".sh": true, ".bash": true, ".zsh": true, ".yaml": true, ".yml": true, ".toml": true,
		".ex": true, ".exs": true, ".pl": true, ".char": true, ".tf": true,
	}
)

// rcRiskReformattable reports a language where a change that differs only in
// whitespace outside string literals is formatting: the brace languages and
// JSON. Not Python, YAML or a Makefile, where indentation is syntax, and not
// a language this file does not know.
func rcRiskReformattable(ext string) bool { return rcRiskSlashComments[ext] || ext == ".json" }

// rcRiskCommentLine reports whether a changed line is blank or only a
// comment. A comment that instructs a tool is code: a Go directive
// (//go:build, //go:embed, // +build), a shebang, a linter or type-checker
// switch.
func rcRiskCommentLine(line, ext string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return true
	}
	low := strings.ToLower(trimmed)
	for _, directive := range []string{"//go:", "// +build", "//nolint", "//lint:", "#!", "# type:", "# noqa", "# pragma", "# pylint:", "# mypy:", "# rubocop:", "# frozen_string_literal", "# syntax="} {
		if strings.HasPrefix(low, directive) {
			return false
		}
	}
	for _, directive := range []string{"eslint-", "@ts-", "prettier-ignore", "istanbul ignore", "c8 ignore", "biome-ignore", "webpack", "@vite-ignore", "@jsx", "sourcemappingurl"} {
		if strings.Contains(low, directive) {
			return false
		}
	}
	switch {
	case rcRiskSlashComments[ext]:
		if strings.HasPrefix(trimmed, "//") {
			return true
		}
		// A block comment's lines: its opening, a "* text" continuation and
		// its close. A continuation is read as one only with the space, so
		// "*ptr = 0" and "*/ x()" stay code.
		if strings.HasPrefix(trimmed, "/*") {
			return !strings.Contains(trimmed, "*/") || strings.HasSuffix(trimmed, "*/")
		}
		return trimmed == "*" || trimmed == "*/" || strings.HasPrefix(trimmed, "* ")
	case rcRiskHashComments[ext]:
		return strings.HasPrefix(trimmed, "#")
	}
	return false
}

// rcRiskSquash is a side of a patch with the whitespace outside string
// literals removed, so two sides that differ only in wrapping, indentation
// and spacing are equal.
func rcRiskSquash(lines []string) string {
	var squashed strings.Builder
	var quote rune
	escaped := false
	for _, line := range lines {
		for _, char := range line {
			switch {
			case quote != 0:
				squashed.WriteRune(char)
				if escaped {
					escaped = false
				} else if char == '\\' {
					escaped = true
				} else if char == quote {
					quote = 0
				}
			case char == '"' || char == '\'' || char == '`':
				quote = char
				squashed.WriteRune(char)
			case char == ' ' || char == '\t' || char == '\r':
			default:
				squashed.WriteRune(char)
			}
		}
		// A line break inside a literal is kept; outside one it is spacing.
		if quote != 0 {
			squashed.WriteRune('\n')
		}
	}
	return squashed.String()
}

// rcRiskInertPatch reports whether a file's whole change is comments, blank
// lines or formatting, read from its patch. It answers no whenever it cannot
// see the whole change: no patch (a binary file, a rename, a diff too large
// to keep) or one that was cut.
func rcRiskInertPatch(file finding.DiffFile) bool {
	if file.Added+file.Removed == 0 || strings.TrimSpace(file.Patch) == "" ||
		strings.Contains(file.Patch, rcPatchCutNote) || strings.Contains(file.Patch, rcPatchOmittedNote) {
		return false
	}
	ext := strings.ToLower(path.Ext(rcRiskPath(file.Path)))
	var added, removed []string
	for _, line := range strings.Split(file.Patch, "\n") {
		switch {
		case strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---"):
			// A file header, where a caller left one in.
		case strings.HasPrefix(line, "+"):
			added = append(added, line[1:])
		case strings.HasPrefix(line, "-"):
			removed = append(removed, line[1:])
		}
	}
	// The patch has to account for every line numstat counted.
	if len(added) != file.Added || len(removed) != file.Removed {
		return false
	}
	comments := true
	for _, changedLine := range append(append([]string{}, added...), removed...) {
		if !rcRiskCommentLine(changedLine, ext) {
			comments = false
			break
		}
	}
	if comments {
		return true
	}
	return rcRiskReformattable(ext) && rcRiskSquash(added) == rcRiskSquash(removed)
}

func rcRiskPlural(count int, one, many string) string {
	if count == 1 {
		return fmt.Sprintf("%d %s", count, one)
	}
	return fmt.Sprintf("%d %s", count, many)
}

// rcPreReviewRisk rates a change from what is known before any model runs:
// its file list, line counts and patches, the blast radius, and the changed
// paths the repository's own review rules mark sensitive (rcSensitiveOf).
//
// L: a changed file is in a sensitive area (auth, billing, migrations, a
// .sql file), is under one of the repository's sensitive_paths, or the change
// is large and widely depended on at once.
//
// S needs evidence that the change is low risk, one of:
//   - nothing that ships changes: every file is a test, a doc, generated or
//     vendored, a stylesheet or asset, a housekeeping file, or changes only
//     comments and formatting;
//   - what ships changes by at most rcRiskSmallLines lines in rcRiskSmallFiles
//     files, all of it code in a language the graph resolves, with at most
//     rcRiskFewDirect files depending on it directly.
//
// Everything else is M: a change to shipped code or config that is not shown
// to be small and contained. Until 2026-12-10 S was what remained when no
// rule fired, so a 1,000-line change to core logic in ordinarily named files
// rated S and ran on the lightest set.
//
// Every level carries its reasons, S included.
func rcPreReviewRisk(files []finding.DiffFile, blast finding.Blast, sensitive []string) rcRisk {
	if len(files) == 0 {
		return rcRisk{}
	}
	var high, medium []string
	seen := map[string]bool{}
	note := func(list *[]string, s string) {
		if !seen[s] {
			seen[s] = true
			*list = append(*list, s)
		}
	}
	sensitiveSet := map[string]bool{}
	for _, filePath := range sensitive {
		sensitiveSet[filePath] = true
	}

	// What ships: the code and config files whose change is more than
	// comments and formatting.
	var kinds []string // the kinds of file that do not ship, in first-seen order
	kindSeen := map[string]bool{}
	ships := false
	shippedLines, shippedFiles, codeFiles, configFiles := 0, 0, 0, 0
	graphCovers := true
	uncovered := ""
	for _, file := range files {
		filePath := rcRiskPath(file.Path)
		kind := rcRiskKind(filePath)
		if (kind == rcRiskKindCode || kind == rcRiskKindConfig) && rcRiskInertPatch(file) {
			kind = rcRiskKindInert
		}
		if kind != rcRiskKindCode && kind != rcRiskKindConfig {
			if !kindSeen[kind] {
				kindSeen[kind] = true
				kinds = append(kinds, kind)
			}
			// A test, a doc or a comment under a sensitive path changes
			// nothing there. The repository's own sensitive_paths are its
			// maintainers' words, and count for anything but a test or doc.
			if kind != rcRiskKindTestDoc && kind != rcRiskKindInert && (sensitiveSet[filePath] || sensitiveSet[file.Path]) {
				note(&high, "touches a path the repository marks sensitive")
			}
			continue
		}
		ships = true
		lower := strings.ToLower(filePath)
		base := path.Base(lower)
		ext := path.Ext(base)
		// A lockfile is a dependency change whatever its length: it is
		// generated, and says nothing about how much there is to review.
		switch {
		case rcRiskLockfiles[base]:
		case kind == rcRiskKindCode:
			shippedFiles++
			shippedLines += file.Added + file.Removed
			codeFiles++
			if !rcRiskGraphExts[ext] {
				graphCovers = false
				if uncovered == "" {
					uncovered = ext
				}
			}
		default:
			shippedFiles++
			shippedLines += file.Added + file.Removed
			configFiles++
		}
		if sensitiveSet[filePath] || sensitiveSet[file.Path] {
			note(&high, "touches a path the repository marks sensitive")
		}
		if strings.HasSuffix(base, ".sql") {
			note(&high, "touches migrations")
		}
		for _, word := range strings.FieldsFunc(lower, func(char rune) bool { return char == '/' || char == '_' || char == '-' || char == '.' }) {
			if area, ok := rcRiskAreas[word]; ok {
				note(&high, "touches "+area)
			}
			if rcRiskDeployWords[word] {
				note(&medium, "changes deploy config")
			}
		}
		if rcRiskManifests[base] || rcRiskLockfiles[base] || (strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt")) {
			note(&medium, "changes dependencies")
		}
		if strings.HasPrefix(lower, ".github/workflows/") || base == ".gitlab-ci.yml" || base == "dockerfile" {
			note(&medium, "changes CI or the build")
		}
	}

	if !ships {
		if len(high) > 0 {
			return rcRisk{Level: "L", Reasons: high}
		}
		if len(kinds) == 1 {
			return rcRisk{Level: "S", Reasons: []string{kinds[0] + " only"}}
		}
		return rcRisk{Level: "S", Reasons: []string{"only " + strings.Join(kinds, ", ")}}
	}

	// Reach. direct is -1 when the blast radius has no node list.
	direct, wide := -1, false
	if len(blast.Nodes) > 0 {
		direct = 0
		for _, node := range blast.Nodes {
			if node.Hops == 1 {
				direct++
			}
		}
		if direct > rcRiskMediumDirect {
			wide = true
			note(&medium, fmt.Sprintf("%d files depend on it directly", direct))
		}
	} else if blast.Reaches > rcRiskMediumReaches {
		wide = true
		note(&medium, fmt.Sprintf("reached from %d places", blast.Reaches))
	}

	size := fmt.Sprintf("changes %s of shipped code and config in %s",
		rcRiskPlural(shippedLines, "line", "lines"), rcRiskPlural(shippedFiles, "file", "files"))
	large := shippedLines > rcRiskLargeLines || shippedFiles > rcRiskLargeFiles
	small := shippedLines <= rcRiskSmallLines && shippedFiles <= rcRiskSmallFiles

	switch {
	case len(high) > 0:
		return rcRisk{Level: "L", Reasons: append(high, medium...)}
	case large && wide:
		// Either alone is M. Together, a lot of shipped code changed under
		// a lot of callers.
		return rcRisk{Level: "L", Reasons: append([]string{"large change: " + strings.TrimPrefix(size, "changes ")}, medium...)}
	case len(medium) > 0:
		if !small {
			medium = append(medium, size)
		}
		return rcRisk{Level: "M", Reasons: medium}
	case !small:
		return rcRisk{Level: "M", Reasons: []string{size}}
	}

	// A small change to what ships. It is S only when the graph shows that
	// little depends on it.
	small1 := "small change: " + strings.TrimPrefix(size, "changes ")
	switch {
	case configFiles > 0 && codeFiles == 0:
		return rcRisk{Level: "M", Reasons: []string{size, "config has no dependents in the graph to bound its reach"}}
	case configFiles > 0:
		return rcRisk{Level: "M", Reasons: []string{size, "changes config with code"}}
	case direct < 0:
		return rcRisk{Level: "M", Reasons: []string{size, "no dependency graph to show what depends on it"}}
	case !graphCovers:
		what := uncovered + " files"
		if uncovered == "" {
			what = "files with no extension"
		}
		return rcRisk{Level: "M", Reasons: []string{size, "the graph does not resolve dependents of " + what}}
	case direct > rcRiskFewDirect:
		return rcRisk{Level: "M", Reasons: []string{size, fmt.Sprintf("%d files depend on it directly", direct)}}
	case direct == 0:
		return rcRisk{Level: "S", Reasons: []string{small1, "no file depends on it directly"}}
	}
	return rcRisk{Level: "S", Reasons: []string{small1, rcRiskPlural(direct, "file depends", "files depend") + " on it directly"}}
}
