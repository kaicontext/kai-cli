package main

// Where a finding is: the finder quotes the line, code finds its number.
//
// Every finding leads with "path:line", and that number used to be whatever
// the model wrote. The sweeps read a raw diff with no tools and were told to
// count from the hunk header; models count badly, and on benchmark run51 only
// 10-24% of the sweeps' findings sat on the line holding the code they quoted
// (61% for the main finder, which reads files through kai_view), and about one
// in five cited a blank or bracket-only line. A wrong line misleads every step
// after it: the publish gate's distance rule (rcNearChange), the nit marker
// (rcMarkCommentNits), the merge that folds a repeat only on the same line
// (rcSameDefectBullet), and where the inline comment lands.
//
// So every finder now ends each ISSUES bullet with the source line that holds
// the defect, copied exactly, in a code field (rcCodeFieldOpen ...
// rcCodeFieldClose). Right after a finder's output is parsed, and before it is
// merged with anyone else's, rcLocateIssues / rcLocateDraft look that line up
// in what the finder could see, set the bullet's line number from it, and take
// the field off. Nothing after this step reads the model's own number, and the
// field never reaches the check, the humanize pass, grouping or the posted
// text. What happened is recorded on the finding (rcLocRecord) so a benchmark
// can measure it per finder.

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// The code field. Brackets that do not occur in ordinary source, so the field
// survives backticks, pipes and em dashes inside the code, and an exact copy
// keeps its leading and trailing whitespace between them. The content starts
// right after the colon: "⟦code:\tx := 1⟧" is the line "\tx := 1".
const (
	rcCodeFieldOpen  = "⟦code:"
	rcCodeFieldClose = "⟧"
)

// The code-field rule each finder's prompt carries, in pieces: what to copy,
// and which line. Finders with tools also read kai_view results, whose lines
// carry a "N: " prefix; finders without tools see only their diff.
const (
	rcCodeLineCopy  = `Every ISSUES bullet closes, after its severity tag, with its code line: the one source line that holds the defect, copied exactly between ` + rcCodeFieldOpen + ` and ` + rcCodeFieldClose + ` — every leading and trailing space and tab kept, tabs as tabs, nothing added. From a diff, drop only the diff's own first character (+, - or space)`
	rcCodeLineView  = `; from a kai_view result, only the "N: " number before the line`
	rcCodeLineWhich = `. The line that holds the defect is the wrong expression, call, condition or declaration; for a wrong comment or docstring, the comment line itself. Never a blank line, a line of only brackets or punctuation, an import that is not the defect, or a licence header: look again for the line that holds it, or drop the bullet. The copied line, not the number, places the finding.`
)

// rcSplitCodeField takes the code field off one bullet. code is the field's
// content, exactly as written; rest is the bullet without it (the field and
// the space before it removed). A field without its closing bracket runs to
// the end of the bullet. Any further field is removed too, unread. This is the
// only parser of the field.
func rcSplitCodeField(bullet string) (rest, code string, ok bool) {
	i := strings.Index(bullet, rcCodeFieldOpen)
	if i < 0 {
		return bullet, "", false
	}
	after := bullet[i+len(rcCodeFieldOpen):]
	tail := ""
	// The first closing bracket ends the field, unless no other field
	// follows: then the last one does, so code that itself contains the
	// bracket (rare, but this file is reviewed too) is read whole.
	j := strings.Index(after, rcCodeFieldClose)
	if j >= 0 && !strings.Contains(after[j:], rcCodeFieldOpen) {
		j = strings.LastIndex(after, rcCodeFieldClose)
	}
	if j >= 0 {
		code, tail = after[:j], after[j+len(rcCodeFieldClose):]
	} else {
		code = after
	}
	head := strings.TrimRight(bullet[:i], " \t")
	tail = strings.TrimLeft(tail, " \t")
	if tail != "" && head != "" && !strings.ContainsAny(tail[:1], ")]},.;:") {
		head += " "
	}
	rest = head + tail
	if strings.Contains(rest, rcCodeFieldOpen) {
		rest = rcStripCodeFields(rest)
	}
	return strings.TrimRight(rest, " \t"), code, true
}

// rcStripCodeFields removes every code field from text, line by line, for
// text that is not a bullet the locator reads (prose, a superseded block): no
// field may reach a reader.
func rcStripCodeFields(text string) string {
	if !strings.Contains(text, rcCodeFieldOpen) {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, ln := range lines {
		for strings.Contains(ln, rcCodeFieldOpen) {
			rest, _, _ := rcSplitCodeField(ln)
			if rest == ln {
				break
			}
			ln = rest
		}
		lines[i] = ln
	}
	return strings.Join(lines, "\n")
}

// rcLocRecord is what the locator did with one finding, kept on the
// allegation for measurement.
type rcLocRecord struct {
	// Finder is the finder that proposed the bullet (rcFinderMain, rcFinderSecond,
	// rcFinderSweep, rcFinderSweep2, a specialist's stage, or rcStageQuickDraft).
	Finder string `json:"finder"`
	// Cited is the line the model wrote; Line is the line the finding carries
	// from here on (Cited when the code was not found). 0: none written.
	Cited int `json:"cited"`
	Line  int `json:"line"`
	// Match is how the code was found: rcMatchExact, rcMatchTrimmed,
	// rcMatchCollapsed, rcMatchRemoved, or rcMatchNone (not verified; Why says
	// why).
	Match string `json:"match"`
	Why   string `json:"why,omitempty"`
	// Unwrapped names what had to come off the code before it matched (a diff
	// marker, a kai_view number, backticks) — a copy the prompt asked not to
	// make, so its rate is worth watching.
	Unwrapped string `json:"unwrapped,omitempty"`
	// Matches is how many lines matched at the stage that decided; above 1
	// the nearest to Cited (or the change's own line) was taken.
	Matches int `json:"matches,omitempty"`
	// Code is the field as the finder wrote it, capped.
	Code string `json:"code,omitempty"`
}

// How a code line was matched.
const (
	rcMatchExact     = "exact"     // the whole line, byte for byte (a trailing \r aside)
	rcMatchTrimmed   = "trimmed"   // ignoring leading and trailing whitespace
	rcMatchCollapsed = "collapsed" // ignoring repeated whitespace as well
	rcMatchRemoved   = "removed"   // only on a line the change removed: anchored where it was
	rcMatchNone      = "none"      // not found: the model's line is kept, unverified
)

// Why a location was not verified.
const (
	rcLocNoLocation = "no_location" // the bullet leads with no path:line
	rcLocNoCode     = "no_code"     // no code field
	rcLocBlankCode  = "blank_code"  // the field is blank, or only brackets and punctuation
	rcLocNoPath     = "no_path"     // the path names no file, or several
	rcLocUnreadable = "unreadable"  // the file could not be read at the reviewed commit
	rcLocNotShown   = "not_shown"   // a finder without tools was not shown this file
	rcLocNoMatch    = "no_match"    // the line is nowhere the finder could see
)

const rcLocCodeCap = 300

// rcLocTrustCited is how close to the model's own line a match must be for the
// model's line to decide between several: inside it, the nearest wins even
// over an occurrence in the change's own lines. The publish gate's radius.
const rcLocTrustCited = rcPublishRadius

// rcViewLine is one line a finder could see: its new-side number and text.
// For a removed line, n is the new-side line the removal sits at.
type rcViewLine struct {
	n    int
	text string
}

// rcLocView is what a finder could see of one file.
type rcLocView struct {
	// lines are the new-side lines it could see, ascending.
	lines []rcViewLine
	// prefer are line ranges searched first: the change's own lines, for a
	// finder that could open the whole file.
	prefer [][2]int
	// removed are the lines the change removed that it could see.
	removed []rcViewLine
}

// rcLocator returns what the finder could see of path, or nil and the reason
// (one of the rcLoc* reasons) when nothing.
type rcLocator func(path string) (*rcLocView, string)

// rcLeadLocRe is a bullet's lead location as the locator reads and rewrites
// it: an optional backtick, a path with no space or colon, the line, and an
// optional range end ("a.go:12-30").
var rcLeadLocRe = regexp.MustCompile("^(\\s*`?)([^\\s:`]+):(\\d+)(-\\d+)?")

// rcLeadLocation is a bullet's lead path and line, through a nit marker.
func rcLeadLocation(item string) (path string, line int, ok bool) {
	rest, _ := rcSplitNit(item)
	m := rcLeadLocRe.FindStringSubmatch(rest)
	if m == nil {
		return "", 0, false
	}
	n, err := strconv.Atoi(m[3])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return m[2], n, true
}

// rcSetLeadLine rewrites a bullet's lead line number to line. A range after it
// goes: the code field names one line, and a range starting elsewhere would
// keep the old number first.
func rcSetLeadLine(item string, line int) string {
	rest, nit := rcSplitNit(item)
	m := rcLeadLocRe.FindStringSubmatchIndex(rest)
	if m == nil {
		return item
	}
	out := rest[:m[6]] + strconv.Itoa(line) + rest[m[1]:]
	if nit {
		out = "nit: " + out
	}
	return out
}

// rcMeaninglessCode reports a code field that cannot place a finding: blank,
// or only brackets and punctuation ("}", "});", "*/").
func rcMeaninglessCode(code string) bool {
	for _, r := range code {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// The match stages, strictest first. Each normalises both sides the same way.
var rcMatchStages = []struct {
	name string
	norm func(string) string
}{
	{rcMatchExact, func(s string) string { return strings.TrimSuffix(s, "\r") }},
	{rcMatchTrimmed, strings.TrimSpace},
	{rcMatchCollapsed, func(s string) string { return strings.Join(strings.Fields(s), " ") }},
}

var rcViewNumberRe = regexp.MustCompile(`^\s*\d+: `)

// rcCodeVariants are the code to search for: as written, then, only if that
// is found nowhere, with one wrapper the prompt asked the finder not to copy
// taken off.
func rcCodeVariants(code string) []struct{ code, unwrapped string } {
	out := []struct{ code, unwrapped string }{{code, ""}}
	if t := strings.TrimLeft(code, " \t"); t != "" && (t[0] == '+' || t[0] == '-') {
		out = append(out, struct{ code, unwrapped string }{t[1:], "diff_marker"})
	}
	if loc := rcViewNumberRe.FindStringIndex(code); loc != nil {
		out = append(out, struct{ code, unwrapped string }{code[loc[1]:], "view_number"})
	}
	if t := strings.TrimSpace(code); len(t) >= 2 && strings.HasPrefix(t, "`") && strings.HasSuffix(t, "`") {
		out = append(out, struct{ code, unwrapped string }{t[1 : len(t)-1], "backticks"})
	}
	return out
}

// rcMatchCode finds the line code is on in v: at each stage the new-side lines
// first, and only when no stage finds one there, the removed lines.
func rcMatchCode(code string, cited int, v *rcLocView) (line int, match string, matches int, unwrapped string) {
	for _, c := range rcCodeVariants(code) {
		if c.unwrapped != "" && rcMeaninglessCode(c.code) {
			continue
		}
		for _, pool := range []struct {
			lines   []rcViewLine
			prefer  [][2]int
			removed bool
		}{{v.lines, v.prefer, false}, {v.removed, nil, true}} {
			for _, st := range rcMatchStages {
				want := st.norm(c.code)
				var hits []int
				for _, l := range pool.lines {
					if st.norm(l.text) == want {
						hits = append(hits, l.n)
					}
				}
				if len(hits) == 0 {
					continue
				}
				m := st.name
				if pool.removed {
					m = rcMatchRemoved
				}
				return rcPickLine(hits, cited, pool.prefer), m, len(hits), c.unwrapped
			}
		}
	}
	return 0, rcMatchNone, 0, ""
}

// rcPickLine chooses among the lines a stage matched: the nearest to the
// model's own line when one is within rcLocTrustCited of it, else the nearest
// inside the preferred ranges, else the nearest. A tie goes to the earlier.
func rcPickLine(hits []int, cited int, prefer [][2]int) int {
	nearest := func(ns []int) int {
		best, bestD := 0, -1
		for _, n := range ns {
			d := n - cited
			if d < 0 {
				d = -d
			}
			if bestD < 0 || d < bestD || (d == bestD && n < best) {
				best, bestD = n, d
			}
		}
		return best
	}
	if cited > 0 {
		var close []int
		for _, n := range hits {
			if n >= cited-rcLocTrustCited && n <= cited+rcLocTrustCited {
				close = append(close, n)
			}
		}
		if len(close) > 0 {
			return nearest(close)
		}
	}
	var in []int
	for _, n := range hits {
		for _, r := range prefer {
			if n >= r[0] && n <= r[1] {
				in = append(in, n)
				break
			}
		}
	}
	if len(in) > 0 {
		return nearest(in)
	}
	return nearest(hits)
}

// rcLocateItem sets one bullet's line from its code field and takes the field
// off. The bullet is returned unchanged but for the field when the code
// cannot be found: the model's line stands, recorded as not verified.
func rcLocateItem(item string, loc rcLocator, finder string) (string, rcLocRecord) {
	rest, code, has := rcSplitCodeField(item)
	rec := rcLocRecord{Finder: finder, Match: rcMatchNone}
	if has {
		rec.Code = code
		if len(rec.Code) > rcLocCodeCap {
			rec.Code = rec.Code[:rcLocCodeCap] + "…"
		}
	}
	path, cited, ok := rcLeadLocation(rest)
	rec.Cited, rec.Line = cited, cited
	switch {
	case !ok:
		rec.Why = rcLocNoLocation
		return rest, rec
	case !has:
		rec.Why = rcLocNoCode
		return rest, rec
	case rcMeaninglessCode(code):
		rec.Why = rcLocBlankCode
		return rest, rec
	}
	var view *rcLocView
	why := rcLocNotShown
	if loc != nil {
		view, why = loc(path)
	}
	if view == nil {
		rec.Why = why
		return rest, rec
	}
	line, match, n, unwrapped := rcMatchCode(code, cited, view)
	if match == rcMatchNone {
		rec.Why = rcLocNoMatch
		return rest, rec
	}
	rec.Line, rec.Match, rec.Matches, rec.Unwrapped = line, match, n, unwrapped
	if line != cited {
		rest = rcSetLeadLine(rest, line)
	}
	return rest, rec
}

// rcLocated maps a bullet (by rcFinderKey, the key the finder ledger uses) to
// what the locator did with it.
type rcLocated map[string]rcLocRecord

// put records rec for item; the first finder to propose a bullet keeps it.
func (l rcLocated) put(item string, rec rcLocRecord) {
	k := rcFinderKeyOnly(item)
	if _, ok := l[k]; !ok {
		l[k] = rec
	}
}

// merge adds o's records to l (l's win) and returns l, made when nil.
func (l rcLocated) merge(o rcLocated) rcLocated {
	if l == nil {
		l = rcLocated{}
	}
	for k, r := range o {
		if _, ok := l[k]; !ok {
			l[k] = r
		}
	}
	return l
}

// of is the record for an allegation: its own bullet's, else the one record
// at its location when only one bullet was located there (a fold or the nit
// marker reworded it).
func (l rcLocated) of(issue string) (rcLocRecord, bool) {
	key, loc := rcFinderKey(issue)
	if r, ok := l[key]; ok {
		return r, true
	}
	if loc == "" {
		return rcLocRecord{}, false
	}
	var found rcLocRecord
	n := 0
	for k, r := range l {
		if strings.HasPrefix(k, loc+"|") {
			found = r
			n++
		}
	}
	return found, n == 1
}

// rcLocateIssues locates each of a finder's bullets (rcLocateItem) and returns
// them, fields off, with their records. loc nil locates nothing but still
// takes the fields off.
func rcLocateIssues(items []string, loc rcLocator, finder string) ([]string, rcLocated, []rcLocRecord) {
	if len(items) == 0 {
		return items, nil, nil
	}
	out := make([]string, len(items))
	located := rcLocated{}
	recs := make([]rcLocRecord, 0, len(items))
	for i, it := range items {
		var rec rcLocRecord
		out[i], rec = rcLocateItem(it, loc, finder)
		located.put(out[i], rec)
		recs = append(recs, rec)
	}
	return out, located, recs
}

// rcLocateDraft locates the ISSUES bullets of a finder's whole review — the
// ISSUES list rcParseReviewOutput reads, which is the last one — and removes
// every code field anywhere in the text.
func rcLocateDraft(raw string, loc rcLocator, finder string) (string, rcLocated, []rcLocRecord) {
	start := 0
	if i := strings.Index(raw, rcReviewDataMarker); i >= 0 {
		start = i + len(rcReviewDataMarker)
	}
	head, coda := raw[:start], raw[start:]
	lines := strings.Split(coda, "\n")
	last := -1
	for j, ln := range lines {
		if key, _, labelled := rcMachineLine(strings.TrimSpace(ln)); labelled && (key == "issues" || key == "findings") {
			last = j
		}
	}
	located := rcLocated{}
	var recs []rcLocRecord
	if last >= 0 {
		for j := last + 1; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if key, _, labelled := rcMachineLine(t); labelled && rcIsCodaKey(key) {
				break
			}
			bullet := rcUnwrapMachineBullet(t)
			if !strings.HasPrefix(bullet, "-") {
				continue
			}
			item := strings.TrimSpace(strings.TrimPrefix(bullet, "-"))
			if item == "" || rcIsEmptyListItem(item) {
				continue
			}
			got, rec := rcLocateItem(item, loc, finder)
			lines[j] = strings.Replace(lines[j], item, got, 1)
			located.put(got, rec)
			recs = append(recs, rec)
		}
	}
	return rcStripCodeFields(head) + rcStripCodeFields(strings.Join(lines, "\n")), located, recs
}

// rcIsCodaKey reports a coda label that ends the ISSUES list.
func rcIsCodaKey(key string) bool {
	switch key {
	case "decisions", "earlier", "intent_match", "merge_ready", "summary", "note", "issues", "findings":
		return true
	}
	return false
}

// rcLogLocated writes one line per finder: how its bullets were placed.
func rcLogLocated(finder string, recs []rcLocRecord) {
	if len(recs) == 0 {
		return
	}
	by := map[string]int{}
	why := map[string]int{}
	moved, unwrapped := 0, 0
	for _, r := range recs {
		by[r.Match]++
		if r.Match == rcMatchNone {
			why[r.Why]++
		}
		if r.Line != r.Cited {
			moved++
		}
		if r.Unwrapped != "" {
			unwrapped++
		}
	}
	var whys []string
	for _, w := range []string{rcLocNoCode, rcLocBlankCode, rcLocNoMatch, rcLocNotShown, rcLocNoPath, rcLocUnreadable, rcLocNoLocation} {
		if why[w] > 0 {
			whys = append(whys, fmt.Sprintf("%s %d", w, why[w]))
		}
	}
	detail := ""
	if len(whys) > 0 {
		detail = " (" + strings.Join(whys, ", ") + ")"
	}
	fmt.Fprintf(os.Stderr, "  locate (%s): %d bullet(s) — %d exact, %d trimmed, %d collapsed, %d on a removed line, %d not verified%s; %d moved, %d unwrapped\n",
		finder, len(recs), by[rcMatchExact], by[rcMatchTrimmed], by[rcMatchCollapsed], by[rcMatchRemoved], by[rcMatchNone], detail, moved, unwrapped)
}

// rcRecordLocations sets each allegation's Location from what the locators
// recorded. Returns how many it knew.
func rcRecordLocations(res *rcChallengeResult, l rcLocated) int {
	if res == nil || len(l) == 0 {
		return 0
	}
	known := 0
	for i := range res.Allegations {
		if r, ok := l.of(res.Allegations[i].Issue); ok {
			rec := r
			res.Allegations[i].Location = &rec
			known++
		}
	}
	return known
}

// ---------------------------------------------------------------------------
// What each finder could see

var rcHunkHeaderFull = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// rcPatchView reads one file's unified diff into the lines it shows: every
// context and added line at its new-side number, and every removed line at
// the new-side line it sits at — the first line that replaced it, or for a
// pure deletion the line before it (as rcChangedRanges records one). Lines
// past a hunk's counts, headers and "\ No newline" markers are not shown
// code. A trailing \r stays on the text; the match ignores it.
func rcPatchView(patch string) *rcLocView {
	v := &rcLocView{}
	var pending []string
	newLine, oldLeft, newLeft := 0, 0, 0
	flush := func(anchor int) {
		if anchor < 1 {
			anchor = 1
		}
		for _, t := range pending {
			v.removed = append(v.removed, rcViewLine{anchor, t})
		}
		pending = nil
	}
	for _, ln := range strings.Split(strings.TrimSuffix(patch, "\n"), "\n") {
		if m := rcHunkHeaderFull.FindStringSubmatch(ln); m != nil {
			flush(newLine - 1)
			oldLeft, newLeft = 1, 1
			if m[1] != "" {
				oldLeft, _ = strconv.Atoi(m[1])
			}
			newLine, _ = strconv.Atoi(m[2])
			if m[3] != "" {
				newLeft, _ = strconv.Atoi(m[3])
			}
			// An empty new side ("+8,0") names the line BEFORE the hunk, not
			// its first line. Start one past it, so its removed lines flush
			// at newLine-1 onto that line, as rcChangedRanges records it.
			if newLeft == 0 {
				newLine++
			}
			continue
		}
		if oldLeft <= 0 && newLeft <= 0 {
			flush(newLine - 1)
			continue
		}
		kind, text := byte(' '), ""
		if ln != "" {
			kind, text = ln[0], ln[1:]
		}
		switch kind {
		case '-':
			pending = append(pending, text)
			oldLeft--
		case '+':
			flush(newLine)
			v.lines = append(v.lines, rcViewLine{newLine, text})
			newLine++
			newLeft--
		case ' ':
			flush(newLine - 1)
			v.lines = append(v.lines, rcViewLine{newLine, text})
			newLine++
			oldLeft--
			newLeft--
		case '\\':
			// "\ No newline at end of file"
		default:
			flush(newLine - 1)
			oldLeft, newLeft = 0, 0
		}
	}
	flush(newLine - 1)
	return v
}

// rcPatchLocator is what a finder without tools could see: the patches it was
// shown, keyed by the path it was told to cite. Views are read on first use.
func rcPatchLocator(shown map[string]string) rcLocator {
	views := map[string]*rcLocView{}
	return func(path string) (*rcLocView, string) {
		if v, ok := views[path]; ok {
			return v, ""
		}
		p, ok := shown[path]
		if !ok {
			return nil, rcLocNotShown
		}
		v := rcPatchView(p)
		views[path] = v
		return v, ""
	}
}

// rcDiffTruncatedRe matches the marker a cut diff ends with.
var rcDiffTruncatedRe = regexp.MustCompile(`\n\.\.\. \((?:file )?diff truncated\)\n?$`)

// rcDiffLocator is rcPatchLocator over a whole diff as a finder was shown it.
// A diff cut short ends in a marker after a line that may be partial; neither
// is code the finder saw whole.
func rcDiffLocator(diff string) rcLocator {
	if loc := rcDiffTruncatedRe.FindStringIndex(diff); loc != nil {
		diff = diff[:loc[0]]
		if i := strings.LastIndexByte(diff, '\n'); i >= 0 {
			diff = diff[:i+1]
		} else {
			diff = ""
		}
	}
	_, patches := rcSplitDiff(diff)
	return rcPatchLocator(patches)
}

// rcSweepShownPatch is one file's patch as a sweep chunk shows it, and the
// part of it the locator may search: up to the cut, in whole lines.
func rcSweepShownPatch(p string) (shown, searchable string) {
	if len(p) <= rcSweepMaxFileBytes {
		return p, p
	}
	cut := p[:rcSweepMaxFileBytes]
	searchable = cut
	if i := strings.LastIndexByte(cut, '\n'); i >= 0 {
		searchable = cut[:i+1]
	} else {
		searchable = ""
	}
	return cut + "\n... (file diff truncated)\n", searchable
}

// rcFileLocator is what a finder with tools could see: any file of the
// reviewed commit. The change's own lines are searched first (repo.changed),
// and the lines it removed are there to anchor a defect about deleted code
// (repo.removed). tree resolves a partial path; nil takes the path as
// written.
func rcFileLocator(hash string, repo *rcRepo, tree func() []string, readFile func(hash, path string) ([]string, bool)) rcLocator {
	views := map[string]*rcLocView{}
	whys := map[string]string{}
	var mu sync.Mutex
	return func(written string) (*rcLocView, string) {
		mu.Lock()
		defer mu.Unlock()
		if v, ok := views[written]; ok {
			return v, whys[written]
		}
		var t []string
		if tree != nil {
			t = tree()
		}
		path, _ := rcResolvePath(written, t)
		var v *rcLocView
		why := ""
		var lines []string
		ok := false
		if path != "" {
			lines, ok = readFile(hash, path)
		}
		switch {
		case path == "":
			why = rcLocNoPath
		case !ok:
			why = rcLocUnreadable
		default:
			v = &rcLocView{lines: make([]rcViewLine, len(lines))}
			for i, l := range lines {
				v.lines[i] = rcViewLine{i + 1, l}
			}
			if repo != nil {
				v.prefer = repo.changed[path]
				v.removed = repo.removed[path]
			}
		}
		views[written], whys[written] = v, why
		return v, why
	}
}

// rcRemovedLines is the lines a diff removes, per file (rcPatchView's
// anchors), for rcFileLocator.
func rcRemovedLines(diff string) map[string][]rcViewLine {
	_, patches := rcSplitDiff(diff)
	out := map[string][]rcViewLine{}
	for p, patch := range patches {
		if v := rcPatchView(patch); len(v.removed) > 0 {
			out[p] = v.removed
		}
	}
	return out
}
