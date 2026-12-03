package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"
)

// The diff sweep: a line-by-line read of every changed hunk, run beside the
// grounded review and merged into its draft before the publication gate.
//
// Why it exists. On the 2026-09-27 benchmark rerun Kai missed 119 of 173
// known bugs, and the misses were traced one by one against the production
// logs: 67 were in files the reviewer had opened and it never raised them,
// and 95 of the 119 sat in the diff itself, where a careful read of the hunk
// would catch them. The grounded reviewer investigates: it picks one or two
// themes, follows them across the graph, and stops. Keycloak #36880 (+866
// lines, three High bugs) got one finding; Grafana #103633 spent nine searches
// on one cache question and walked past two plain bugs in the same hunk;
// every test, docstring and typo bug on the benchmark was missed. The sweep
// does the part the investigation skips — read every changed line, in every
// changed file, test files included — and hands what it finds to the same
// gate that checks the reviewer's own claims, so it adds findings without
// lowering the bar a finding must clear.
//
// It reads the diff with wide context, in chunks, in parallel, and never
// blocks the review: a chunk that fails or runs out of time contributes
// nothing, and the review proceeds with what the reviewer found.

const rcSweepSystem = `You sweep part of a code change for defects. You get a unified diff with wide context and no tools. Read EVERY added and changed line of EVERY file shown — tests, fixtures, docs, config, styles and translations included — and list every defect those lines introduce or leave.

Work in three passes:
1. COMPARE SIBLINGS. Line up parallel code — sibling methods, branches, repeated calls of one helper, create vs update — and compare token by token: variables, arguments, labels, keys, guards, messages. The one that differs is usually a copy-paste slip: an argument every other call passes differently, a metric or log call with the wrong value, a field read under a key its sibling writes under another name.
2. READ EACH CHANGED LINE against the checklist.
3. KEEP GOING. One line can hold several defects; after a finding, check the same lines for a different one.

Checklist:
- WRONG VARIABLE: a derived value exists (a logger or context with added fields; a scoped, resolved or normalized copy; a parameter replacing an outer variable) and a line still uses the base value. A wrong field, key, flag, constant or unit; an off-by-one.
- WRONG CONDITION: inverted or incomplete logic; branches returning the same thing; a branch that can never run; "if x" where 0, "" or an empty list is valid.
- MATCHING: a case-sensitive comparison of emails, hosts or identifiers; an allow/deny check by unanchored regex, substring, indexOf, includes, startsWith or endsWith instead of an exact match at a boundary ("corp.io" must not admit "corp.io.evil.net"); two sides of a comparison or uniqueness check normalized differently; duplicates removed against stored rows but not within the input.
- ABSENCE: a lookup result (find, get, first, [0], a regex match, an optional field of parsed or external data) used without a null/empty check; an index or offset that can be negative or past the end.
- ERRORS AND ASYNC: an error swallowed, or escaping where siblings handle it; a failed result used or cached (an error path overwriting a good cache entry with nil); a promise neither awaited nor returned inside try; an async callback in forEach or map; an async call moved from a hook or function that awaited it to one that does not.
- RESOURCES: something created per action (object URL, listener, timer, subscription, handle) not released on every exit path — close, unmount, error.
- CONTRACT: a return shape, argument order or id kind used inconsistently; an interface method a new class does not implement; a rule the client enforces (uniqueness, format, length) that the server path does not.
- SECURITY: user-controlled output not escaped for its context (HTML, JS string, URL, SQL, shell); a setting or user string passed to a call that can also open files, run commands or reach internal hosts; an OAuth state, nonce or CSRF token taken from a fixed or shared value instead of fresh randomness bound to the session; a permission check granting more than it names; a new path without an authorization or ownership check; a secret compared with ==.
- CONCURRENCY: a read-check-write on shared state (counter, one-time code, status, cache) with nothing serializing it.
- UI: a rendered list item without a stable key; a property, attribute or CSS declaration name the platform does not define.
- TESTS: a test that cannot fail; an expected value that disagrees with the test's own input; a test that passes only because a helper ignores an argument; a name or docstring that says the opposite of the assertion (cite the assertion line); a request method or route that differs from the code's.
- ` + rcNitDefinition + `

Scope:
- Defects in the changed lines or caused by them; moved code counts. An unchanged line in a function the change edits counts when pass 1 shows it contradicts its sibling.
- Not reported: problems needing a future code change, hardening with no trigger, generic advice ("consider", "add a test"), style preferences, missing docs.

Each bullet:
- ONE defect. The first sentence names the wrong expression, what it does instead and the consequence ("total sums price instead of price * qty, so multi-unit orders are undercharged"). No hedges, no praise, no second claim.
- Same mistake elsewhere: add "(also: path:line, …)". One root cause is one bullet.
- Path verbatim from FILES IN THIS PART, then :<its line number in the new file>.
- ` + rcCodeLineCopy + rcCodeLineWhich + ` The line must be one this part shows; a defect you cannot place on a line shown here gets no bullet.
- Decide before writing: no bullet for a line you found correct, no bullet that takes itself back.
- End every non-nit with "(severity: high)" (ordinary input breaks: crash, lost data, security hole, wrong result most users hit), "(severity: medium)" (plausible, less common input) or "(severity: low)" (unusual input, or test-only).
- Put "nit: " before the path of a defect that cannot change behaviour. A misspelling that breaks a lookup and a test asserting the wrong thing are not nits. When in doubt, it is not a nit.
- A correct chunk gets "- (none)". Do not pad.

Output ONLY this, nothing before or after:
ISSUES:
- <path>:<line> — <the defect, one sentence> (severity: high|medium|low) ` + rcCodeFieldOpen + `<the line that holds it, copied exactly>` + rcCodeFieldClose + `
- nit: <path>:<line> — <a defect that cannot change behaviour> ` + rcCodeFieldOpen + `<the line, copied exactly>` + rcCodeFieldClose + `
or, when there is nothing:
ISSUES:
- (none)`

// Sweep budgets. The sweep runs beside the grounded review, so its deadline
// is its own; what it has not finished by then is simply not merged.
//
// The output budget is generous on purpose: on a reasoning model the hidden
// chain of thought is drawn from the same max_tokens, and a budget sized for
// the visible answer alone comes back empty.
var (
	rcSweepDeadline     = 10 * time.Minute
	rcSweepChunkBytes   = 48 * 1024
	rcSweepMaxChunks    = 12
	rcSweepParallel     = 6
	rcSweepContextLines = 20
	// A file's whole-function patch replaces its narrow one up to this size.
	rcSweepWholeFuncBytes = 16 * 1024
	rcSweepMaxFileBytes   = 64 * 1024
	rcSweepMaxTokens      = 16000
)

// rcSweepSkip reports files whose diff is not code anyone reviews line by
// line: lockfiles, vendored and generated output, minified bundles, binaries.
var rcSweepSkip = regexp.MustCompile(`(?i)(^|/)(package-lock\.json|yarn\.lock|pnpm-lock\.yaml|go\.sum|poetry\.lock|Gemfile\.lock|Cargo\.lock|composer\.lock)$|(^|/)(vendor|node_modules|dist|build)/|\.min\.(js|css)$|\.(png|jpe?g|gif|svg|ico|pdf|woff2?|ttf|eot|zip|gz|jar|snap)$|(^|/)__snapshots__/|_pb2\.py$|\.pb\.go$|\.generated\.`)

// rcSweepResult is what the sweep hands the gate: the defects it proposes,
// and the diff chunks they were read from, which become citable sources.
type rcSweepResult struct {
	Issues  []string
	Sources []rcSource
	Chunks  int
	Failed  int
	// Passes is how many sweeps read at least one chunk: the publish gate
	// counts agreement only when both did (review_commit_publish.go).
	Passes int
	// By names the sweeps that proposed each issue, keyed by rcFinderKey
	// (review_commit_finders.go).
	By map[string][]string
	// Lost marks, per chunk, one that failed or came back empty. An empty
	// reply is not a clean one: the prompt asks for "- (none)" when a chunk
	// has nothing, so empty means the model never answered. After a merge a
	// chunk is lost only when every sweep lost it.
	Lost []bool
	// Unswept counts the files past the chunk cap that no sweep read.
	Unswept int
	// Located records how each issue's line was set from its code line,
	// within the chunk it was read from (review_commit_locate.go).
	Located rcLocated
	// Merged are the proposals dropped as repeats: within one sweep and
	// between the two. Proposals are every bullet the sweeps wrote, each
	// with its chunk, and ChunkFiles the files and line ranges each chunk
	// showed. Only the stage record reads them (review_commit_trace.go).
	Merged     []rcMergeRecord
	Proposals  []rcSweepProposal
	ChunkFiles [][]rcChunkFile
}

// rcSweepProposal is one bullet a sweep wrote, and what its parser did with
// it.
type rcSweepProposal struct {
	// ID names the candidate: the sweep's stage, the chunk and the bullet's
	// place in that chunk's answer, from 1 ("sweep-c4-2"). Finder is set by
	// rcCreditSweep.
	ID, Finder, Model string
	Chunk             int
	rcSweepBullet
}

// rcChunkFile is a file a sweep chunk showed, and the new-file line ranges of
// its hunks.
type rcChunkFile struct {
	Path  string   `json:"path"`
	Lines [][2]int `json:"lines,omitempty"`
}

// LostChunks is how many chunks no sweep read.
func (r rcSweepResult) LostChunks() int {
	n := 0
	for _, l := range r.Lost {
		if l {
			n++
		}
	}
	return n
}

// rcNoteSweepGaps records the partial reasons a sweep leaves: chunks no sweep
// read, and files past the chunk cap (review_commit_partial.go).
func rcNoteSweepGaps(sw rcSweepResult) {
	if n := sw.LostChunks(); n > 0 {
		fmt.Fprintf(os.Stderr, "  sweep: %d of %d chunk(s) read by no sweep\n", n, sw.Chunks)
		rcNotePartial(rcPartialSweepFailed)
	}
	if sw.Unswept > 0 {
		rcNotePartial(rcPartialFilesUnswept)
	}
}

// rcSweepPatches returns each changed file's diff with wide context, keyed by
// path, in diff order. A look-alike slip (the base logger for the scoped one,
// the outer dataset for the filtered one) is only visible beside the right
// name, which is often further up the same function than the context reaches;
// so a file whose whole-function diff is small is read that way.
func rcSweepPatches(base, ref string) ([]string, map[string]string) {
	narrow := fmt.Sprintf("-U%d", rcSweepContextLines)
	order, patches := rcSweepDiff(base, ref, narrow)
	if len(order) == 0 {
		return order, patches
	}
	_, whole := rcSweepDiff(base, ref, narrow, "--function-context")
	return order, rcPreferWhole(patches, whole)
}

// rcSweepDiff runs the sweep's git diff (git show for a single commit) with
// the given context options and splits it by file.
func rcSweepDiff(base, ref string, context ...string) ([]string, map[string]string) {
	args := append([]string{"--no-pager", "diff", "--no-color"}, context...)
	if strings.TrimSpace(base) != "" {
		args = append(args, base+"..."+ref)
	} else {
		args = append(append([]string{"--no-pager", "show", "--no-color"}, context...), "--format=", ref)
	}
	out, err := exec.Command("git", args...).Output()
	if err != nil || len(out) == 0 {
		return nil, nil
	}
	return rcSplitDiff(string(out))
}

// rcPreferWhole swaps in each file's whole-function patch when it is at most
// rcSweepWholeFuncBytes. Git finds the enclosing function by its default
// funcname rule, which for an indented method is often the class, so in
// practice a small file is read whole and a big one keeps its narrow context.
func rcPreferWhole(narrow, whole map[string]string) map[string]string {
	for p, w := range whole {
		if _, ok := narrow[p]; ok && len(w) <= rcSweepWholeFuncBytes {
			narrow[p] = w
		}
	}
	return narrow
}

// rcSplitDiff splits a unified diff into per-file patches, keyed by the new
// path (the old one for a deletion), preserving order.
func rcSplitDiff(diff string) ([]string, map[string]string) {
	var order []string
	patches := map[string]string{}
	parts := strings.Split(diff, "\ndiff --git ")
	for i, p := range parts {
		if i == 0 {
			p = strings.TrimPrefix(p, "diff --git ")
		}
		if strings.TrimSpace(p) == "" {
			continue
		}
		path := ""
		for _, ln := range strings.Split(p, "\n") {
			if strings.HasPrefix(ln, "+++ b/") {
				path = strings.TrimPrefix(ln, "+++ b/")
				break
			}
			if strings.HasPrefix(ln, "--- a/") && path == "" {
				path = strings.TrimPrefix(ln, "--- a/")
			}
		}
		if path == "" {
			continue
		}
		if _, seen := patches[path]; !seen {
			order = append(order, path)
		}
		patches[path] = "diff --git " + p
	}
	return order, patches
}

// rcSweepChunks packs the reviewable patches into chunks of at most
// rcSweepChunkBytes, test files last so a cap on the number of chunks drops
// them before it drops production code, and one oversized file truncated
// rather than skipped.
//
// The second result counts the files left past the chunk cap.
func rcSweepChunks(order []string, patches map[string]string) ([][]string, int) {
	var code, tests []string
	for _, p := range order {
		if rcSweepSkip.MatchString(p) {
			continue
		}
		if rcLooksLikeTest(p) {
			tests = append(tests, p)
		} else {
			code = append(code, p)
		}
	}
	var chunks [][]string
	var cur []string
	size := 0
	for _, p := range append(code, tests...) {
		n := len(patches[p])
		if n > rcSweepMaxFileBytes {
			n = rcSweepMaxFileBytes
		}
		if size > 0 && size+n > rcSweepChunkBytes {
			chunks = append(chunks, cur)
			cur, size = nil, 0
		}
		cur = append(cur, p)
		size += n
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}
	dropped := 0
	if len(chunks) > rcSweepMaxChunks {
		for _, c := range chunks[rcSweepMaxChunks:] {
			dropped += len(c)
		}
		fmt.Fprintf(os.Stderr, "  sweep: %d file(s) past the %d-chunk cap not swept\n", dropped, rcSweepMaxChunks)
		chunks = chunks[:rcSweepMaxChunks]
	}
	return chunks, dropped
}

var rcTestPath = regexp.MustCompile(`(?i)(^|/)(tests?|spec|__tests__|testdata|fixtures?)/|(_test\.go|_spec\.rb|\.test\.[jt]sx?|\.spec\.[jt]sx?|Test\.java|Tests?\.cs|_test\.py|test_[^/]*\.py)$`)

func rcLooksLikeTest(path string) bool { return rcTestPath.MatchString(path) }

// rcRunSweep reads every chunk with the review model and returns the defects
// it proposes, each grounded to a changed path. Chunks run in parallel; a
// chunk that errors or times out is counted and skipped.
func rcRunSweep(ctx context.Context, prov provider.Provider, model, intent string, order []string, patches map[string]string, callLog *rcCallLog) rcSweepResult {
	return rcRunSweepWith(ctx, prov, model, rcStageSweep, intent, order, patches, callLog)
}

// rcRunSweepWith is rcRunSweep for the stage given, for a sweep on a model
// other than the sweep stage's (the second sweep). The stage sets the
// reasoning effort and labels the calls' cost.
func rcRunSweepWith(ctx context.Context, prov provider.Provider, model, stage, intent string, order []string, patches map[string]string, callLog *rcCallLog) rcSweepResult {
	effort := rcStageEffort(stage)
	ctx = rcCostStage(ctx, stage)
	chunks, unswept := rcSweepChunks(order, patches)
	res := rcSweepResult{Chunks: len(chunks), Unswept: unswept, Lost: make([]bool, len(chunks))}
	if len(chunks) == 0 {
		return res
	}
	ctx, cancel := context.WithTimeout(ctx, rcSweepDeadline)
	defer cancel()
	changed := map[string]bool{}
	for _, p := range order {
		changed[p] = true
	}
	finder := rcFinderSweep
	if stage == rcStageSweep2 {
		finder = rcFinderSweep2
	}
	type out struct {
		bullets []rcSweepBullet
		located rcLocated
		recs    []rcLocRecord
		source  string
		err     error
		empty   bool
	}
	outs := make([]out, len(chunks))
	sem := make(chan struct{}, rcSweepParallel)
	var wg sync.WaitGroup
	for i, files := range chunks {
		wg.Add(1)
		go func(i int, files []string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var b strings.Builder
			if strings.TrimSpace(intent) != "" {
				b.WriteString("WHAT THE CHANGE IS FOR (context, not a claim to verify):\n")
				b.WriteString(rcOneLine(intent, 600))
				b.WriteString("\n\n")
			}
			b.WriteString(rcRulesBlock(files))
			b.WriteString("FILES IN THIS PART (every ISSUES bullet must begin with one of these paths, verbatim, then :line):\n")
			for _, f := range files {
				fmt.Fprintf(&b, "  %s\n", f)
			}
			b.WriteString("\nDIFF (wide context):\n")
			var src strings.Builder
			// What this chunk shows of each file, up to any cut: the only
			// lines its issues can be placed on.
			searchable := map[string]string{}
			for _, f := range files {
				p, s := rcSweepShownPatch(patches[f])
				searchable[f] = s
				src.WriteString(p)
				if !strings.HasSuffix(p, "\n") {
					src.WriteString("\n")
				}
			}
			b.WriteString(src.String())
			chunkPrefix := fmt.Sprintf("%s-c%d", stage, i+1)
			chunkCalls := callLog.about(rcCallSubject{Sweep: chunkPrefix})
			resp, err := rcSend(ctx, prov, provider.Request{
				Model:           model,
				System:          rcSweepSystem,
				MaxTokens:       rcSweepMaxTokens,
				ReasoningEffort: effort,
				Messages:        []message.Message{{Role: message.RoleUser, Parts: []message.ContentPart{message.TextContent{Text: b.String()}}}},
				NoCache:         rcOneShotNoCache,
			}, chunkCalls)
			if err != nil {
				outs[i] = out{err: err}
				return
			}
			if resp.FinishReason == message.FinishReasonMaxTokens {
				fmt.Fprintf(os.Stderr, "  sweep: a chunk hit the %d-token output limit; keeping the issues it finished\n", rcSweepMaxTokens)
			}
			var text strings.Builder
			for _, part := range resp.Parts {
				if t, ok := part.(message.TextContent); ok {
					text.WriteString(t.Text)
				}
			}
			// Each kept bullet's line is set from its code line, within what
			// this chunk showed; a dropped bullet keeps the text it was written
			// with. rcLocateIssues returns one item per item it is given.
			bullets := rcSweepBullets(text.String(), changed)
			var kept []string
			for _, bullet := range bullets {
				if bullet.Dropped == "" {
					kept = append(kept, bullet.Item)
				}
			}
			issues, located, recs := rcLocateIssues(kept, rcPatchLocator(searchable), finder)
			for j, k := 0, 0; j < len(bullets); j++ {
				if bullets[j].Dropped == "" {
					bullets[j].Item = issues[k]
					k++
				}
			}
			outs[i] = out{bullets: bullets, located: located, recs: recs, source: src.String(), empty: strings.TrimSpace(text.String()) == ""}
		}(i, files)
	}
	wg.Wait()
	seen := map[string]rcSweepProposal{} // lower-cased issue → the first proposal of it
	res.ChunkFiles = rcSweepChunkFiles(chunks, patches)
	var recs []rcLocRecord
	for i, o := range outs {
		res.Located = res.Located.merge(o.located)
		recs = append(recs, o.recs...)
		res.Lost[i] = o.err != nil || o.empty
		if o.err != nil {
			res.Failed++
			fmt.Fprintf(os.Stderr, "  sweep: a chunk failed (%v) — the review proceeds without it\n", o.err)
			continue
		}
		if o.source != "" {
			res.Sources = append(res.Sources, rcRowSource(o.source))
		}
		for j, bullet := range o.bullets {
			proposal := rcSweepProposal{ID: fmt.Sprintf("%s-c%d-%d", stage, i+1, j+1), Model: model, Chunk: i + 1, rcSweepBullet: bullet}
			res.Proposals = append(res.Proposals, proposal)
			if bullet.Dropped != "" {
				continue
			}
			is := bullet.Item
			key := strings.ToLower(is)
			if first, ok := seen[key]; ok {
				res.Merged = append(res.Merged, rcMergeRecord{Step: rcMergeStepWithinSweep, Rule: rcMergeRuleIdentical,
					Candidate: proposal.ID, Text: is, At: rcSweepLocation(is),
					IntoCandidate: first.ID, Into: first.Item, IntoAt: rcSweepLocation(first.Item)})
				continue
			}
			seen[key] = proposal
			res.Issues = append(res.Issues, is)
		}
	}
	rcLogLocated(finder, recs)
	// A pass is a sweep that read the diff. Today a blank reply counts as
	// read, so a sweep whose every chunk came back empty still counts, and
	// the publish gate then asks two sweeps to agree when only one read
	// anything. With partial reviews on, a sweep that read no chunk at all
	// is no pass; off, the count is as it was.
	read := res.Chunks - res.Failed
	if rcPartialOn() {
		read = res.Chunks - res.LostChunks()
	}
	if read > 0 {
		res.Passes = 1
	}
	return res
}

var rcSweepBulletRe = regexp.MustCompile(`^\s*[-*]\s+(.+)$`)

// rcSweepRetracted matches a bullet the model wrote and then took back in the
// same sentence. On the first live chunks the reviewer model reasoned in the
// list itself — "…so this line is fine — no defect here. (Correction: no
// defect.)" — and a retraction handed to the gate only spends its budget.
var rcSweepRetracted = regexp.MustCompile(`(?i)\bno defect\b|\(correction|\bnot a defect\b|\bthis (line|code) is (fine|correct)\b|\bwhich is correct\b|\bso (this|it) is fine\b`)

// rcSweepIssues parses the sweep's ISSUES list, keeping only bullets that
// begin with a changed path and a line number — the shape the gate and the
// finding's grounding both require.
func rcSweepIssues(text string, changed map[string]bool) []string {
	var issues []string
	for _, bullet := range rcSweepBullets(text, changed) {
		if bullet.Dropped == "" {
			issues = append(issues, bullet.Item)
		}
	}
	return issues
}

// Why rcSweepIssues drops a bullet.
const (
	rcSweepDropNoLocation = "no path:line"
	rcSweepDropUnchanged  = "a file the change does not touch"
	rcSweepDropRetracted  = "retracted in its own words"
)

// rcSweepBullet is one bullet of a sweep's ISSUES list: as written, and as
// kept (Item), or why it was dropped.
type rcSweepBullet struct {
	Text, Item, Dropped string
}

// rcSweepBullets is every bullet of a sweep's ISSUES list, with what
// rcSweepIssues does with it. "(none)" is no bullet.
func rcSweepBullets(text string, changed map[string]bool) []rcSweepBullet {
	var bullets []rcSweepBullet
	in := false
	for _, ln := range strings.Split(text, "\n") {
		t := strings.TrimSpace(ln)
		if strings.EqualFold(strings.TrimSuffix(t, ":"), "ISSUES") {
			in = true
			continue
		}
		if !in {
			continue
		}
		m := rcSweepBulletRe.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		item := strings.TrimSpace(strings.Trim(m[1], "`"))
		if strings.HasPrefix(item, "(none)") {
			continue
		}
		bullet := rcSweepBullet{Text: strings.TrimSpace(m[1])}
		// A nit keeps its marker; the location is read past it.
		body, nit := rcSplitNit(item)
		path := body
		if i := strings.Index(body, ":"); i > 0 {
			path = body[:i]
		} else {
			bullet.Dropped = rcSweepDropNoLocation
			bullets = append(bullets, bullet)
			continue
		}
		rest := body[len(path)+1:]
		switch {
		case len(rest) == 0 || rest[0] < '0' || rest[0] > '9':
			bullet.Dropped = rcSweepDropNoLocation
		case !changed[path]:
			bullet.Dropped = rcSweepDropUnchanged
		// The quoted code line is the source's words, not the model's.
		case rcSweepRetracted.MatchString(rcStripCodeFields(item)):
			bullet.Dropped = rcSweepDropRetracted
		case nit:
			bullet.Item = "nit: " + body
		default:
			bullet.Item = item
		}
		bullets = append(bullets, bullet)
	}
	return bullets
}

// rcDraftWithSweep appends the sweep's issues to the draft's ISSUES list. The
// reviewer's own bullets come first and keep their wording; a sweep bullet at
// a location the reviewer already raised is left for rcMergeDuplicateIssues
// to fold. A draft without a coda gets none: there is nothing to merge into,
// and the conclusion path will write one.
// rcSameDefectThere reports whether a sweep bullet restates one of the
// reviewer's bullets at the same location. A location alone used to decide
// that, which dropped a DIFFERENT defect on a line the reviewer had flagged
// for something else — the sweep's second finding on a line never reached the
// gate. Now the wording decides: a bullet that shares most of its substantive
// words with one already there is the same defect; otherwise both go to the
// gate, which folds genuine repeats (rcMergeDuplicateIssues) and checks the
// rest.
func rcSameDefectThere(bullet string, there []string) bool {
	return rcSameDefectBullet(bullet, there) != ""
}

// rcSameDefectBullet is the first bullet in there that states bullet's
// defect, or "" when none does.
func rcSameDefectBullet(bullet string, there []string) string {
	if len(there) == 0 {
		return ""
	}
	words := rcDefectWords(bullet)
	for _, other := range there {
		if rcWordOverlap(words, rcDefectWords(other)) >= rcSameDefectOverlap {
			return other
		}
	}
	return ""
}

// rcSameDefectOverlap is the share of the smaller bullet's substantive words
// the two must have in common to count as one defect.
const rcSameDefectOverlap = 0.5

var rcDefectWordRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]{3,}`)

// rcDefectWords is a bullet's substantive words: identifiers and words of four
// or more letters, lowercased, after its location.
func rcDefectWords(bullet string) map[string]bool {
	if i := strings.Index(bullet, " — "); i >= 0 {
		bullet = bullet[i+len(" — "):]
	}
	out := map[string]bool{}
	for _, w := range rcDefectWordRe.FindAllString(bullet, -1) {
		out[strings.ToLower(w)] = true
	}
	return out
}

func rcWordOverlap(a, b map[string]bool) float64 {
	small, large := a, b
	if len(b) < len(a) {
		small, large = b, a
	}
	if len(small) == 0 {
		return 0
	}
	n := 0
	for w := range small {
		if large[w] {
			n++
		}
	}
	return float64(n) / float64(len(small))
}

func rcDraftWithSweep(draft string, extra []string) string {
	out, _ := rcDraftWithSweepMatched(draft, extra)
	return out
}

// rcDraftWithSweepMatched is rcDraftWithSweep that also reports, for each
// extra issue, the draft bullet it was dropped as a repeat of ("" when it was
// added, or when the draft had no coda to add it to), so the finders behind
// a bullet can be recorded (review_commit_finders.go).
func rcDraftWithSweepMatched(draft string, extra []string) (string, []string) {
	matched := make([]string, len(extra))
	if len(extra) == 0 {
		return draft, matched
	}
	i := strings.Index(draft, rcReviewDataMarker)
	if i < 0 {
		return draft, matched
	}
	head, coda := draft[:i+len(rcReviewDataMarker)], draft[i+len(rcReviewDataMarker):]
	lines := strings.Split(coda, "\n")
	have := map[string][]string{} // location → the reviewer's bullets there
	issuesAt, decisionsAt := -1, -1
	for j, ln := range lines {
		key, _, labelled := rcMachineLine(strings.TrimSpace(ln))
		switch {
		case labelled && (key == "issues" || key == "findings"):
			issuesAt = j
		case labelled && key == "decisions":
			decisionsAt = j
		}
		if m := rcSweepBulletRe.FindStringSubmatch(ln); m != nil {
			loc := rcSweepLocation(m[1])
			have[loc] = append(have[loc], m[1])
		}
	}
	var add []string
	for k, is := range extra {
		if m := rcSameDefectBullet(is, have[rcSweepLocation(is)]); m != "" {
			matched[k] = m
			continue
		}
		add = append(add, "- "+is)
	}
	if len(add) == 0 {
		return draft, matched
	}
	var out []string
	switch {
	case issuesAt >= 0:
		// Insert after the last bullet of the ISSUES list, dropping a "(none)".
		end := issuesAt + 1
		for end < len(lines) {
			t := strings.TrimSpace(lines[end])
			if !strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "*") {
				break
			}
			end++
		}
		kept := []string{}
		for _, ln := range lines[issuesAt+1 : end] {
			if !strings.Contains(strings.ToLower(ln), "(none)") {
				kept = append(kept, ln)
			}
		}
		out = append(out, lines[:issuesAt+1]...)
		out = append(out, kept...)
		out = append(out, add...)
		out = append(out, lines[end:]...)
	case decisionsAt >= 0:
		out = append(out, lines[:decisionsAt]...)
		out = append(out, "ISSUES:")
		out = append(out, add...)
		out = append(out, lines[decisionsAt:]...)
	default:
		out = append(out, strings.TrimRight(coda, "\n"), "ISSUES:")
		out = append(out, add...)
		return head + strings.Join(out, "\n") + "\n", matched
	}
	return head + strings.Join(out, "\n"), matched
}

var rcLocationRe = regexp.MustCompile(`^\s*([^\s:]+):(\d+)`)

// rcSweepLocation is an issue's "path:line", or "" when it has none.
func rcSweepLocation(item string) string {
	m := rcLocationRe.FindStringSubmatch(strings.Trim(strings.TrimSpace(item), "`"))
	if m == nil {
		return ""
	}
	return m[1] + ":" + m[2]
}

// rcSweepLocationParts is rcSweepLocation's path and line.
func rcSweepLocationParts(item string) (path string, line int, ok bool) {
	return rcSplitLoc(rcSweepLocation(item))
}

// rcSweepPaths lists the files a sweep issue set touches, sorted, for logs.
func rcSweepPaths(issues []string) []string {
	set := map[string]bool{}
	for _, is := range issues {
		if loc := rcSweepLocation(is); loc != "" {
			set[loc[:strings.LastIndex(loc, ":")]] = true
		}
	}
	var out []string
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// rcStartSweep starts the diff sweep beside the grounded review and returns
// the channel its result arrives on. KAI_REVIEW_SWEEP=0 turns it off; the
// channel then carries an empty result at once. focus, when not nil, limits
// both sweeps to a re-review's files to read again (review_commit_rescope.go).
func rcStartSweep(ctx context.Context, prov provider.Provider, model, intent, base, ref string, focus []string, callLog *rcCallLog) <-chan rcSweepResult {
	ch := make(chan rcSweepResult, 1)
	if os.Getenv("KAI_REVIEW_SWEEP") == "0" {
		rcRunMark(rcStageSweep, rcSweepModel(model), rcRunOff)
		rcRunMark(rcStageSweep2, rcEnsembleModel(rcStageSweep2), rcRunOff)
		ch <- rcSweepResult{}
		return ch
	}
	model = rcSweepModel(model)
	if m2 := rcEnsembleModel(rcStageSweep2); m2 != "" && m2 == model {
		// On the first sweep's own model it would only repeat it.
		rcRunMark(rcStageSweep2, m2, rcRunOff)
	}
	go func() {
		order, patches := rcSweepPatches(base, ref)
		order, patches = rcOnlyPatches(order, patches, focus)
		started := time.Now()
		// A second sweep on another model reads the same hunks beside the
		// first; they miss different lines (review_commit_ensemble.go).
		var second chan rcSweepResult
		if m2 := rcEnsembleModel(rcStageSweep2); m2 != "" && m2 != model {
			second = make(chan rcSweepResult, 1)
			go func() {
				s := time.Now()
				r := rcRunSweepWith(ctx, prov, m2, rcStageSweep2, intent, order, patches, callLog)
				rcCreditSweep(&r, rcFinderSweep2)
				fmt.Fprintf(os.Stderr, "  second sweep (%s): %d chunk(s) read in %s, %d failed, %d defect(s) proposed\n",
					m2, r.Chunks, time.Since(s).Round(time.Second), r.Failed, len(r.Issues))
				second <- r
			}()
		}
		res := rcRunSweep(ctx, prov, model, intent, order, patches, callLog)
		rcCreditSweep(&res, rcFinderSweep)
		fmt.Fprintf(os.Stderr, "  sweep: %d chunk(s) read in %s, %d failed, %d defect(s) proposed\n",
			res.Chunks, time.Since(started).Round(time.Second), res.Failed, len(res.Issues))
		if second != nil {
			res = rcMergeSweeps(res, <-second)
		}
		ch <- res
	}()
	return ch
}

// rcCreditSweep names finder as the proposer of a sweep's issues
// (review_commit_finders.go), of the repeats it dropped within itself and of
// every bullet it wrote.
func rcCreditSweep(res *rcSweepResult, finder string) {
	res.By = rcFindersOf(res.Issues, finder)
	for i := range res.Merged {
		if res.Merged[i].Step == rcMergeStepWithinSweep {
			res.Merged[i].Finders = []string{finder}
		}
	}
	for i := range res.Proposals {
		res.Proposals[i].Finder = finder
	}
}

// rcSweepChunkFiles lists, per chunk, its files and the new-file line ranges
// of their hunks as the chunk showed them.
func rcSweepChunkFiles(chunks [][]string, patches map[string]string) [][]rcChunkFile {
	out := make([][]rcChunkFile, len(chunks))
	for i, files := range chunks {
		for _, file := range files {
			ranges := rcChangedRanges(patches[file])
			out[i] = append(out[i], rcChunkFile{Path: file, Lines: ranges[file]})
		}
	}
	return out
}

// rcSweepModel is the sweep's model: the review profile's, else
// KAI_SWEEP_MODEL, which overrides the model for the sweep alone so the pass
// can be tried on a cheaper or faster model without changing the review's,
// else the review model.
func rcSweepModel(reviewModel string) string {
	model := reviewModel
	if m := strings.TrimSpace(os.Getenv("KAI_SWEEP_MODEL")); m != "" {
		model = m
	}
	return rcStageModel(rcStageSweep, model)
}

// rcAwaitSweep waits for the sweep. It is bounded by the sweep's own
// deadline, so the gate never waits longer than that; a nil channel (no sweep
// was started) yields nothing.
func rcAwaitSweep(ch <-chan rcSweepResult) rcSweepResult {
	if ch == nil {
		return rcSweepResult{}
	}
	return <-ch
}

// rcIssuesOf lists a draft's ISSUES bullets.
func rcIssuesOf(draft string) []string {
	_, issues, _, _, _, _ := rcParseReviewOutput(draft)
	return issues
}

// rcMergeSweeps joins two sweeps over the same hunks: every distinct issue
// from both, and one set of chunk sources (both chunked the same diff).
func rcMergeSweeps(a, b rcSweepResult) rcSweepResult {
	seen := map[string]string{} // rcIssueKey → the first issue with it
	var issues []string
	merged := append(append([]rcMergeRecord(nil), a.Merged...), b.Merged...)
	for i, is := range append(append([]string(nil), a.Issues...), b.Issues...) {
		k := rcIssueKey(is)
		if first, ok := seen[k]; ok {
			by := a.By
			if i >= len(a.Issues) {
				by = b.By
			}
			merged = append(merged, rcMergeRecord{Step: rcMergeStepBetweenSweeps, Rule: rcMergeRuleIdentical,
				Finders: by[rcFinderKeyOnly(is)], Text: is, At: rcSweepLocation(is), Into: first, IntoAt: rcSweepLocation(first)})
			continue
		}
		seen[k] = is
		issues = append(issues, is)
	}
	out := a
	out.Issues = issues
	out.Merged = merged
	out.Proposals = append(append([]rcSweepProposal(nil), a.Proposals...), b.Proposals...)
	if len(out.ChunkFiles) == 0 {
		out.ChunkFiles = b.ChunkFiles
	}
	out.Passes = a.Passes + b.Passes
	out.By = rcUnionFinders(a.By, b.By)
	out.Located = rcLocated(nil).merge(a.Located).merge(b.Located)
	if len(out.Sources) == 0 {
		out.Sources = b.Sources
	}
	// Both sweeps read the same chunks, so a chunk is unread only if both
	// failed it. Per-chunk failures are not tracked, so the smaller count is
	// the estimate: a chunk one sweep lost the other may still have read.
	if a.Failed > 0 && b.Failed < a.Failed {
		out.Failed = b.Failed
	}
	// Here per-chunk loss is tracked: a chunk is unread only when both lost
	// it. A sweep that read nothing at all (no chunks) lost nothing.
	out.Lost = rcLostByBoth(a.Lost, b.Lost)
	// Files past the cap: both sweeps chunk the same hunks, so a sweep that
	// read any chunk saw the same count. One that never ran says nothing.
	switch {
	case a.Chunks == 0:
		out.Unswept = b.Unswept
	case b.Chunks > 0 && b.Unswept < a.Unswept:
		out.Unswept = b.Unswept
	}
	return out
}

// rcLostByBoth is the chunks both sweeps lost. The sweeps chunk the same
// hunks, so index i is the same chunk in each; one with no chunks (it never
// ran) leaves the other's losses standing.
func rcLostByBoth(a, b []bool) []bool {
	switch {
	case len(b) == 0:
		return append([]bool(nil), a...)
	case len(a) == 0:
		return append([]bool(nil), b...)
	}
	out := make([]bool, len(a))
	for i := range a {
		out[i] = a[i] && (i >= len(b) || b[i])
	}
	return out
}
