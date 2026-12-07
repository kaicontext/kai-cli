package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/kaicontext/kai-engine/finding"
)

// This file is the deterministic half of review-commit: the parts of a
// finding that git and grep can establish without a model. It exists because
// of one review (kai-server, 2026-09-02, rc-01b3cf323d89eed7): the reviewed
// commit was "Merge origin/main into kai/s-94c6bf29", so "what you stated"
// was a merge line and the intent was judged against nothing; the branch
// read "—"; every claim said "no lookup" although each carried a path:line
// the model had actually read; a new config default pointed at a domain
// nothing served and nobody noticed; and a DECISION described a credit as a
// debit. Each of those has a mechanical check, and they live here.

// ---------------------------------------------------------------------------
// Intent for merge commits

// rcIsMergeCommit reports whether hash has more than one parent.
func rcIsMergeCommit(hash string) bool {
	out, err := exec.Command("git", "rev-list", "--parents", "-n", "1", hash).Output()
	if err != nil {
		return false
	}
	return len(strings.Fields(string(out))) > 2
}

// rcRangeCommits lists the non-merge commits in base..ref, oldest first, as
// (subject, body) pairs. Empty when base is unset or git fails.
func rcRangeCommits(base, ref string) (subjects, bodies []string) {
	if strings.TrimSpace(base) == "" {
		return nil, nil
	}
	const sep = "\x1e"
	out, err := exec.Command("git", "log", "--no-merges", "--reverse", "--format=%s%x1f%b"+sep, base+".."+ref).Output()
	if err != nil {
		return nil, nil
	}
	for _, rec := range strings.Split(string(out), sep) {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		s, b, _ := strings.Cut(rec, "\x1f")
		subjects = append(subjects, strings.TrimSpace(s))
		bodies = append(bodies, strings.TrimSpace(b))
	}
	return subjects, bodies
}

// rcStatedIntent is what the finding shows as "what you stated". A squash or
// ordinary commit states itself. A merge commit states nothing ("Merge
// origin/main into X" is not a goal), so for one the stated intent is the
// list of commits it brings in — the author's own words, in order.
func rcStatedIntent(subject string, isMerge bool, rangeSubjects []string) string {
	if !isMerge || len(rangeSubjects) == 0 {
		return subject
	}
	var b strings.Builder
	for _, s := range rangeSubjects {
		b.WriteString("- ")
		b.WriteString(s)
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// rcTitle is the inbox title. For a merge commit it is the newest commit the
// merge brings in, plus a count, so the inbox row names the work rather than
// the merge.
func rcTitle(subject string, isMerge bool, rangeSubjects []string) string {
	if !isMerge || len(rangeSubjects) == 0 {
		return subject
	}
	newest := rangeSubjects[len(rangeSubjects)-1]
	if n := len(rangeSubjects) - 1; n > 0 {
		return fmt.Sprintf("%s (+%d commits)", newest, n)
	}
	return newest
}

// rcAuthorContext is the AUTHOR CONTEXT block: the reviewed commit's own
// message, or for a merge every message in the range, so the reviewer reads
// what the author wrote and not "Merge origin/main".
func rcAuthorContext(subject, body string, isMerge bool, rangeSubjects, rangeBodies []string) string {
	// Use the whole range whenever there is more than one commit in it, not
	// only when the reviewed ref is a merge.
	//
	// CI reviews `$HEAD_SHA --base $BASE_REF`, and a pull request's head is an
	// ordinary commit, so isMerge was false on every review a customer ever
	// got. rcRangeCommits had already collected the branch's commits one line
	// above the call — and this function threw them away and returned the LAST
	// commit's message as the author's account of the change. On a twelve-commit
	// pull request the reviewer was told about one of them.
	useRange := len(rangeSubjects) > 0 && (isMerge || len(rangeSubjects) > 1)
	if !useRange {
		if strings.TrimSpace(body) != "" {
			return subject + "\n\n" + body
		}
		return subject
	}
	var b strings.Builder
	if isMerge {
		fmt.Fprintf(&b, "%s — a merge bringing in %d commit(s), listed oldest first:\n", subject, len(rangeSubjects))
	} else {
		fmt.Fprintf(&b, "%d commit(s) in this change, listed oldest first:\n", len(rangeSubjects))
	}
	for i, s := range rangeSubjects {
		b.WriteString("\n## ")
		b.WriteString(s)
		b.WriteString("\n")
		if i < len(rangeBodies) && strings.TrimSpace(rangeBodies[i]) != "" {
			b.WriteString(rangeBodies[i])
			b.WriteString("\n")
		}
	}
	return strings.TrimSpace(b.String())
}

// rcAuthorContextHeading opens the AUTHOR CONTEXT block in every prompt that
// carries it.
const rcAuthorContextHeading = "AUTHOR CONTEXT (the author's original pull request description and commit messages, verbatim):\n"

// rcAuthorContextBlock is the author's own account of the change as every
// review stage reads it: the pull request description and the commit
// messages exactly as written (rcWithPRDescription over rcAuthorContext),
// never a model's rephrasing of them. One block for every stage, so the
// finders, the sweeps, the selection and the rewording all test against the
// same words, and a review run twice reads the same thing twice. Empty when
// the author wrote nothing.
func rcAuthorContextBlock(authorContext string) string {
	text := strings.TrimSpace(authorContext)
	if text == "" {
		return ""
	}
	if len(text) > rcMaxAuthorContextBytes {
		text = text[:rcMaxAuthorContextBytes] + "\n... (context truncated)"
	}
	return rcAuthorContextHeading + text + "\n\n"
}

// ---------------------------------------------------------------------------
// Branch

// rcBranchName resolves the branch the finding belongs to: the --branch flag,
// then the CI environment (GITHUB_HEAD_REF is the PR's source branch,
// GITHUB_REF_NAME the pushed ref), then the checked-out branch. Empty in a
// detached checkout with no hints, which the UI renders as "—".
func rcBranchName(explicit string) string {
	if b := strings.TrimSpace(explicit); b != "" {
		return b
	}
	for _, env := range []string{"GITHUB_HEAD_REF", "GITHUB_REF_NAME", "CI_COMMIT_REF_NAME", "BRANCH_NAME"} {
		if b := strings.TrimSpace(os.Getenv(env)); b != "" {
			return b
		}
	}
	out, err := exec.Command("git", "branch", "--show-current").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ---------------------------------------------------------------------------
// Grounding ISSUES against the tree

// rcIsEmptyListItem reports whether a coda bullet is the model's way of
// writing an empty list ("(none)", "none.", "n/a", "no issues") rather than
// an issue or a decision.
func rcIsEmptyListItem(item string) bool {
	s := strings.ToLower(strings.TrimSpace(item))
	s = strings.Trim(s, "()[]*_`. ")
	switch s {
	case "none", "n/a", "na", "nothing", "no issues", "no concerns", "no decisions", "empty", "-", "":
		return true
	}
	// "(none — the one concern I traced has no trigger today…)": an empty
	// list with the reviewer's explanation attached. It is not a finding; the
	// gate once spent a check on one and listed it under "Could not verify".
	for _, lead := range []string{"none —", "none -", "none:", "none;", "none,", "none –"} {
		if strings.HasPrefix(s, lead) {
			return true
		}
	}
	return false
}

// rcIssueLocation extracts the leading path:line from an ISSUES bullet. The
// coda contract is "path:line — sentence"; the model also writes ranges
// ("billing.go:960-987"), lists ("billing.go:978,983") and pairs ("a.go:12 &
// b.go:40"), so the first path and its first line number are taken.
var rcIssueLocationRe = regexp.MustCompile(`^\s*` + "`?" + `([A-Za-z0-9_./\-]+\.[A-Za-z0-9]+):(\d+)`)

func rcIssueLocation(item string) (path string, line int, ok bool) {
	item, _ = rcSplitNit(item)
	m := rcIssueLocationRe.FindStringSubmatch(item)
	if m == nil {
		return "", 0, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return m[1], n, true
}

// rcNitPrefix marks an ISSUES bullet the reviewer judged a nit: a real defect
// that cannot change what the program does — a comment, docstring, README or
// message that is wrong, a typo in text nothing parses, a dead duplicate line.
// It is fact-checked like any issue, and travels on the claim as "Nit: " (the
// way a DECISION travels as "Decision: ") so the server can keep it out of the
// line comments and the defect count. On FalkorDB's first week 80 of 88
// inline comments read as fix-before-merge, about a third of them about docs.
const rcNitPrefix = "nit:"

// rcSplitNit strips a leading nit marker (any case, optional backticks or
// bold) from an ISSUES bullet and reports whether it was there.
func rcSplitNit(item string) (rest string, nit bool) {
	t := strings.TrimSpace(item)
	t = strings.TrimLeft(t, "*_")
	if len(t) >= len(rcNitPrefix) && strings.EqualFold(t[:len(rcNitPrefix)], rcNitPrefix) {
		rest = strings.TrimLeft(t[len(rcNitPrefix):], "*_ ")
		return rest, true
	}
	return item, false
}

// rcFileLines reads path at hash from git (the tree the reviewer was given,
// not the working copy). ok is false when the path does not exist there.
func rcFileLines(hash, path string) (lines []string, ok bool) {
	out, err := exec.Command("git", "show", hash+":"+path).Output()
	if err != nil {
		return nil, false
	}
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n"), true
}

// rcTreeFiles lists every path in the tree at hash, for resolving the short
// file names the reviewer writes. nil when git fails (callers then take the
// bullet's path as written).
// --full-tree is load-bearing, not tidiness. Without it `git ls-tree` lists
// paths relative to the CURRENT DIRECTORY and omits everything outside it, so
// running review-commit from a subdirectory hands rcResolvePath a partial tree
// with truncated names — every claim then fails to resolve and is HELD, which
// means RiskCount 0 and a green badge over real defects. Seen 2026-09-07:
// reviewing kai-desktop 94dbbe8 from frontend/ held all three findings
// ("frontend/dist/panel-changes.js does not exist at 94dbbe8") because the
// tree it was matched against only had 119 of the commit's 302 paths, spelled
// from frontend/ down. Affects the grounded path identically.
func rcTreeFiles(hash string) []string {
	out, err := exec.Command("git", "ls-tree", "-r", "--full-tree", "--name-only", hash).Output()
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

// rcResolvePath maps the path a bullet names onto the tree. The reviewer
// often writes a bare file name ("panel-changes.js:1138") for a file that
// lives at frontend/dist/panel-changes.js, and holding that claim for a
// naming habit throws away a grounded finding (kai-desktop rc-c8f407d3b01aa3ca
// held three of six that way). An exact path wins; otherwise a path that is
// the unique suffix match ("…/" + written) wins; zero or several matches
// resolve nothing and the count says why.
func rcResolvePath(written string, tree []string) (resolved string, matches int) {
	if tree == nil {
		return written, 1
	}
	var hits []string
	for _, p := range tree {
		if p == written {
			return p, 1
		}
		if strings.HasSuffix(p, "/"+written) {
			hits = append(hits, p)
		}
	}
	if len(hits) == 1 {
		return hits[0], 1
	}
	return "", len(hits)
}

// rcGroundIssue turns one ISSUES bullet into a Claim whose Lookup is the
// actual source line at the reviewed revision. A bullet whose path:line
// resolves is a grounded risk; one whose path or line does not exist at that
// revision, or that carries no location at all, is HELD — recorded, shown,
// but not counted as a grounded risk, because the one thing the reviewer was
// asked to pin down could not be found where it said. tree (rcTreeFiles) lets
// a short file name resolve to its full path; nil takes the path as written.
func rcGroundIssue(hash, item string, tree []string, readFile func(hash, path string) ([]string, bool)) finding.Claim {
	c := finding.Claim{Statement: item, Tag: finding.TagRisk}
	if rest, nit := rcSplitNit(item); nit {
		c.Statement = "Nit: " + rest
	}
	written, line, ok := rcIssueLocation(item)
	if !ok {
		c.Lookup = "no path:line given — held until the reviewer names where"
		return c
	}
	path, matches := rcResolvePath(written, tree)
	switch {
	case path != "":
	case matches == 0:
		c.Lookup = fmt.Sprintf("%s does not exist at %s — held", written, rcShort(hash))
		return c
	default:
		c.Lookup = fmt.Sprintf("%s matches %d files at %s; say which — held", written, matches, rcShort(hash))
		return c
	}
	lines, exists := readFile(hash, path)
	if !exists {
		c.Lookup = fmt.Sprintf("%s does not exist at %s — held", path, rcShort(hash))
		return c
	}
	if line > len(lines) {
		c.Lookup = fmt.Sprintf("%s has %d lines at %s; line %d does not exist — held", path, len(lines), rcShort(hash), line)
		return c
	}
	src := strings.TrimSpace(lines[line-1])
	if len(src) > 120 {
		src = src[:120] + "…"
	}
	c.Lookup = fmt.Sprintf("%s:%d @ %s → %s", path, line, rcShort(hash), src)
	c.Resolved = true
	c.Verified = true
	return c
}

// ---------------------------------------------------------------------------
// New URL hosts that nothing else references

// rcKnownHostSuffixes are hosts a diff may legitimately introduce without the
// repository referencing them anywhere else: the platforms and standards a
// codebase talks to. Anything else that appears for the first time in this
// change is flagged so a default like "https://kai.dev/r/" (a domain the
// project did not own, 2026-09-02) cannot ship silently.
var rcKnownHostSuffixes = []string{
	"localhost", "127.0.0.1", "0.0.0.0", "example.com", "example.org", "example.net",
	"github.com", "githubusercontent.com", "github.io",
	"w3.org", "schema.org", "json-schema.org", "ietf.org", "rfc-editor.org",
	"golang.org", "go.dev", "pkg.go.dev", "npmjs.com", "npmjs.org", "nodejs.org", "pypi.org",
	"stripe.com", "googleapis.com", "google.com", "gstatic.com", "anthropic.com",
	"openrouter.ai", "openai.com", "slack.com", "cloudflare.com", "amazonaws.com",
	"microsoft.com", "apple.com", "mozilla.org", "wikipedia.org",
}

var rcURLHostRe = regexp.MustCompile(`https?://([A-Za-z0-9][A-Za-z0-9.\-]*\.[A-Za-z]{2,})`)

func rcHostIsKnown(host string) bool {
	host = strings.ToLower(host)
	for _, s := range rcKnownHostSuffixes {
		if host == s || strings.HasSuffix(host, "."+s) {
			return true
		}
	}
	return false
}

// rcAddedURLHost is one URL host introduced by an added line of the diff.
type rcAddedURLHost struct {
	Host string
	Path string
	Line int // line number in the new file
}

// rcAddedURLHosts scans a unified diff for URL hosts on added lines, skipping
// comment lines and Markdown (a link to docs is not a default). One entry per
// host, at its first occurrence.
func rcAddedURLHosts(diff string) []rcAddedURLHost {
	var out []rcAddedURLHost
	seen := map[string]bool{}
	var path string
	newLine := 0
	for _, raw := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(raw, "diff --git "):
			f := strings.Fields(raw)
			path = ""
			if len(f) >= 4 {
				path = strings.TrimPrefix(f[len(f)-1], "b/")
			}
			continue
		case strings.HasPrefix(raw, "+++ "):
			continue
		case strings.HasPrefix(raw, "@@ "):
			// @@ -a,b +c,d @@ — c is the first new-side line of the hunk.
			if i := strings.Index(raw, "+"); i >= 0 {
				num := raw[i+1:]
				if j := strings.IndexAny(num, ", "); j >= 0 {
					num = num[:j]
				}
				newLine, _ = strconv.Atoi(num)
			}
			continue
		case strings.HasPrefix(raw, "-"):
			continue
		case strings.HasPrefix(raw, "+"):
			line := raw[1:]
			cur := newLine
			newLine++
			if path == "" || strings.HasSuffix(strings.ToLower(path), ".md") {
				continue
			}
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "*") ||
				strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "--") || strings.HasPrefix(t, "<!--") {
				continue
			}
			for _, m := range rcURLHostRe.FindAllStringSubmatch(line, -1) {
				host := strings.ToLower(m[1])
				if seen[host] || rcHostIsKnown(host) {
					continue
				}
				seen[host] = true
				out = append(out, rcAddedURLHost{Host: host, Path: path, Line: cur})
			}
		default:
			// context line
			newLine++
		}
	}
	return out
}

// rcFilesMentioningHost lists the files at hash that contain host, via git
// grep, so the check reads the reviewed tree and not the working copy.
func rcFilesMentioningHost(hash, host string) []string {
	out, err := exec.Command("git", "grep", "-l", "-i", "-F", "--", host, hash).Output()
	if err != nil {
		return nil
	}
	var files []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		// git grep prefixes each path with "<hash>:".
		if _, p, ok := strings.Cut(l, ":"); ok && p != "" {
			files = append(files, p)
		}
	}
	return files
}

// rcNewHosts returns the URL hosts the change introduces that no file outside
// the change mentions at the reviewed revision.
//
// These used to be published straight away as grounded risks, one per host,
// with the grep as their lookup. A host being new to the repository is not a
// defect, and the claim said nothing about whether it was wrong: the
// 2026-09-24 benchmark shows it flagging malicious.com in a Keycloak test
// fixture, dashboard.tunnelmole.com in a developer script and
// login.microsoftonline.com in an OAuth integration. The list now goes to the
// reviewer as context (rcNewHostsBlock), and a host becomes a finding only
// when the reviewer can show a concrete incorrect URL or a failing code path.
func rcNewHosts(hash, diff string, changedPaths []string, filesMentioning func(hash, host string) []string) []rcAddedURLHost {
	changed := map[string]bool{}
	for _, p := range changedPaths {
		changed[p] = true
	}
	var out []rcAddedURLHost
	for _, h := range rcAddedURLHosts(diff) {
		elsewhere := false
		for _, f := range filesMentioning(hash, h.Host) {
			if !changed[f] {
				elsewhere = true
				break
			}
		}
		if !elsewhere {
			out = append(out, h)
		}
	}
	return out
}

// rcNewHostsBlock renders rcNewHosts for the reviewer's input. It is context:
// the block says so, and names the bar a host has to clear to be reported.
func rcNewHostsBlock(hosts []rcAddedURLHost) string {
	if len(hosts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("HOSTS THIS CHANGE INTRODUCES (context, not findings: no file outside the change mentions them at this revision):\n")
	for _, h := range hosts {
		fmt.Fprintf(&b, "- %s:%d %s\n", h.Path, h.Line, h.Host)
	}
	b.WriteString("A host being new to the repository is not a defect. Report one only with a concrete incorrect URL or a code path that fails because of it (see NEW DEFAULTS POINT SOMEWHERE).\n\n")
	return b.String()
}

// rcNamedLocationRe matches an issue that names a symbol where its line
// belongs: "path/file.go:funcName — …" (a reviewer's habit, not the format).
var rcNamedLocationRe = regexp.MustCompile(`^(\s*` + "`?" + `)([A-Za-z0-9_./\-]+\.[A-Za-z0-9]+):([A-Za-z_][A-Za-z0-9_.]*)` + "`?")

// rcLocateNamedIssue rewrites "path:symbol" at the start of an issue to
// "path:line", the line where the symbol is defined in the reviewed commit
// (else where it first appears). An issue that already names a line, or whose
// symbol cannot be found, is returned unchanged and grounds as before. Without
// this a real defect written against a function name is held: published as
// text, but anchored nowhere and not counted.
func rcLocateNamedIssue(hash, item string, tree []string, readFile func(hash, path string) ([]string, bool)) string {
	if _, _, ok := rcIssueLocation(item); ok {
		return item
	}
	m := rcNamedLocationRe.FindStringSubmatchIndex(item)
	if m == nil {
		return item
	}
	written, symbol := item[m[4]:m[5]], item[m[6]:m[7]]
	// A sentence-ending dot is punctuation, not part of the name; it stays
	// in the text after the location.
	symEnd := m[7]
	for strings.HasSuffix(symbol, ".") {
		symbol, symEnd = symbol[:len(symbol)-1], symEnd-1
	}
	if symbol == "" {
		return item
	}
	path, _ := rcResolvePath(written, tree)
	if path == "" {
		return item
	}
	lines, ok := readFile(hash, path)
	if !ok {
		return item
	}
	name := symbol
	if i := strings.LastIndex(name, "."); i >= 0 && i+1 < len(name) {
		name = name[i+1:]
	}
	// A declaration: the keyword directly introduces the name (a Go method's
	// receiver may sit between them), on a line that is not a comment. A doc
	// comment ("// foo returns the type of X") or a call site ("var ok =
	// foo(x)") names both and would anchor the issue to the wrong line
	// (Kai's reviews of kai-cli#188).
	def := regexp.MustCompile(`\b(func|def|class|function|fn|interface|type|struct|enum|const|let|var|val|module|object|trait)\s+(\([^)]*\)\s*)?\*?` + regexp.QuoteMeta(name) + `([^A-Za-z0-9_]|$)`)
	line := 0
	for i, l := range lines {
		if !rcCommentLineRe.MatchString(l) && def.MatchString(l) {
			line = i + 1
			break
		}
	}
	// No declaration found (a Java or C# method has no keyword before its
	// name): the issue stays unlocated, as before, rather than anchoring to
	// an import or call site that merely mentions the name (Kai's review of
	// #188).
	if line == 0 {
		return item
	}
	// Keep a closing backtick the match consumed.
	return item[:m[0]] + item[m[2]:m[3]] + fmt.Sprintf("%s:%d", written, line) + item[symEnd:m[1]] + item[m[1]:]
}
