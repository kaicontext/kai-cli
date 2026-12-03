package main

import (
	"kai/internal/freeplan"

	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/kaicontext/kai-engine/finding"
	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"
)

// review-commit --fast is the SHALLOW first pass: a model draft over the diff,
// no agent loop, no graph, no `kai capture`. It exists to land a review inside
// the ~2 minutes a PR author will actually wait, which the grounded reviewer
// cannot do and should not try to — its 9m soft budget buys the callers-checked
// claims that are the whole point.
//
// What makes this more than a diff dump is that the two cheapest grounding
// inputs the slow path builds are GIT-based, not graph-based, so the fast path
// keeps both: rcChangedSymbols (names this change introduces) and
// rcIdentifierLookups (a ripgrep resolving where the diff's identifiers live).
// The fast reviewer therefore starts oriented, and its ISSUES still ground to
// real path:line through rcGroundIssue, which reads git trees and never the DB.
//
// Drafts with issues also go through the bounded publication challenge. What
// this pass gives up, and must say out loud: kai_callers / kai_dependents /
// kai_context, kai_web_search, and reading any file the diff did not touch.
//
// The budget. The CI step is clone -> review -> ingest; with capture skipped
// and a shallow clone, everything around this call is ~15-25s, so the call gets
// 100 seconds and fails loudly rather than half-writing past the deadline. A
// fast pass that misses its deadline has no reason to exist.
var rcFastHardDeadline = rcFastBudget()

// rcFastBudget lets a deploy tune the ceiling (KAI_FAST_BUDGET=90s) without a
// rebuild — the number is a claim about a provider's latency, which is exactly
// the kind of fact that goes stale between releases.
func rcFastBudget() time.Duration {
	if v := strings.TrimSpace(os.Getenv("KAI_FAST_BUDGET")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		fmt.Fprintf(os.Stderr, "  ignoring unparseable KAI_FAST_BUDGET=%q\n", v)
	}
	return 100 * time.Second
}

// rcFastMaxTokens caps the prose. Output tokens are what the deadline is
// actually spent on, and a first pass is meant to be read in thirty seconds.
const rcFastMaxTokens = 2000

// rcFastReviewSystem is a DIFFERENT epistemic contract from rcReviewSystem, not
// a shortened one. The slow prompt is built on "ground every claim before you
// make it"; handed to a model with no tools, that instruction has exactly two
// outcomes, and this codebase has shipped both: it drops everything it cannot
// confirm and posts a hollow all-clear, or it asserts what it never checked.
// So this prompt tells the model what it CAN conclude from a diff alone, makes
// the shallow scope part of the deliverable, and forbids the green check.
const rcFastReviewSystem = `You are doing a FAST FIRST PASS on a merged commit or PR range. You get the author's description, the commit message, the diff, the symbols this change declares, and a set of already-resolved identifier lookups. You have NO tools: you cannot read a file the diff did not touch, cannot look up callers or dependents, and cannot search the web. A slower, graph-grounded review of this same change is running behind you and will supersede this one.

That shapes what you are for. Report what is VISIBLE IN THE DIFF ITSELF — the changed hunks and their context lines, read carefully. These are the defects a careful reader finds without leaving the patch:
- A changed signature, field, or return whose other uses are visible in this same diff and were not updated; a value whose producer and consumer are both in the diff and disagree on what it is (an id vs a name, a credential id vs a user id, a Response vs its body, a stale token after a refresh).
- Off-by-one, inverted conditions, nil dereference on a value the diff itself shows can be nil, a loop variable captured by a closure, a slice reused after append.
- An error created and dropped, returned to a caller that ignores it, or wrapped into the wrong branch; a defer that never runs because it sits after the return.
- A lock taken and not released on every path, state mutated outside the lock the surrounding code uses, a goroutine/ticker/file/connection opened in the diff with no visible stop or close.
- A read, check and write of shared state that two concurrent requests would both pass: a counter set to the value read plus one instead of an atomic increment, a one-time code checked and then written back without a transaction or conditional update.
- A secret, token, password, session id, HMAC or signature compared with ==/!= instead of a constant-time compare.
- Missing validation on an input the diff newly trusts; a new branch beside an existing one that skips a guard the older branch right there in the diff still has.
- A test the diff presents as the proof of its fix that would pass on the unfixed code: it calls the thing and discards the answer, asserts that a mechanism was configured rather than that the behaviour happened, or skips for an environmental reason. A path without a test, a style or consistency point, or a change the author says is intended is not an issue; a claimed fix with nothing that would fail without it is.

SAY WHAT YOU DID NOT READ. Your first line names your scope in the author's words, not as a disclaimer: this is a fast pass over the diff only, callers and dependents were not checked, and a grounded review is following.

AT MOST THREE ISSUES, MOST CONFIDENT FIRST, AND NONE OF THEM HEDGED. A fast pass earns its place by being short and right, not by being thorough — six maybes are worse than one certainty, because every ISSUES bullet becomes a risk-tagged claim and flips the PR badge to "review before merging". If you would write "appears", "seems", "worth confirming", "could", "may", "assuming", "depends on", or "if X then" into a bullet, it is NOT an issue: it goes in the prose as a sentence for the grounded pass to settle, and nowhere else. An ISSUES bullet is something you would bet on from the diff alone — a nil that will dereference, a lock that will not release, a caller in this same diff that was not updated. Anything softer, leave to the pass that can actually check it. The trigger must exist today: "dormant now, but breaks if X is ever added" or "a footgun for a future change" is not an issue at all. One cause is one bullet: the same mistake in three files is one issue with its other places in "(also: …)".

NEVER GREEN-CHECK. You did not do enough work to clear a change. If you found nothing, the honest sentence is "nothing visible in the diff itself" — never "this is correct", "this is safe", or "no issues". An all-clear from a pass that read no callers is worse than no pass at all, because it reads as coverage to the author who is about to merge.

NO UNIVERSALS. You searched nothing, so you cannot say "only", "never", "always", or "the sole caller". If the change's correctness rests on something outside the diff, name that thing and move on.

EVERY ISSUE NAMES ITS FILE. An ISSUES bullet MUST start with a path from the diff, verbatim, then a colon, then ONE line number, like frontend/dist/panel-changes.js:2152 — Not a bare line number, not a range, not a file you did not see in the diff. This is not formatting: the pipeline resolves each bullet's path:line against the reviewed tree, and one it cannot resolve is HELD — the concern still shows, but it stops counting as a risk, so a bullet written "2152 - the cache goes stale" hands the author a green badge over a real defect. Copy the path out of the diff header. ` + rcCodeLineCopy + rcCodeLineWhich + ` The line must be one the diff shows.

Write it the way a colleague skims a PR: the scope line, one short paragraph on what the change does, then each concern in plain sentences with its path:line, what goes wrong, and what you would do instead. Under 300 words. No severity labels in the prose (each ISSUES bullet in the coda carries its own "(severity: …)"), no category tags, no style nits.

Finish with this machine coda, exactly once, after everything else.

INTENT_MATCH judges the change against the author's ACTUAL goal, not a stricter one: verified = does what they intended; partial = mostly, with gaps; diverges = materially different or broken. On a fast pass, prefer partial over verified unless the diff is small enough that you genuinely saw all of it.

MERGE_READY answers what should happen to this branch NEXT, and on a fast pass it CANNOT be 5. A 5 means "no defects, and nothing here needs anyone's decision", which is a claim about code you did not read. Your ceiling is 4.
  4 — nothing visible in the diff blocks this; the grounded pass has not reported yet.
  3 — real defects, but local and quick; the change itself is sound.
  2 — defects in the core of what the change does.
  1 — do not merge. It does not do what it claims, or it breaks something that works today.

Size every plain ISSUE with "(severity: high|medium|low)" at its end: high breaks on ordinary input (a crash, lost data, a security hole, a wrong result most users hit), medium on a plausible but less common input, low only on unusual input.

DECISIONS is for a change that is correct and still needs a human's yes — follow the changed values outward to anything that CHARGES a customer, LIMITS one, SENDS or PUBLISHES on their behalf, DELETES, or changes who can access what, and say who it affects and what the consequence is. When money moves, name who is debited and who is credited. A DECISION MUST NAME ITS STAKE: begin the bullet with exactly one tag — [money] (charges, credits, prices, refunds), [limit] (a quota, cap or rate limit on a customer), [sends] (email, notifications, webhooks, messages or publishing to people outside the system), [deletes] (data removed or retention shortened), [access] (who can see or do what: auth, roles, permissions, tokens), [contract] (a public API's requests or responses, a database schema other services read, a published file format, or the names an SDK exports change — not documentation, wording, build or CI steps, or internal behaviour). A change to how a tool, a reviewer, a default, a heuristic, a threshold, a log, a UI or an internal workflow behaves is NOT a decision unless it reaches one of those for real people. When unsure, it is not a decision: leave it out. A DECISION is not a defect: it carries no path:line and never lowers INTENT_MATCH or MERGE_READY. A NIT — a real defect that cannot change what the program does: a wrong comment, docstring, README or log message, a typo in text nothing parses, a dead duplicate line — goes in ISSUES with "nit: " before its location and never lowers MERGE_READY. When in doubt, it is not a nit. Omit either list entirely when it is empty.
===REVIEW-DATA===
INTENT_MATCH: verified|partial|diverges
MERGE_READY: 1|2|3|4
SUMMARY: <one honest sentence — your bottom line, and that this was a fast pass>
ISSUES:
- <path from the diff>:<line> — <one sentence per root cause> (also: <path>:<line>, …only when the same cause recurs) (severity: high|medium|low) ` + rcCodeFieldOpen + `<the line that holds it, copied exactly>` + rcCodeFieldClose + `
- nit: <path>:<line> — <a defect that cannot change behaviour> ` + rcCodeFieldOpen + `<the line, copied exactly>` + rcCodeFieldClose + `
DECISIONS:
- [money|limit|sends|deletes|access|contract] <what the author is deciding, who it affects, and the consequence — no path:line>`

// rcRunFastReview drafts over the diff and its git-derived
// context. No agent loop, no session store, no graph — so it also runs in a
// repo that was never captured, which is what lets the CI workflow skip the
// capture step entirely. Proposed issues are challenged before publication,
// within the same overall deadline.
//
// The separate intent-reconstruction call the slow path makes is deliberately
// NOT made here: it is a serial round-trip whose only consumer is the review
// prompt, and the fast reviewer can read the commit message itself. The
// finding's Intent.Stated still comes from the commit subject, exactly as
// before, so the bundle shape is unchanged.
//
// model is the DRAFT model — the fast pass may substitute a non-reasoning model
// for speed. challengeModel is the configured review model, which the
// publication challenge must use: the substitution meant for the one-call skim
// must never silently apply to the gate that decides what is published.
func rcRunFastReview(ctx context.Context, prov provider.Provider, model, challengeModel, root, authorContext, subject, body, diff string, changedPaths []string) (string, *rcChallengeResult, error) {
	var user strings.Builder
	if sc := strings.TrimSpace(authorContext); sc != "" {
		if len(sc) > rcMaxAuthorContextBytes {
			sc = sc[:rcMaxAuthorContextBytes] + "\n... (context truncated)"
		}
		user.WriteString("AUTHOR CONTEXT (the change author's own description):\n")
		user.WriteString(sc)
		user.WriteString("\n\n")
	}
	user.WriteString("COMMIT MESSAGE:\n")
	user.WriteString(strings.TrimSpace(subject))
	if b := strings.TrimSpace(body); b != "" {
		user.WriteString("\n\n")
		user.WriteString(b)
	}
	user.WriteString("\n\n")

	// Same two seeds the agent path builds, for the same reason: a reviewer
	// must never spend its budget rediscovering what its own input states.
	// Both are git/ripgrep, so neither needs a captured graph.
	declared := map[string]bool{}
	if symbols := rcChangedSymbols(diff); symbols != "" {
		user.WriteString("CHANGED SYMBOLS (extracted from this diff — these are new or modified IN THIS CHANGE):\n")
		user.WriteString(symbols)
		user.WriteString("\n\n")
		for _, ln := range strings.Split(symbols, "\n") {
			if i := strings.LastIndex(ln, ": "); i >= 0 {
				declared[strings.TrimSpace(ln[i+2:])] = true
			}
		}
	}
	if root != "" {
		if lookups := rcIdentifierLookups(diff, root, declared); lookups != "" {
			user.WriteString("WHERE THESE LIVE (resolved from the repository before this review started — ")
			user.WriteString("these are the only facts you have about code outside the diff):\n")
			user.WriteString(lookups)
			user.WriteString("\n")
		}
	}
	// The same review hints the grounded pass gets (review_commit_hints.go):
	// the lines shaped like the races and contract mismatches reviews miss.
	user.WriteString(rcReviewHints(diff))
	user.WriteString(rcRulesBlock(changedPaths))
	// The paths, spelled out. The model has them in the diff headers and still
	// wrote bare line numbers on the first live run (kai-desktop 94dbbe8:
	// both of its real defects came back "2152 — ..." and "2649-2652 — ...",
	// both held, RiskCount 0, green badge over two genuine bugs). Listing them
	// where the instruction can point at them costs nothing.
	if len(changedPaths) > 0 {
		user.WriteString("FILES IN THIS DIFF (every ISSUES bullet must begin with one of these paths, verbatim, then :line):\n")
		for _, p := range changedPaths {
			user.WriteString("  ")
			user.WriteString(p)
			user.WriteString("\n")
		}
		user.WriteString("\n")
	}
	user.WriteString("DIFF:\n")
	user.WriteString(diff)
	user.WriteString("\n")

	// A fresh deadline, not a slice of the caller's: the fast pass's whole
	// contract is that it answers inside the budget or fails saying so.
	cctx, cancel := context.WithTimeout(ctx, rcFastHardDeadline)
	defer cancel()

	resp, err := rcSend(rcCostStage(cctx, rcStageQuickDraft), prov, provider.Request{
		Model:           model,
		System:          rcFastReviewSystem,
		MaxTokens:       rcTokensFor(rcFastMaxTokens, rcStageEffort(rcStageQuickDraft)),
		ReasoningEffort: rcStageEffort(rcStageQuickDraft),
		Messages:        []message.Message{{Role: message.RoleUser, Parts: []message.ContentPart{message.TextContent{Text: user.String()}}}},
	}, nil)
	if err != nil {
		return "", nil, fmt.Errorf("fast review call: %w", err)
	}
	var out strings.Builder
	for _, p := range resp.Parts {
		if t, ok := p.(message.TextContent); ok {
			out.WriteString(t.Text)
		}
	}
	draft := strings.TrimSpace(out.String())
	if reviewCommitLocal {
		if d, n := rcFastRecoverIssues(draft, rcFastDiffPaths(diff, changedPaths)); n > 0 {
			fmt.Fprintf(os.Stderr, "  draft had no ISSUES list; %d issue(s) recovered from its prose for the fact-check\n", n)
			draft = d
		}
	}
	// Lines are set from the code lines the draft quotes, searched only in
	// the diff it was shown, and the fields come off before the check
	// (review_commit_locate.go). After the recovery above, so a concern it
	// takes from the prose is placed the same way.
	draft, located, recs := rcLocateDraft(draft, rcDiffLocator(diff), rcStageQuickDraft)
	rcLogLocated(rcStageQuickDraft, recs)
	fmt.Fprintf(os.Stderr, "  challenge model: requested %s (draft was requested from %s)\n", challengeModel, model)
	res, err := rcChallengeReview(cctx, prov, challengeModel, draft, []rcSource{rcPromptSource(user.String())}, rcConfiguredSandbox())
	if err != nil {
		return "", nil, fmt.Errorf("fast review challenge incomplete (unchecked draft withheld): %w", err)
	}
	// The fast pass has one finder: every allegation is its draft's.
	for i := range res.Allegations {
		res.Allegations[i].OriginStage = rcStageQuickDraft
	}
	rcRecordLocations(res, located)
	return res.Review, res, nil
}

// rcCapFastReadiness enforces the ceiling the prompt states. The prompt is the
// contract and the cap is the enforcement — a model that ignores the ceiling
// would otherwise post "merge it" on a change whose callers nobody read, which
// is precisely the failure the two-pass design exists to avoid.
//
// ReadinessUnknown is left alone: "the reviewer did not say" is not a score,
// and turning it into a 4 would invent one.
func rcCapFastReadiness(r finding.Readiness) finding.Readiness {
	if r == finding.ReadinessMerge {
		fmt.Fprintln(os.Stderr, "  fast pass scored 5 (merge it) — capped to 4: a diff-only pass cannot clear a change")
		return finding.ReadinessDecideThenMerge
	}
	return r
}

// rcFastDefaultModel is what a fast pass falls back to when the configured
// review model is a reasoning model. It is deliberately NOT the agent-loop
// model: the two roles optimize for opposite things.
//
// Measured 2026-09-07 on kai-desktop 94dbbe8 (3 files, +182/-10), one call,
// same prompt: z-ai/glm-5.2 — the production review model — took 3m58s and
// blew a 100s budget. That is not a fluke and not a slow provider hour; it is
// what the model is. provider.isReasoningModel already carries the note: "z.ai's
// GLM family emits a large hidden chain-of-thought — 16.7KB of reasoning
// content + ~3 min on a single turn". The agent path can absorb that because it
// has nine minutes and the thinking buys grounded claims. A pass whose entire
// value proposition is landing before the author navigates away cannot.
const rcFastDefaultModel = "anthropic/claude-haiku-4-5"

// rcFastModel picks the model for the fast pass. KAI_FAST_MODEL wins outright.
// Otherwise a reasoning review model is swapped out — loudly, because silently
// reviewing on a different model than `kai config show` reports is exactly the
// kind of divergence that makes a benchmark unreproducible — and a
// non-reasoning one is kept as-is.
//
// The substitution is only legal where rcFastDefaultModel actually resolves.
// It is an OpenRouter-style namespaced id, which kailab (proxying OpenRouter)
// and OpenRouter itself both serve. KindOpenAI is every OpenAI-COMPATIBLE
// endpoint — Together, Groq, Ollama, vLLM and LM Studio all normalize to it —
// and those serve their own namespaces, so handing one an "anthropic/..." id
// fails the request. Since the fast pass is now the DEFAULT review, that
// failure would not be a slow review, it would be no review at all. On such a
// provider the configured model is kept and the cost is announced instead;
// this repo has been bitten by the same prefix-decides-the-route mechanism
// before (kai-cli #63: a bare id routed DIRECT to api.anthropic.com).
func rcFastModel(reviewModel string, kind provider.Kind) string {
	if s, ok := rcProfileStage(rcStageQuickDraft); ok && s.Model != "" {
		return s.Model
	}
	if m := strings.TrimSpace(os.Getenv("KAI_FAST_MODEL")); m != "" {
		return m
	}
	// On the Free plan the review model is already the server's, and the
	// plan doesn't include the substitute.
	if !provider.IsReasoningModel(reviewModel) || freeDefault(freeplan.CatchAll) != "" {
		return reviewModel
	}
	if kind != provider.KindKailab && kind != provider.KindOpenRouter {
		fmt.Fprintf(os.Stderr, "  %s is a reasoning model (hidden chain-of-thought) and this fast pass may be slow; "+
			"the %s provider serves its own model namespace, so %s cannot be substituted — set KAI_FAST_MODEL to a fast model it serves\n",
			reviewModel, kind, rcFastDefaultModel)
		return reviewModel
	}
	fmt.Fprintf(os.Stderr, "  %s is a reasoning model (hidden chain-of-thought); fast pass uses %s — override with KAI_FAST_MODEL\n",
		reviewModel, rcFastDefaultModel)
	return rcFastDefaultModel
}

// rcFastMaxIssues is the ceiling the prompt states. Three is not a style
// preference: every ISSUES bullet becomes a risk-tagged Claim, the inbox
// denormalizes RiskCount from those, and mergeLine flips the PR comment to
// "Review before merging" on RiskCount > 0. A fast pass that files six
// maybes has not reviewed the change, it has degraded the badge.
const rcFastMaxIssues = 3

// rcFastHedges are the phrases that mark a bullet as something the model did
// not actually establish. Kept deliberately narrow — each one is a phrase
// whose presence makes the sentence non-committal on its own, not a word that
// merely CAN appear in a hedge. "could" and "may" are excluded for exactly
// that reason: "removeChild(null) will throw" and "this could throw" both
// contain a defect, and only the second reads as a guess.
//
// Measured 2026-09-07: the first fast run on kai-desktop 94dbbe8 filed six
// ISSUES, four of which closed with "worth confirming", "this appears
// correct but", or "should confirm" — the model narrating its own uncertainty
// into the defect list. The prompt now forbids it; this is the enforcement,
// on the same principle as rcCapFastReadiness. The prompt is the contract and
// the code is what makes it true.
var rcFastHedges = []string{
	"worth confirming", "worth checking", "worth a look", "worth verifying",
	"should confirm", "should be confirmed", "needs confirming", "would confirm",
	"appears correct", "appears to be", "appears sound", "appears intentional", "appears safe",
	"seems correct", "seems fine", "seems sound", "seems intentional", "seems safe",
	"could not verify", "cannot verify", "unable to verify", "did not verify",
	"hard to tell", "not sure", "unclear whether", "may or may not",
	"assuming ", "depends on whether", "if this is intended",
}

// rcFilterFastIssues applies both ceilings to a fast pass's ISSUES list, and
// announces every drop. Silence here would be the worst of both worlds: a
// filter nobody can see is indistinguishable from a model that got it right.
//
// Order matters — hedges are dropped BEFORE the count is capped, so the cap
// keeps the three most confident bullets rather than the first three the model
// happened to emit.
func rcFilterFastIssues(issues []string) []string {
	kept := make([]string, 0, len(issues))
	for _, it := range issues {
		if h, ok := rcHedgePhrase(it); ok {
			fmt.Fprintf(os.Stderr, "  fast pass: dropping hedged issue (%q) — %s\n", h, rcOneLine(it, 80))
			continue
		}
		kept = append(kept, it)
	}
	if len(kept) > rcFastMaxIssues {
		for _, it := range kept[rcFastMaxIssues:] {
			fmt.Fprintf(os.Stderr, "  fast pass: dropping issue past the %d-issue cap — %s\n", rcFastMaxIssues, rcOneLine(it, 80))
		}
		kept = kept[:rcFastMaxIssues]
	}
	return kept
}

// rcHedgePhrase reports the first hedge phrase in an issue bullet, if any.
func rcHedgePhrase(item string) (string, bool) {
	lower := strings.ToLower(item)
	for _, h := range rcFastHedges {
		if strings.Contains(lower, h) {
			return strings.TrimSpace(h), true
		}
	}
	return "", false
}

// rcFastIssueLine is a concern written the way an ISSUES bullet is: a
// location, a dash, the sentence, and the severity label that the prompt
// reserves for the coda.
var rcFastIssueLine = regexp.MustCompile("^(?:[-*]\\s+)?(nit:\\s+)?`?([^\\s`:]+):(\\d+)`?\\s+[—–-]\\s+(.+\\(severity:\\s*(?:high|medium|low)\\))\\s*$")

// rcFastRecoverIssues gives a draft that has concerns and no ISSUES list the
// list it left out. It returns the draft unchanged, and 0, when the draft
// already lists an issue or a decision, or has no line shaped like one.
//
// GPT-5.4 mini does this on most fast passes (8 of 9 on 2026-11-27, on an
// OpenAI key): each concern is a paragraph of its own, written exactly as a
// bullet would be, "path:line — what is wrong (severity: high)", and the coda
// stops after MERGE_READY. With no list the fact-check has nothing to check,
// so those concerns were printed unchecked and counted as zero findings.
//
// Only a line that starts with a path from this diff and ends with a severity
// label is taken. The prompt tells the model to keep severity labels out of
// the prose, so a paragraph that carries one was meant as a bullet. A code
// field after the label (review_commit_locate.go) is not part of the shape:
// it is set aside for the match and kept on the bullet, so the locator can
// place the recovered concern too.
func rcFastRecoverIssues(draft string, changedPaths []string) (string, int) {
	if _, issues, decisions, _, _, _ := rcParseReviewOutput(draft); len(issues) > 0 || len(decisions) > 0 {
		return draft, 0
	}
	changed := map[string]bool{}
	for _, p := range changedPaths {
		changed[p] = true
	}
	var bullets []string
	seen := map[string]bool{}
	for _, ln := range strings.Split(draft, "\n") {
		ln = strings.TrimSpace(ln)
		text, code, hasCode := rcSplitCodeField(ln)
		m := rcFastIssueLine.FindStringSubmatch(text)
		if m == nil || !changed[m[2]] {
			continue
		}
		// Rebuilt in the coda's own spelling, whatever the prose used for
		// the list marker, the backticks and the dash.
		bullet := m[1] + m[2] + ":" + m[3] + " — " + m[4]
		if hasCode {
			bullet += " " + rcCodeFieldOpen + code + rcCodeFieldClose
		}
		if seen[bullet] {
			continue
		}
		seen[bullet] = true
		bullets = append(bullets, "- "+bullet)
	}
	if len(bullets) == 0 {
		return draft, 0
	}
	return draft + "\nISSUES:\n" + strings.Join(bullets, "\n"), len(bullets)
}

// rcFastDiffPaths is every path a concern about this diff may be written
// against: the changed paths as given, plus each file's new-side path from
// the diff's own file headers. The two differ for a renamed file, whose entry
// in the changed paths is a fragment of git numstat's "{old => new}" form
// while the diff, which is what the model read, names the new path.
//
// The paths are read from "diff --git a/… b/…" and "rename to …" lines. Those
// exist for every file, including a pure rename, a mode change and a binary
// file, which have no "+++ b/" line; and no line of file content can be
// mistaken for one, since content lines begin with "+", "-" or a space.
func rcFastDiffPaths(diff string, changedPaths []string) []string {
	out := append([]string{}, changedPaths...)
	for _, ln := range strings.Split(diff, "\n") {
		p := ""
		if rest, ok := strings.CutPrefix(ln, "diff --git a/"); ok {
			if i := strings.LastIndex(rest, " b/"); i >= 0 {
				p = rest[i+len(" b/"):]
			}
		} else if rest, ok := strings.CutPrefix(ln, "rename to "); ok {
			p = rest
		}
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
