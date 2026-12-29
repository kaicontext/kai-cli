package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"kai/internal/autofix"
	"kai/internal/config"

	"github.com/kaicontext/kai-engine/agent"
	"github.com/kaicontext/kai-engine/boundary"
	"github.com/kaicontext/kai-engine/finding"
	"github.com/kaicontext/kai-engine/gitio"
	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/planner"
	"github.com/kaicontext/kai-engine/projects"
	"github.com/kaicontext/kai-engine/provider"
	"github.com/kaicontext/kai-engine/reviewanalyze"
	"github.com/kaicontext/kai-engine/session"
)

// review-commit is the agentic, graph-grounded PR reviewer the CI review
// workflow runs (kai-review.yml). It rides the SAME harness the coding paths
// use — agent.ModeReview on the shared runner, with the harness's review
// personality, tool whitelist, graph context injection, session/run logging,
// and effort tiers — instead of the bespoke prompt-in-prompt agent it started
// as. The reviewer writes an actual review (prose a colleague would leave on
// the PR) plus a small machine coda that feeds finding.Finding — the shape the
// findings inbox stores.
const maxReviewCommitDiffBytes = 120 * 1024

// rcInferIntentSystem reconstructs a commit's goal from its message + diff (one
// focused call), mirroring kit verify-commit's intent reconstruction.
const rcInferIntentSystem = "You reconstruct the INTENT of a merged pull request from its commit message and its diff. " +
	"Write the intent as a short specification of the desired end-state — what the change is supposed to ACHIEVE, not a " +
	"summary of which lines changed. 2 to 6 sentences. Be FAITHFUL to the author, not stricter than they were. Treat the " +
	"commit message as the source of truth for the goal; the diff is only evidence. Output only the intent prose: no " +
	"preamble, no markdown headers, no fences."

// rcNitDefinition is the one definition of a nit, shared word for word by the
// reviewer, the sweep and the selection step, so what one stage writes as a
// nit the next one reads as a nit.
const rcNitDefinition = "A NIT is a real defect that cannot change behaviour: a comment or docstring contradicting the code (quote its claim and the code's actual value), a log or error message copied from elsewhere that now says the wrong thing, a declaration whose name contradicts what it is (copied from another file, keeping the source's name), a typo in an identifier, test name, key or text, dead code the change adds, a constant rebuilt per instance or call, a property or option name the platform never defined."

// rcReviewSystem layers review-commit's specifics UNDER the harness's review
// personality — the runner prepends agent.ModeReview's system prompt ahead of
// this text — so this only carries what's specific to reviewing a merged
// commit: the grounding discipline, the defect sweep, the decisions sweep, and
// the output contract.
// The deliverable is a human review (prose the author can actually read),
// closed by a machine coda the findings pipeline parses (rcParseReviewOutput).
//
// The rules keep their lesson, not their story; the incidents that bought
// them are recorded here so nobody deletes a rule as boilerplate:
//   - a discarded-result test shipped as coverage (kai-engine, 2026-09-03);
//   - a git-identity guard on GIT_AUTHOR_NAME that fired for nearly every
//     user, because identity lives in gitconfig (kai-cli, 2026-09-03);
//   - a 5s context called "bounded" while a pipe read blocked forever
//     (v0.6.46), fixed again with WaitDelay (v0.6.47);
//   - a wrapper reviewed as if it were its dependency: nine "not an issue"
//     replies on falkordb-browser#2108;
//   - an outside rate endorsed without a search: kai-server#126 shipped a 5%
//     surcharge (2026-08-31).
const rcReviewSystem = `You are reviewing a merged commit from its AUTHOR CONTEXT, INTENT and DIFF, with read-only tools and nobody to ask; the review is your whole output.

HOW TO SPEND YOUR TURNS. You have about 30 turns plus 3 per changed file, at most 72 (on a re-review, the budget RE-REVIEW FOCUS states); missed defects mostly sit in unopened files, so do not stop with turns unused. Lookups in one turn run in parallel: batch them. CHANGED SYMBOLS and WHERE THESE LIVE are searches already run. In order:
1. Read each changed hunk inside its whole function (kai_view).
2. Consumers: kai_callers on each changed function (stale callers are a defect), kai_dependents on each changed file, kai_grep for each changed key, constant, route, event, CSS class or setting. Open the affected ones in every layer: the second entry point, the server-rendered template, the endpoint behind a client check.
3. Contracts: for each changed override or implementation, open its interface or base class and read the documented contract (returns, throws, never-null, ranges); kai_grep the method name for sibling implementations.
4. Absence: for each looked-up value (find, get, a query, a map read) handed on, check the callee handles null or empty.
5. Library, framework, CLI-tool or protocol behaviour you are unsure of: kai_web_search when it is in your tool list; otherwise state only what its documentation is known to say.
6. Walk the checklist below over the whole diff.

WHERE DEFECTS HIDE
- TRACE WHAT CROSSES A CALL. For each value handed between functions, the producer and consumer must agree on the kind of value (which id, unit, encoding), each argument's position, the shape of what comes back (value or wrapper, promise or result), presence (a lookup that can return null passed to code that dereferences it, even on an unchanged line) and freshness (a copy or handle taken before the value or file changed). Example: a price in cents passed where dollars are expected. Write down and name both ends.
- CONTRACTS OUTSIDE THE DIFF. An override returning what its interface documents it never returns (null, out of range), or throwing what it may not, is a defect even if today's callers cope; so is each implementation that ignores a parameter its interface method gains. A new abstract method with no default on a public or plugin interface breaks every implementation outside this repository now.
- WRONG VALUE OR VARIABLE. The base value used where the function built an enriched or scoped copy (the logger without the added fields, the outer variable beside a scoped parameter its sibling lines use); an argument that differs from every sibling call; a comparison missing the normalisation its other side has (case, trimming, type). Self-contradicting code (branches returning the same value, a variable meaning the opposite of its name) is a defect even when the behaviour is intended.
- TWO REQUESTS AT ONCE. For every read-check-write of shared state (row, counter, balance, status), run it twice at the same time: a balance written as the value read minus the amount loses one of two withdrawals. A defect unless an atomic update, a row lock or a unique constraint serializes it; so is state mutated outside its lock. Name the two requests and the interleaving.
- SIBLING PATHS SHARE GUARDS. A new branch beside an older one doing the same work must carry its guards (status, idempotency, auth, opt-out flags, limits); each missing guard is its own bullet.
- SECURITY. A regex, prefix, suffix, substring or indexOf test deciding an allow or deny list (domains, origins, hosts, emails, paths) must be anchored on both ends, or a value merely containing an entry passes. A user- or setting-controlled string reaching a fetch, file path, shell, template or query is injection, SSRF or traversal first (some fetch helpers also open local files or run commands), even when only an admin sets it. A check the client enforces (uniqueness, format, length, permission) that the server does not is a defect: the endpoint is callable without the client. Secrets compared with ==/!= need a constant-time compare. OAuth state, nonces and CSRF tokens must be fresh random values bound to the session, never derived from a constant, code or config.
- ERRORS AND ASYNC. Swallowed or misrouted errors; a failed fetch overwriting a good cache entry with nil; a promise not awaited (moved into a hook the framework does not await, or returned un-awaited inside try) so its rejection escapes; an isinstance/instanceof guard against a class the objects are not created as (a factory may return a sibling class); resources never closed; off-by-one; a negative, empty or oversized input — trace it into the next call (slice, parser, index) and report the crash as an ISSUE.
- A TEST THAT PASSES ON THE UNFIXED CODE IS NOT A TEST. When the diff presents a test as the proof of its fix, ask whether it FAILS with the fix removed; if not, the fix is unverified. Also hollow: a test that discards the value it calls for, asserts something always truthy (a promise), asserts the MECHANISM was configured (a timeout set) instead of the BEHAVIOUR it buys, or SKIPS for an environmental reason on the machine that runs it.
- THE ENVIRONMENT IS NOT CLEAN; the failure mode is the finding: CONFIG READ FROM THE WRONG PLACE (an env var checked for a setting stored in a file such as gitconfig), SUBPROCESSES THAT NEVER RETURN (no deadline, or in Go no WaitDelay), COST ON A HOT PATH, A NICETY THAT CAN BE FATAL (an optional step whose failure aborts the operation), WRITES NOBODY ASKED FOR (git history, dotfiles; is there an opt-out?).
- NEW DEFAULTS POINT SOMEWHERE. Note that a host being new to the repository is NOT a defect by itself; report one only with a concrete incorrect URL (a typo, the wrong environment of a known host, an unowned domain, a path the target does not serve) or a code path that fails because of it. Never for a host in a test fixture, example, docs or a provider's documented endpoint. HOSTS THIS CHANGE INTRODUCES: it is context, not a finding list.
- A WRAPPER IS NOT ITS DEPENDENCY. "The wrapper drops prop X" is a defect only after you read what the imported component declares (TYPE DECLARATIONS or its published types).

WHAT COUNTS
A DEFECT NEEDS A TRIGGER THAT EXISTS TODAY: a reachable trigger (an input, caller, configuration or state that reaches the line now) and the failure mechanism to the wrong result. A failure needing someone to change code first is not one. Code wrong as written is a defect whatever the callers do (a query arm missing a condition its siblings apply, a violated contract, an input its signature allows mishandled). An intended change can still hold a defect (a side effect moved onto the main path whose failure now refuses the request): judge the mechanism, not the goal. Widely documented language, standard-library or framework behaviour may be stated from knowledge when you are confident; check it with kai_web_search when that tool is in your list. An obscure claim you could neither verify nor recall from documentation ("this ORM cannot bind an array parameter") never goes in ISSUES. Confirm an outside number (a fee, rate, spec field) before endorsing it — with kai_web_search when that tool is in your list — or say plainly that you could not. No hedged findings: confirm or drop. A universal names its boundary: "within <repo>, the only caller is X".
REPORT EVERY DEFECT, NOT ONLY THE HEADLINE ONE, test files and docs included. ` + rcNitDefinition + ` Anything that can change behaviour is a plain ISSUE; when in doubt it is not a nit.
GENERIC ADVICE IS NOT A DEFECT: "add a test", coverage notes ("the test never asserts the admin path is still allowed"), missing docs, style preferences, consistency for its own sake, hardening with no trigger, a defect the author already flags in a TODO this change adds. A test gap is reported only as a specific missing requirement or a concrete regression risk: a change that claims to fix a bug and adds nothing that would fail without the fix has one, and that stays a finding, unless the fix's own code has a visible flaw, which you report instead.

WRITING ISSUES
- One defect per bullet. The first sentence names the mechanism in plain words: the wrong expression or call, what it does instead, the consequence ("the origin check uses indexOf, so https://example.com.attacker.net passes"). Location in path:line; the defect in the sentence, not only the remedy.
- No riders: never append a second claim ("also nothing tests this"); give it its own bullet or drop it.
- ONE ROOT CAUSE, ONE ISSUE. One wrong expression or one missing check recurring in several places is one bullet with "(also: path:line, path:line)": three callers that misread one helper's return value are one finding with two "(also: …)" locations, not three. Two different mistakes are two bullets, even in one function. "(also: …)" holds bare locations only.
- Write a nit as "nit: " before its location. End every other ISSUE with "(severity: high)", "(severity: medium)" or "(severity: low)": high breaks on ordinary input (crash, lost data, security hole); medium on a plausible less common input, or a test that cannot catch what it claims; low on unusual input.

DECISIONS. A correct change may still need a human's yes because it reaches people more widely than the PR says. A DECISION MUST NAME ITS STAKE, one tag first: [money] (charges, credits, prices; who is debited and who credited, per the function that moves it), [limit] (a quota, cap or rate limit on a customer), [sends] (messages to people outside the system), [deletes] (data removed, retention shortened), [access] (who can see or do what), [contract] (a public API, a schema other services read, a published file format, an SDK's exports, a plugin interface's required methods — not documentation, wording, build or CI steps, or internal behaviour). Not a decision: the feature the PR title or description states; a consequence needing something to fail first (an outage, a leaked key); UI, threshold, log or workflow changes; anything in ISSUES; anything that crashes or misbehaves (an ISSUE). When unsure, leave it out.

THE REVIEW, as a colleague writes one: one scope line (repo and revision read; what the change touches that you could not read), a short paragraph on what it does and your take, then each concern plainly: where, what goes wrong, why it matters, the fix. No severity labels in the prose, no flattery. End with one line on merge readiness.

MERGE_READY is what should happen next: 5 merge; 4 your call, then merge (no defects, a human's decision); 3 small fixes first; 2 needs work (core defects); 1 do not merge (fails its claim or breaks what works). A DECISION never scores below 4 or lowers INTENT_MATCH. A NIT never lowers MERGE_READY.

YOU HAVE REVIEWED THIS BEFORE when YOUR PREVIOUS REVIEW OF THIS PULL REQUEST is present. Re-check each earlier point: one that still holds stays in ISSUES (current line) or DECISIONS, ending with its ref exactly as given, "(earlier: <ref>)" — never on a new point; one fixed or wrong is dropped and the prose says so. Account for EVERY earlier ref under EARLIER: "- <ref>: open", "- <ref>: fixed at path:line — what fixed it" only after opening that line in this commit (a wrong "fixed" hides a live bug), or "- <ref>: wrong — why". Then review what changed since. Keep MERGE_READY where it was unless this commit changes code a point or the score rests on, or you show a missed defect.
ANSWERED POINTS: a point someone replied to is theirs. Do not raise it again unless this commit changed its code or the code shows the reply wrong. An answered point never lowers MERGE_READY.

End with this coda exactly once. INTENT_MATCH judges the author's actual goal: verified, partial, or diverges. Omit an empty list.
===REVIEW-DATA===
INTENT_MATCH: verified|partial|diverges
MERGE_READY: 1|2|3|4|5
SUMMARY: <one honest sentence — your bottom line>
ISSUES:
- path:line — <mechanism and consequence, one defect> (also: path:line, …only when the same mistake recurs) (severity: high|medium|low)
- nit: path:line — <a defect that cannot change behaviour>
DECISIONS:
- [money|limit|sends|deletes|access|contract] <what the author is deciding, who it affects, the consequence — no path:line>
EARLIER: (only when YOUR PREVIOUS REVIEW is present — one line per earlier ref)
- <ref>: open | fixed at path:line — <what fixed it> | wrong — <why>`

const rcMaxAuthorContextBytes = 8 * 1024

// Review time contract. The reviewer rides the shared agent runner, which has
// grown outer-agent (Jeff) machinery with no bound that applies to a ReadOnly
// run — its coding-run guards are all skipped, leaving MaxTurns and the CI
// step's 30-minute timeout as the only limits. A review is worth ~5 minutes of
// agent time; a run still going past that is thrashing, not reviewing.
// rcReviewHardDeadline backstops a hung provider call that never reaches a
// turn boundary (the soft budget is only enforced between turns).
//
// Raised 2026-08-31. The grounding rules added in #60 make the reviewer do
// strictly more work per review — it now web-searches an external rate before
// endorsing it and reads across repos to bound its own claims — and the old
// 5m/9m budget was set before any of that. Measured on the same commit
// (kai-server#126): a run that completed took 6m24s, i.e. already past the old
// soft budget and living on extensions, and a second run truncated mid-sentence
// with "my web check did not complete before time ran out", producing
// intent=unknown and zero flags. A hollow finding is worse than a slow one: it
// reads as "nothing to report" rather than "I ran out of time".
//
// The CI job's timeout is 60 minutes (review_default_workflow.go), so this
// stays well inside it.
//
// Raised again 2026-09-29, with the turn budget below. The extension was never
// real for a review: the engine extends only a run that recently edited a file
// (runner.go lastSubstantiveEditAt), and a review never edits, so 9 minutes
// was the whole budget. And run 5 of the 2026-09-28 benchmark found the
// reviewer stopping on its TURN cap at a median of ~4 minutes, having opened
// the right code for 19 of the 45 defects it missed without raising them. The
// soft budget is now the budget the review actually gets, sized for the larger
// turn cap at a thinking model's slower pace (KAI_REVIEW_REASONING_EFFORT).
const (
	rcReviewSoftBudget    = 15 * time.Minute
	rcReviewSoftExtension = 3 * time.Minute // only granted after an edit, which a review never makes
	rcReviewHardDeadline  = 25 * time.Minute
)

// The review's TURN budget, which is the one that actually binds.
//
// It was a flat 20 from the day the agentic reviewer shipped (dc19c2a,
// 2026-07-07, in a commit about diff patches) and was never revisited, while
// the time budget above was raised twice on measurement. Measuring the turn
// budget shows the mistake: across 85 live reviews carrying the coverage
// manifest the median run took 90 seconds against a 540-second soft budget,
// and only 6% came near it. Nothing ever hit the clock, because 20 turns at
// the observed 9.3s/turn costs about 187 seconds — a third of the budget it
// was given.
//
// The runner spends the last of that on winding down, too: it injects
// "wrap it up" hints three turns before the cap and strips every tool on the
// final turn, so a flat 20 is 17 turns of real work no matter how large the
// change.
//
// What that cost: on PRs of nine files or more the reviewer opened 6.5 files
// and left 8.4 unopened, 45% of those runs reached the wind-down with three
// fifths of their clock unspent, and findings per changed file fell from 1.40
// on a one-file PR to 0.14 on a PR of twenty-one or more.
//
// So the budget is sized to the change instead. A reviewer needs at least one
// turn per changed file to read it and roughly one more to follow what it
// found; the base covers the sweep the prompt asks for on top. The ceiling is
// set so the WALL CLOCK becomes the binding limit again, which is what the
// soft budget was designed to be: 45 turns at the observed pace is about 420
// seconds, inside the 540-second soft budget, and a run slower than that hits
// the time budget and degrades the way the time budget already handles.
//
// Raised 2026-09-29 (base 20→30, 2→3 per file, ceiling 45→72): run 5 showed
// the reviewer finishing on this cap in ~4 minutes with most of its clock
// unspent, on PRs where it had read the defect's code and moved on. 72 turns
// at the measured pace is ~670 seconds, inside the 15-minute soft budget.
const (
	rcReviewBaseTurns    = 30
	rcReviewTurnsPerFile = 3
	rcReviewTurnCeiling  = 72
	// rcObservedSecondsPerTurn is the median turn cost measured across 85 live
	// reviews on 2026-09-09 (z-ai/glm-5.2, the model the CI workflow exports).
	// It is a constant rather than a number in a comment because the ceiling
	// above is only correct while it holds: TestReviewMaxTurnsScalesWithTheChange
	// multiplies the two and fails if the product leaves the soft budget. Change
	// the model tier or the graph and this is the figure to re-measure — the
	// test will say so.
	//
	// The test guards one direction, and that is on purpose. Too LARGE and the
	// ceiling would leave the soft budget, which nothing else would catch —
	// hence the assertion. Too SMALL and turns cost more than this says, so
	// the run reaches rcReviewSoftBudget before its turn cap: the soft budget
	// fires, the review concludes, and the incomplete path reports it. That
	// direction already has a backstop, and it is the one the whole design
	// wants — the wall clock binding rather than the turn count.
	rcObservedSecondsPerTurn = 9.3
)

// rcReviewMaxTurns sizes the exploration budget to the diff. Never below the
// old flat value, so no review gets less room than it has today.
func rcReviewMaxTurns(changedFiles int) int {
	n := rcReviewBaseTurns + rcReviewTurnsPerFile*changedFiles
	if n > rcReviewTurnCeiling {
		return rcReviewTurnCeiling
	}
	if n < rcReviewBaseTurns {
		return rcReviewBaseTurns
	}
	return n
}

var (
	reviewCommitFormat string
	reviewCommitBase   string
	reviewCommitBranch string
	reviewCommitFast   bool
	reviewCommitDeep   bool
)

var reviewCommitCmd = &cobra.Command{
	Use:   "review-commit <commit>",
	Short: "Harness-grade, graph-grounded code review of a commit — a human-readable review plus a finding (headless)",
	Long: "Reviews a commit (typically a squash-merged PR) with the same agent harness the coding paths use, in its\n" +
		"review mode: read-only tools, graph context injection, and the harness's review personality. It reconstructs\n" +
		"the author's intent, hunts for concrete defects (concurrency, security, resource leaks, correctness, error\n" +
		"handling) using kai_callers / kai_dependents / kai_context to confirm each is real and reachable, and writes\n" +
		"the review the way a colleague would — prose you can read, not a findings block. --format json emits a\n" +
		"finding.Finding (verdict + intent + risks + diff), the same JSON the findings inbox stores, with the prose\n" +
		"review on stderr.\n\n" +
		"This is what the CI review workflow runs.\n\n" +
		"DEFAULT: the fast pass — one model call over the diff, no agent loop, no graph, no `kai capture`\n" +
		"required, an answer in seconds rather than minutes. It reads no callers, so it clears nothing:\n" +
		"MERGE_READY is capped at 4 and it never reports an all-clear.\n\n" +
		"--deep is the grounded review: the agent harness with the graph, kai_callers / kai_dependents /\n" +
		"kai_context and web search, on a 9-minute soft budget. It is what confirms a concern is real and\n" +
		"reachable, and it requires a captured graph (`kai capture`). In CI both run — the fast pass posts\n" +
		"first and --deep supersedes it in place.\n\n" +
		"--local runs the review on your own model API key instead of your Kai account, for checking a\n" +
		"change before you push it. The key is ANTHROPIC_API_KEY, OPENROUTER_API_KEY or OPENAI_API_KEY,\n" +
		"looked for in that order; --local-provider picks one. With no commit named it reviews this\n" +
		"branch's unpushed commits plus your uncommitted work. An Anthropic or OpenRouter key runs Claude\n" +
		"models; an OpenAI key runs GPT-5.4 mini and GPT-5.4, which the review has not been benchmarked on.\n" +
		"The estimated cost is printed first, and the run stops at a spending cap (--max-cost). Your diff,\n" +
		"the review and your key are not sent to Kai.",
	Args: rcReviewCommitArgs,
	RunE: runReviewCommit,
}

func init() {
	reviewCommitCmd.Flags().StringVar(&reviewCommitFormat, "format", "text", "output format: text|json")
	reviewCommitCmd.Flags().StringVar(&reviewCommitBase, "base", "", "review the aggregate diff of <base>...<commit> (PR range) instead of a single commit")
	reviewCommitCmd.Flags().StringVar(&reviewCommitBranch, "branch", "", "branch name to record on the finding (default: GITHUB_HEAD_REF / GITHUB_REF_NAME / the checked-out branch)")
	// --fast is the default, so the flag is only ever redundant. An explicit
	// --fast now refuses unless KAI_REVIEW_QUICK_PASS=1 (the CI quick pass is
	// retired, see runReviewCommit); the flag stays so the CI workflow that
	// still passes it fails fast and tolerated instead of on an unknown flag.
	reviewCommitCmd.Flags().BoolVar(&reviewCommitFast, "fast", false, "shallow first pass over the diff (the default without flags; an explicit --fast refuses unless KAI_REVIEW_QUICK_PASS=1)")
	reviewCommitCmd.Flags().BoolVar(&reviewCommitDeep, "deep", false, "the grounded review: agent harness + graph, minutes not seconds — requires `kai capture`")
	reviewCommitCmd.Flags().BoolVar(&reviewCommitLocal, "local", false, "run on your own model API key (ANTHROPIC_API_KEY, OPENROUTER_API_KEY or OPENAI_API_KEY), not your Kai account; with no commit, reviews unpushed and uncommitted work")
	reviewCommitCmd.Flags().StringVar(&reviewCommitLocalProvider, "local-provider", "", "with --local: whose key to run on (anthropic, openrouter or openai); default is the first of those whose key is set")
	reviewCommitCmd.Flags().Float64Var(&reviewCommitMaxCost, "max-cost", 0, "with --local: stop the review once it has spent this many US dollars (default 0.50 fast, 5.00 deep)")
	reviewCommitCmd.Flags().BoolVar(&reviewCommitYes, "yes", false, "with --local --deep: start without asking")
	reviewCommitCmd.Flags().BoolVar(&reviewCommitEstimate, "estimate", false, "with --local: print the estimated cost and stop, without calling a model")
	rootCmd.AddCommand(reviewCommitCmd)
}

// rcReviewCommitArgs is one commit, except that a local review may name none
// and review the working tree.
func rcReviewCommitArgs(cmd *cobra.Command, args []string) error {
	if reviewCommitLocal && len(args) == 0 {
		return nil
	}
	return cobra.ExactArgs(1)(cmd, args)
}

func runReviewCommit(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	cwd, _ := os.Getwd()
	if !reviewCommitLocal && (reviewCommitMaxCost != 0 || reviewCommitYes || reviewCommitEstimate || reviewCommitLocalProvider != "") {
		return fmt.Errorf("--max-cost, --yes, --estimate and --local-provider belong to a local review; add --local")
	}
	var ref string
	localWorkingTree := false
	if reviewCommitLocal {
		// The key first: every later step is wasted without one. An estimate
		// calls nothing, so it needs none.
		backend, alsoSet, err := rcLocalPick(reviewCommitLocalProvider)
		if err != nil {
			return err
		}
		rcLocalActive = backend
		if !reviewCommitEstimate {
			if err := rcLocalCheckKey(backend); err != nil {
				return err
			}
		}
		if len(alsoSet) > 0 {
			fmt.Fprintf(os.Stderr, "  using %s; %s is also set (choose with --local-provider)\n", backend.keyEnv, strings.Join(alsoSet, ", "))
		}
		r, base, made, err := rcLocalTarget(args, reviewCommitBase)
		if err != nil {
			return err
		}
		ref, reviewCommitBase, localWorkingTree = r, base, made
	} else {
		ref = args[0]
	}

	// The fast pass is the default review. --deep opts into the grounded one;
	// --fast is the explicit spelling of the default. Asking for both is a
	// contradiction, and guessing which one the caller meant is how a CI job
	// silently reviews at the wrong depth for a month.
	if reviewCommitFast && reviewCommitDeep {
		return fmt.Errorf("--fast and --deep are opposites; pass one or neither (the default is --fast)")
	}
	fast := !reviewCommitDeep
	// The quick pass is retired from CI: its comment was deleted as soon as
	// the grounded review posted, so it cost a model call and a minute of
	// every review for nothing a reader kept. The CI workflow still asks for
	// it by name (--fast) and tolerates a failure, so refusing here skips it
	// in a second. A local run without flags still gets the fast default.
	if reviewCommitFast && os.Getenv("KAI_REVIEW_QUICK_PASS") != "1" {
		return fmt.Errorf("the quick pass is retired; the grounded review (--deep) is the review (KAI_REVIEW_QUICK_PASS=1 runs it anyway)")
	}

	// The graph is REQUIRED for the grounded review and OPTIONAL for --fast.
	// That is the whole latency win: a fast pass that needed a captured graph
	// would still make its CI job pay for `kai capture` before the first
	// token, which is most of the two-minute budget it is trying to fit in.
	// A fast run in a captured repo still uses the project's kai dir (config,
	// credentials) and its root (identifier lookups); an uncaptured one falls
	// back to main.go's cwd resolve and the cwd.
	discoverFrom := cwd
	if !fast {
		discoverFrom = rcOnDiskPath(cwd)
	}
	set, outcome := projects.Discover(discoverFrom)
	// What the grounded review may read (review_commit_scope.go); nil, no
	// limit, on the fast pass, whose model opens no files.
	var readable *boundary.Boundary
	switch {
	case outcome == projects.OutcomeRootsFound:
		if !fast {
			reviewed, folders, err := rcReviewFolders(set, rcWorktreeRoot(cwd))
			if err != nil {
				return err
			}
			defer folders.Close()
			fmt.Fprint(os.Stderr, rcLeftOutNote(set, reviewed))
			set, readable = reviewed, folders
		}
		if err := set.Open(); err != nil {
			return fmt.Errorf("opening projects: %w", err)
		}
		defer set.Close()
		// Point config loads and the run log at the discovered project's kai
		// dir (main.go's default is a cwd resolve, which diverges in
		// sub-directories).
		kaiDir = set.Primary().KaiDir
	case fast:
		set = nil
	default:
		return fmt.Errorf("--deep needs a captured graph — run `kai capture` first, or drop --deep for the fast pass, which needs none")
	}
	// The root the fast pass greps for identifier lookups. A captured project
	// knows its own root; an uncaptured one must ask git, NOT assume the cwd.
	// The diff comes from git and its paths are worktree-relative, so a run
	// from a subdirectory would grep a subtree while reviewing the whole
	// change — the lookups would quietly cover less than the diff, which is
	// the one thing they exist to prevent.
	repoRoot := rcWorktreeRoot(cwd)
	if set != nil {
		repoRoot = set.Primary().Path
	}

	hash, subject, body, err := rcCommitMeta(ref)
	if err != nil {
		return err
	}
	// A merge commit says nothing about the work it brings in ("Merge
	// origin/main into X" is not a goal), so its stated intent, inbox title,
	// and author context come from the commits in the reviewed range instead.
	isMerge := rcIsMergeCommit(hash)
	rangeSubjects, rangeBodies := rcRangeCommits(reviewCommitBase, ref)
	stated := rcStatedIntent(subject, isMerge, rangeSubjects)
	title := rcTitle(subject, isMerge, rangeSubjects)
	authorContext := rcWithPRDescription(rcAuthorContext(subject, body, isMerge, rangeSubjects, rangeBodies))
	intentBody := body
	if isMerge && len(rangeSubjects) > 0 {
		intentBody = authorContext
		fmt.Fprintf(os.Stderr, "  merge commit: intent taken from %d commit(s) in %s..%s\n",
			len(rangeSubjects), reviewCommitBase, rcShort(hash))
	}
	diff, rawDiff, diffSize := rcCommitDiff(reviewCommitBase, ref, maxReviewCommitDiffBytes)
	if strings.TrimSpace(diff) == "" && reviewCommitLocal && len(args) == 0 {
		return fmt.Errorf("nothing to review: no unpushed or uncommitted changes against %s", reviewCommitBase)
	}
	if strings.TrimSpace(diff) == "" {
		return fmt.Errorf("commit %s has an empty diff (merge commit? try a child, or pass --base)", rcShort(hash))
	}

	// Diff stat up front: it is pure git, and --fast hands the changed paths to
	// the model so its ISSUES bullets name a file the pipeline can resolve. The
	// first live fast run wrote both of its real defects as bare line numbers
	// ("2152 — ..."), which rcGroundIssue holds — visible in the inbox, but not
	// counted, so two genuine bugs would have shipped under a green badge.
	added, removed, files := rcCommitDiffStat(reviewCommitBase, ref)
	if diffSize.FindersFiles != nil {
		finderFiles, identifyErr := rcFinderFilesOf(reviewCommitBase, ref, diffSize.FindersFiles, files)
		if identifyErr != nil {
			fmt.Fprintf(os.Stderr, "  part of the diff was left out, and of which files is unknown: %v\n", identifyErr)
		}
		diffSize.FindersFiles = finderFiles
	}
	changedPaths := make([]string, 0, len(files))
	for _, df := range files {
		changedPaths = append(changedPaths, df.Path)
	}

	// Blast radius: walk the captured graph outward from the changed files so the
	// finding shows what the change reaches (callers/importers), not just the diff.
	// headHex="" walks the freshly-captured (single-snapshot) graph unscoped.
	// Non-fatal — blast is a panel, not the review itself. Walked before the
	// review because the pre-review risk rating reads its direct dependents.
	//
	// A --fast run in an uncaptured repo has no graph to walk; the panel is
	// simply absent, which is honest for a pass that read no callers.
	//
	// The set can exist with no graph behind it: a clone of a repository that
	// is registered with Kai (a committed .kai.yaml) on a machine where
	// `kai init` was never run. That is the usual state of a teammate's
	// checkout, and walking a nil graph there crashed the review.
	var blast finding.Blast
	if set != nil && set.Primary() != nil && set.Primary().DB != nil {
		b, berr := reviewanalyze.BlastFor(ctx, set.Primary().DB, changedPaths, "")
		if berr != nil {
			fmt.Fprintf(os.Stderr, "  blast radius unavailable: %v\n", berr)
		}
		blast = b
	}

	// The run's review profile: the low-risk one for a change rated S before
	// the review when the job names one (review_commit_risk.go), else the
	// job's or the benchmark's (review_commit_profile.go). Loaded before any
	// model is resolved, so every stage below sees it.
	risk := rcPreReviewRisk(files, blast)
	if (os.Getenv("KAI_REVIEW_PROFILE_LOW_RISK") != "" || os.Getenv("KAI_REVIEW_PROFILE_SMALL") != "") && risk.Level != "" {
		profile := "standard profile"
		switch {
		case rcSmallRiskLevel(risk.Level):
			profile = "small profile"
		case os.Getenv("KAI_REVIEW_PROFILE_LOW_RISK") != "" && rcLowRiskLevel(risk.Level):
			profile = "low-risk profile"
		}
		fmt.Fprintf(os.Stderr, "  pre-review risk %s → %s\n", risk, profile)
	}
	if reviewCommitLocal {
		// A local review's models are its own (review_local.go): no job's or
		// benchmark's profile applies to a run on somebody's own key.
		rcActiveProfile = rcLocalProfile()
	} else if err := rcLoadProfileForRisk(reviewCommitBase, risk); err != nil {
		return err
	}
	// The repository's own review rules, from the same base branch
	// (review_commit_reporules.go). A broken file is reported, never fatal.
	if warn := rcLoadRulesFor(reviewCommitBase); warn != "" {
		fmt.Fprintf(os.Stderr, "  warning: %s\n", warn)
	}
	if line := rcDescribeRules(); line != "" {
		fmt.Fprintln(os.Stderr, line)
	}

	var prov provider.Provider
	var model string
	var provKind provider.Kind
	if reviewCommitLocal {
		// The fast pass calls one model. The deep review calls its own and,
		// to summarise a long conversation, the fast one.
		lb := rcLocalActive
		models := []string{lb.fast}
		if !fast {
			models = []string{lb.deep, lb.fast}
			if rcSummaryModel() == "" {
				os.Setenv("KAI_REVIEW_SUMMARY_MODEL", lb.fast)
			}
		}
		capUSD := rcLocalCap(!fast)
		est := rcLocalEstimate(!fast, len(diff), len(files))
		if reviewCommitEstimate {
			return rcLocalPrintEstimate(cmd.OutOrStdout(), !fast, est, capUSD, models, reviewCommitBase, len(files))
		}
		meter, err := rcLocalProvider(models, capUSD)
		if err != nil {
			return err
		}
		if err := rcLocalConfirm(!fast, est, capUSD, models); err != nil {
			return err
		}
		prov, model, provKind = meter, lb.deep, lb.kind
		rcLocalRun = &rcLocalState{backend: lb, meter: meter, models: models, base: reviewCommitBase, workingTree: localWorkingTree}
		defer rcLocalRun.printSpend()
	} else {
		var perr error
		prov, model, provKind, perr = rcReviewProvider()
		if perr != nil {
			return perr
		}
		if prov == nil {
			return fmt.Errorf("no LLM provider available (run `kai login`)")
		}
	}
	model = rcStageModel(rcStageMain, model)
	stageModels := map[string]string{
		rcStageQuickDraft:     rcFastModel(model, provKind),
		rcStageQuickFactcheck: rcFastChallengeModel(model),
		rcStageIntent:         rcStageModel(rcStageIntent, model),
		rcStageMain:           model,
		rcStageSweep:          rcSweepModel(model),
		rcStageFactcheck:      rcChallengeModel(model),
		rcStageConclusion:     rcStageModel(rcStageConclusion, model),
		rcStageFinder2:        rcEnsembleModel(rcStageFinder2),
		rcStageSweep2:         rcEnsembleModel(rcStageSweep2),
		rcStageRank:           rcEnsembleModel(rcStageRank),
		rcStageHumanize:       rcEnsembleModel(rcStageHumanize),
	}
	for _, stage := range rcSpecialistStages {
		stageModels[stage] = rcEnsembleModel(stage)
	}
	// The test-review lane (review_commit_testlane.go): on when the
	// repository's rules list the tests pack, on the grounded review only.
	// Its stages join the run's record only then, so a review without the
	// pack records exactly what it did before. The check has nothing to
	// check when the finder's stage names no model, and the finder is not
	// run when the check is off: nothing of its is published unchecked.
	testPackOn := !fast && !reviewCommitLocal && rcTestPackOn(rcActiveRules)
	if testPackOn {
		defaultFinderModel := rcEnsembleModel(rcStageSpecTests)
		jobFinderModel := os.Getenv(rcEnsembleDefaults[rcStageSpecTests].modelEnv)
		testFinderModel := rcTestFinderModel(rcActiveProfile, jobFinderModel, defaultFinderModel)
		testCheckModel := ""
		if testFinderModel != "" {
			testCheckModel = rcTestCheckModel(rcChallengeModel(model))
		}
		if testCheckModel == "" {
			testFinderModel = ""
		}
		stageModels[rcStageSpecTests] = testFinderModel
		stageModels[rcStageTestCheck] = testCheckModel
	}
	if err := rcCheckProfileEfforts(stageModels); err != nil {
		return err
	}
	if line := rcDescribeProfile(stageModels); line != "" {
		fmt.Fprintln(os.Stderr, line)
	}
	// From here every model call is recorded for the bundle's "run" object
	// (review_commit_run.go): what each stage was set to, what answered, and
	// every failover. The low-risk test is rcLoadProfileForRisk's own.
	small := rcSmallRiskLevel(risk.Level)
	lowRisk := !small && strings.TrimSpace(os.Getenv("KAI_REVIEW_PROFILE_LOW_RISK")) != "" && rcLowRiskLevel(risk.Level)
	runProfile := rcRunProfile(lowRisk)
	if small {
		runProfile = rcProfileSmall
	}
	rcRunStart(risk, runProfile, rcRunStageModels(stageModels, reviewCommitFormat == "json"))
	rcRun.reviewDiff(diffSize)

	// Every model call, for the benchmark (review_commit_calls.go): nil,
	// recording nothing, unless KAI_REVIEW_TRACE=1 on a grounded review.
	var callLog *rcCallLog
	if rcReviewTraceOn() && !fast {
		withText := rcReviewTraceCallsOn()
		callLog = newRcCallLog(withText, time.Now)
	}

	// The pull request description a person would write, asked for beside the
	// review (review_commit_description.go); only a bundle carries it, and
	// only when the repository or org turned it on (rcDescriptionEnabled).
	// Off, the call is never made: no cost, no time, and no
	// description_failed note for a description nobody asked for.
	var collectDescription func(time.Duration) string
	// Not on a local review: it is a call the person paying did not ask for,
	// and there is no pull request yet to describe.
	if reviewCommitFormat == "json" && !reviewCommitLocal && rcDescriptionEnabled(rcActiveDescriptionSetting(), os.Getenv("KAI_REVIEW_DESCRIPTION")) {
		collectDescription = rcStartDescription(ctx, prov, rcStageModel(rcStageIntent, model), authorContext, diff, callLog)
	} else if reviewCommitFormat == "json" && !reviewCommitLocal {
		fmt.Fprintf(os.Stderr, "  description: off (turn on with description: on in %s, or the repository's setting)\n", rcRulesPath)
	}

	// The issues the pull request is linked to, judged beside the review
	// (review_commit_issues.go). Nil without KAI_LINKED_ISSUES, and then
	// nothing below is called.
	var collectIssueCriteria func(time.Duration) *rcIssueCriteriaReport
	if linkedIssues := rcLinkedIssuesFromEnv(); linkedIssues != nil && !fast && !reviewCommitLocal {
		issueJudgeModel := rcStageModel(rcStageIntent, model)
		fmt.Fprintf(os.Stderr, "  issue criteria: %d linked issue(s), %d review criterion(s) to judge (model %s)\n",
			len(linkedIssues.Issues), rcReviewCriteriaCount(linkedIssues), issueJudgeModel)
		issueJudgeAsk := rcIssueJudgeAsk(prov, issueJudgeModel, rcStageEffort(rcStageIntent), callLog)
		collectIssueCriteria = rcStartIssueCriteria(ctx, linkedIssues, diff, issueJudgeAsk, os.Stderr)
	}

	mode := "review-commit --deep"
	if fast {
		mode = "review-commit (fast)"
	}
	fmt.Fprintf(os.Stderr, "kai %s %s · %s\n", mode, rcShort(hash), subject)

	var raw string
	// Non-nil only on the grounded path, and only describes HOW the run ended
	// — see rcIncomplete. Used solely when the review produced nothing to parse.
	var inc *rcIncomplete
	// challenge is the publication gate's structured record from whichever path
	// ran: each allegation's and decision's final status.
	var challenge *rcChallengeResult
	// What each stage decides about each finding, for the benchmark
	// (review_commit_trace.go): nil, recording nothing, unless
	// KAI_REVIEW_TRACE=1 on a grounded review.
	var trace *rcTrace
	if fast {
		// The fast pass may substitute a non-reasoning model for the DRAFT. The
		// CHALLENGE — the publication gate — uses the configured challenge
		// model (KAI_CHALLENGE_MODEL, else the review model); the draft's
		// substitution must never silently reach it.
		fastModel := rcFastModel(model, provKind)
		fmt.Fprintf(os.Stderr, "  fast pass: one call over the diff, no graph (draft model %s, challenge model %s, budget %s)…\n",
			fastModel, rcFastChallengeModel(model), rcFastHardDeadline)
		phase := time.Now()
		raw, challenge, err = rcRunFastReview(ctx, prov, fastModel, rcFastChallengeModel(model), repoRoot, authorContext, stated, intentBody, diff, changedPaths)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "  timing: fast-review=%s\n", time.Since(phase).Round(time.Second))
	} else {
		intentModel := rcStageModel(rcStageIntent, model)
		fmt.Fprintf(os.Stderr, "  reconstructing intent (model %s)…\n", intentModel)
		phase := time.Now()
		intent, ierr := rcInferIntent(ctx, prov, intentModel, stated, intentBody, diff, callLog)
		if ierr != nil {
			return fmt.Errorf("infer intent: %w", ierr)
		}
		if strings.TrimSpace(intent) == "" {
			rcNotePartial(rcPartialIntentEmpty)
		}
		fmt.Fprintf(os.Stderr, "  timing: intent=%s\n", time.Since(phase).Round(time.Second))

		fmt.Fprintf(os.Stderr, "  reviewing against the graph…\n\n")
		phase = time.Now()
		hosts := rcNewHostsBlock(rcNewHosts(hash, rawDiff, rcPathsOf(files), rcFilesMentioningHost))
		// A re-review is sized to what changed since the previous review
		// (review_commit_rescope.go); nil covers the whole change.
		focus := rcReReviewFocus(rcPriorFromEnv(), rcPathsOf(files), rcChangedSince)
		var chain []rcChained
		if focus != nil {
			fmt.Fprintf(os.Stderr, "  re-review: %d of %d changed file(s) to read again; budgets sized to those\n", len(focus), len(files))
			// And the files the change since then can break
			// (review_commit_rescope_chain.go).
			// When the code has not changed, only what the base changed
			// under it that it calls.
			if !rcReReviewUnchanged(rcPriorFromEnv(), rcPathsOf(files), rcChangedSince) {
				chain = rcReReviewRelated(rcPriorFromEnv(), focus, asGraphDB(set.Primary().DB), set.Primary().Path, readable)
			} else {
				chain = rcReCheckBaseChain(rcPriorFromEnv(), rcPathsOf(files), asGraphDB(set.Primary().DB), set.Primary().Path, readable)
			}
		}
		sweep := rcStartSweep(ctx, prov, model, intent, reviewCommitBase, ref, rcSweepFocus(focus, chain), callLog)
		// The publication gate reads the reviewed commit to settle what the
		// reviewer's own tool results do not show (review_commit_repo.go).
		gateRepo := rcNewRepo(reviewCommitBase, ref, hash)
		gateCtx := rcWithRepo(ctx, gateRepo)
		if rcReviewTraceOn() {
			trace = newRcTrace(rcTraceFileReader(hash, gateRepo))
			reviewDiffCut := rcReviewDiffCut(rawDiff, diff)
			trace.inputs(intent, reviewDiffCut)
		}
		// What the author wrote, without the headers the author context
		// adds: the test lane checks tests against stated behaviour only
		// when there is some.
		commitMessages := strings.Join(append(append([]string{subject, body}, rangeSubjects...), rangeBodies...), " ")
		instructions := ""
		if rcActiveRules != nil {
			instructions = rcActiveRules.Instructions
		}
		// The graph is asked only when the lane is on.
		var coveringTests func(sourcePath string) []string
		if testPackOn {
			coveringTests = rcGraphCoveringTests(asGraphDB(set.Primary().DB), set.Primary().Path, readable)
		}
		testLane := newRcTestLane(testPackOn, rcTestLaneConfig{
			FinderModel:     stageModels[rcStageSpecTests],
			FinderEffort:    rcStageEffort(rcStageSpecTests),
			CheckModel:      stageModels[rcStageTestCheck],
			CheckEffort:     rcStageEffort(rcStageTestCheck),
			ClaimsAvailable: rcTestClaimsAvailable(os.Getenv("KAI_PR_TITLE"), os.Getenv("KAI_PR_BODY"), commitMessages, instructions),
			HasInstructions: instructions != "",
			ChangedPaths:    rcPathsOf(files),
			CoveringTests:   coveringTests,
			RawDiff:         rawDiff,
			RunAgent: func(ctx context.Context, stage string, opts agent.Options) (*agent.Result, error) {
				return rcRunAgent(ctx, stage, opts, callLog)
			},
			CallLog: callLog,
		})
		raw, inc, err = rcRunReviewAgent(gateCtx, set, readable, prov, model, hash, authorContext, intent, hosts, diff, rcPathsOf(files), focus, chain, sweep, testLane, trace, callLog)
		if err != nil {
			return err
		}
		if inc != nil {
			challenge = inc.Challenge
		}
		fmt.Fprintf(os.Stderr, "  timing: review=%s\n", time.Since(phase).Round(time.Second))
	}

	prose, risks, decisions, match, readiness, note := rcParseReviewOutput(raw)
	decisions = rcStakeDecisions(decisions)
	if fast {
		readiness = rcCapFastReadiness(readiness)
		risks = rcFilterFastIssues(risks)
	} else if strings.TrimSpace(prose) != "" {
		prose = rcDefectsOnlyProse(prose)
	}

	// An empty review is a FAILURE, not a finding. Shipping a bundle with no
	// prose, no risks, and an unknown intent verdict green-checks a shell —
	// the CI job succeeds, the inbox shows nothing, and nobody learns the
	// review never happened (PRs #89/#90, 2026-08-26). That invariant holds:
	// this run still exits non-zero.
	//
	// What changed is that failing no longer means vanishing. Returning here
	// emitted NOTHING, and the review step runs this CLI unguarded under
	// set -eu, so the job died before the ingest and the PR was told the
	// review could not be finished — with no hint that twelve minutes of
	// reviewing had happened (kai-server#184, 2026-09-08). When the run left
	// us facts about its own ending, write those down as the review, keep
	// match/readiness Unknown (the value that means "no opinion", never a
	// point on the merge scale), emit the bundle so it can be delivered, and
	// THEN fail. A reader gets "did not finish, here is how far it got"
	// instead of silence.
	incomplete := false
	if inc != nil && inc.SweepOnly {
		// No finder wrote a review, but the sweep's proposals were checked and
		// some held up. They are published under the account of what did not
		// happen, with no verdict: nothing assessed the change as a whole.
		prose = rcIncompleteProse(inc) + "\n\n" + strings.TrimSpace(prose)
		match, readiness, note = finding.MatchUnknown, finding.ReadinessUnknown, ""
		incomplete = true
		fmt.Fprintf(os.Stderr, "  no finder wrote a review — emitting %d checked sweep finding(s) as an incomplete review, then failing\n", len(risks))
	} else if strings.TrimSpace(prose) == "" && len(risks) == 0 && len(decisions) == 0 && match == finding.MatchUnknown {
		salvaged := rcIncompleteProse(inc)
		if salvaged == "" {
			return fmt.Errorf("review produced no content (no prose, no risks, intent unknown) — failing instead of posting an empty finding")
		}
		prose = salvaged
		incomplete = true
		fmt.Fprintf(os.Stderr, "  review produced no conclusion — emitting an incomplete-review finding, then failing\n")
	}
	// Items the challenge could not settle are withheld and listed under
	// "Could not verify" in the review; they no longer make it incomplete
	// (rcValidateChallenge).
	if open := challenge.unresolved(); len(open) > 0 {
		fmt.Fprintf(os.Stderr, "  review published with %d item(s) it could not verify: %s\n", len(open), strings.Join(open, "; "))
	}
	// An empty record (the draft had nothing to challenge) is omitted from the
	// bundle rather than published as a hollow block.
	if challenge.rcEmpty() {
		challenge = nil
	}

	// What the review found for the linked issues' criteria, and the evidence
	// for it sent to the control plane. An unfinished review settles nothing,
	// so it reports and sends none; a failed post is logged and the review
	// carries on.
	var issueCriteria *rcIssueCriteriaReport
	switch {
	case collectIssueCriteria == nil:
	case incomplete:
		fmt.Fprintf(os.Stderr, "  issue criteria: left out, the review did not finish\n")
	default:
		issueCriteria = collectIssueCriteria(90 * time.Second)
	}
	if issueCriteria != nil {
		rcSendIssueEvidenceFromJob(ctx, issueCriteria, hash, reviewCommitBase, os.Stderr)
	}

	from := rcShort(rcParentHash(hash))
	if reviewCommitBase != "" {
		if b, e := exec.Command("git", "rev-parse", reviewCommitBase).Output(); e == nil {
			from = rcShort(strings.TrimSpace(string(b)))
		}
	}

	// DECISIONS (a correct change that still needs a human's yes) are not
	// published: they stay in the challenge record, where the check assessed
	// them. On the pull request each read as one more point to act on, and
	// none of the 18 posted on the Martian benchmark matched a real defect.
	// The cost: a decision no longer turns the badge to "Review before
	// merging" (kaicontext/kai-server#126 is the case that rule was for).

	// Each ISSUE becomes a Claim grounded against the reviewed tree: its
	// path:line resolves to the source line itself as the lookup, or the
	// claim is held when that location does not exist at this revision (the
	// one thing the reviewer was asked to pin down could not be found where
	// it said). (URL hosts the change
	// introduces are no longer added here: they reach the reviewer as context
	// — rcNewHostsBlock — and become findings only through its ISSUES.) The
	// inbox denormalizes RiskCount from
	// grounded risk-tagged claims, so held claims are visible but do not
	// count.
	claims := make([]finding.Claim, 0, len(risks))
	tree := rcTreeFiles(hash)
	for _, r := range risks {
		located := rcLocateNamedIssue(hash, r, tree, rcFileLines)
		claim := rcGroundIssue(hash, located, tree, rcFileLines)
		trace.published(r, located, claim)
		claims = append(claims, claim)
	}
	trace.finish(challenge)
	trace.nameCalls(callLog, challenge)

	f := finding.Finding{
		ID:      rcFindingID(hash),
		Title:   title,
		Branch:  rcBranchName(reviewCommitBranch),
		Author:  rcCommitAuthor(hash),
		From:    from,
		To:      rcShort(hash),
		Added:   added,
		Removed: removed,
		Files:   len(files),
		Verdict: finding.VerdictAwaiting,
		// What should happen to this branch next, 1-5. Unknown when the
		// reviewer gave no score, which renders as nothing rather than
		// as the harsh end of the scale.
		Readiness: readiness,
		Intent: finding.Intent{
			Stated: stated,
			Match:  match,
			Note:   note,
			Risks:  risks,
		},
		Claims: claims,
		Diff:   finding.Diff{Files: files},
		Blast:  blast,
	}

	if reviewCommitFormat == "json" {
		// stdout stays pure JSON for ingestion; the human review still goes
		// to stderr so a CI log shows the actual review, not just a blob.
		if prose != "" {
			fmt.Fprintf(os.Stderr, "\n%s\n\n", prose)
		}
		if testSection := rcTestSectionOf(inc); testSection != "" {
			fmt.Fprintf(os.Stderr, "%s\n", testSection)
		}
		if issueCriteria != nil {
			fmt.Fprintf(os.Stderr, "%s\n", issueCriteria.Section)
		}
		// Carry the prose review inside the bundle as a "review" field. The
		// server stores the bundle verbatim (json.RawMessage), so the field
		// round-trips to `kai findings get` and the inbox without any server
		// or finding-package change; finding.Finding can adopt it later.
		// Depth rides alongside Review, for the same reason and by the same
		// mechanism: the server stores the bundle verbatim, so a new field
		// round-trips to `kai findings get` and the inbox with no server or
		// finding-package change. It is what lets the two-pass flow tell a
		// shallow finding from the grounded one that supersedes it — without
		// it, a 60-second skim renders in the inbox identically to a
		// nine-minute callers-checked review, which is worse than being slow.
		var reason *rcIncompleteReason
		if incomplete {
			reason = rcIncompleteReasonOf(inc)
		}
		depth := "grounded"
		if fast {
			depth = "fast"
		}
		// The fast pass waits briefly: it is the early answer, and a late
		// description is written by the grounded pass instead.
		description := ""
		if collectDescription != nil && !incomplete {
			wait := 90 * time.Second
			if fast {
				wait = 20 * time.Second
			}
			description = collectDescription(wait)
		}
		if rcDescriptionFailed(collectDescription != nil, incomplete, fast, description) {
			rcNotePartial(rcPartialDescriptionFailed)
		}
		run := rcRunSnapshot()
		run.IncompleteStage = rcRunIncompleteStage(reason, fast)
		if run.Diff != nil && len(run.Diff.FindersFiles) > 0 && inc != nil {
			size := *run.Diff // the recorder's own copy stays as it is
			size.FindersFiles = rcMarkOpened(size.FindersFiles, inc.Views, repoRoot, rcWorktreeRoot(cwd),
				func(path string) ([]string, bool) { return rcFileLines(hash, path) })
			run.Diff = &size
		}
		partial, partialReasons := rcPartialFields(run)
		// incomplete rides along because the counts cannot carry it: a run
		// that stopped before its conclusion emits no risks, no decisions and
		// an unknown intent, which is arithmetically identical to a review
		// that read everything and liked it. Without this flag the renderer
		// has only the prose to go on, and it opened two timed-out reviews
		// with "Nothing jumped out" directly above their own "This review did
		// not finish" (kai-desktop#304, kai-server#186, 2026-09-08).
		out, err := json.MarshalIndent(struct {
			finding.Finding
			Review     string      `json:"review,omitempty"`
			Depth      string      `json:"depth,omitempty"`
			Incomplete bool        `json:"incomplete,omitempty"`
			Coverage   *rcCoverage `json:"coverage,omitempty"`
			// Challenge is the publication gate's structured record: each
			// allegation's and decision's final status, reason and citations.
			// Additive and optional; readers that do not know it ignore it.
			Challenge *rcChallengeResult `json:"challenge,omitempty"`
			// IncompleteReason says, in fixed labels, why an incomplete
			// review stopped, so the server need not infer it from Review.
			IncompleteReason *rcIncompleteReason `json:"incompleteReason,omitempty"`
			// Earlier is one status per point of the previous review —
			// open, fixed, withdrawn or unknown — for kai-server to close
			// the threads of fixed and withdrawn points. Only on a review
			// that published: an unfinished run settles nothing.
			Earlier []rcEarlierStatus `json:"earlier,omitempty"`
			// Description is the pull request description a person would
			// write: what the change does, not what the review thinks of it.
			// kai-server puts it in the PR's "Kai context" section. Present
			// only when the description is turned on and was written.
			Description string `json:"description,omitempty"`
			// Detail is the repository's chosen review detail level from
			// .kai-review.yaml (score, short or full); kai-server prefers it
			// to the Atlas setting. Omitted when the file sets none.
			Detail string `json:"detail,omitempty"`
			// DescriptionSetting is .kai-review.yaml's description setting,
			// "on" or "off"; kai-server prefers it to the Atlas setting, as
			// with Detail. Omitted when the file sets none.
			DescriptionSetting string `json:"description_setting,omitempty"`
			// Run is what the review really ran on: the kai version and
			// run source, the depth and model set the server chose, the risk
			// level and its reasons, the profile's hash, each stage's
			// configured and answering model, effort, time, retries and
			// truncations, every failover, the summarising model, the
			// stage an unfinished review stopped in, and the diff's size at
			// each stage that reads it (review_commit_run.go).
			// Taken after the description, the last model call.
			Run *rcRunReport `json:"run,omitempty"`
			// Partial says part of the review failed (review_commit_partial.go),
			// and PartialReasons says which parts, in fixed labels. Both are
			// present only when KAI_REVIEW_PARTIAL is record or show; the
			// server decides what readers see. Distinct from Incomplete,
			// which means there is no review at all.
			Partial        *bool     `json:"partial,omitempty"`
			PartialReasons *[]string `json:"partialReasons,omitempty"`
			// Local is present only on a review run with --local: the models
			// it was allowed, what it spent and what it compared against
			// (review_local.go).
			Local *rcLocalReport `json:"local,omitempty"`
			// Tests is the test-review lane's record
			// (review_commit_testlane.go): the author's stated behaviours and
			// the test that verifies each, every test finding with its status
			// and rank, the lane's counts, and the "Tests" section as
			// markdown. Present only when the repository's rules turn the
			// lane on. Its findings are not in Claims, Intent.Risks or
			// Challenge, and do not count toward Readiness.
			Tests *rcTestLaneReview `json:"tests,omitempty"`
			// IssueCriteria is what the review found for the criteria of the
			// issues the pull request is linked to, with its "Issue criteria"
			// section and what became of the evidence post
			// (review_commit_issues.go). Present only when the job sent
			// KAI_LINKED_ISSUES and the review finished.
			IssueCriteria *rcIssueCriteriaReport `json:"issueCriteria,omitempty"`
			// Calls is every model call the review made, only with
			// KAI_REVIEW_TRACE=1 (review_commit_calls.go). Taken after the
			// description, the last call.
			Calls []rcModelCall `json:"calls,omitempty"`
		}{f, prose, depth, incomplete, rcCoverageOf(inc), challenge, reason, rcEarlierOf(inc, incomplete), description, rcActiveDetail(), rcActiveDescriptionSetting(), run, partial, partialReasons, rcLocalRun.report(), rcTestsOf(inc), issueCriteria, callLog.calls()}, "", "  ")
		if err != nil {
			return fmt.Errorf("marshaling finding: %w", err)
		}
		fmt.Fprintln(cmd.OutOrStdout(), string(out))
		// Emitted first, failed second, and the order is the entire point: the
		// bundle is on stdout (so the workflow's `> finding.json` has content to
		// ingest) before the non-zero exit tells CI the review did not finish.
		if incomplete {
			return rcErrIncompleteReview
		}
		return nil
	}

	// Text mode: the review itself is the output.
	issueSection := ""
	if issueCriteria != nil {
		issueSection = issueCriteria.Section
	}
	rcWriteTextReview(os.Stdout, rcTextReview{
		Prose:        prose,
		Note:         note,
		Risks:        risks,
		IntentMatch:  string(f.Intent.Match),
		TestSection:  rcTestSectionOf(inc),
		IssueSection: issueSection,
	})
	if incomplete {
		return rcErrIncompleteReview
	}
	return nil
}

// rcWorktreeRoot resolves the git worktree root for dir, falling back to dir
// itself when git cannot answer (not a repo, or git missing). Only the
// uncaptured fast path needs this — a captured project already carries its
// root — and it is what keeps the identifier lookups covering the same tree
// the diff was taken from.
func rcWorktreeRoot(dir string) string {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return dir
	}
	if root := strings.TrimSpace(string(out)); root != "" {
		return root
	}
	return dir
}

// rcReviewProvider builds the LLM provider (kailab creds → OpenRouter, or an
// ANTHROPIC_API_KEY fallback), reusing the gate/planner plumbing. No
// provider is a nil one, which callers report themselves; the error is
// only the Free plan's stop, which they show as it is.
func rcReviewProvider() (provider.Provider, string, provider.Kind, error) {
	cfg, err := config.Load(kaiDir)
	if err != nil {
		return nil, "", "", nil
	}
	prov, reviewModel, _, err := buildGateProvider(cfg)
	if err != nil {
		var stop freeStopError
		if errors.As(err, &stop) {
			return nil, "", "", err
		}
		return nil, "", "", nil
	}
	// The kind, not just the model: it decides whether the fast pass may
	// substitute a model at all. An OpenAI-compatible endpoint (Together,
	// Groq, Ollama, vLLM, LM Studio all normalize to KindOpenAI) serves its
	// own namespace, and handing it an OpenRouter-style id would fail the
	// DEFAULT review outright. See rcFastModel.
	base, token := kailabCreds()
	return prov, reviewModel, provider.FromEnv(base, token, cfg.Planner.Model).Kind, nil
}

func rcInferIntent(ctx context.Context, prov provider.Provider, model, subject, body, diff string, callLog *rcCallLog) (string, error) {
	var in strings.Builder
	in.WriteString("COMMIT MESSAGE:\n")
	in.WriteString(strings.TrimSpace(subject))
	if strings.TrimSpace(body) != "" {
		in.WriteString("\n\n")
		in.WriteString(strings.TrimSpace(body))
	}
	in.WriteString("\n\nDIFF:\n")
	in.WriteString(diff)

	resp, err := rcSend(rcCostStage(ctx, rcStageIntent), prov, provider.Request{
		Model:           model,
		System:          rcInferIntentSystem,
		MaxTokens:       rcTokensFor(600, rcStageEffort(rcStageIntent)),
		ReasoningEffort: rcStageEffort(rcStageIntent),
		Messages:        []message.Message{{Role: message.RoleUser, Parts: []message.ContentPart{message.TextContent{Text: in.String()}}}},
		NoCache:         rcOneShotNoCache,
	}, callLog)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, p := range resp.Parts {
		if t, ok := p.(message.TextContent); ok {
			out.WriteString(t.Text)
		}
	}
	return out.String(), nil
}

// rcRepoIdentity resolves the repository the review is about, as an
// "owner/name" GitHub slug.
//
// The reviewer used to have no way to know this, and it showed: reviews on
// kai-desktop#288 and kai-desktop#300 (2026-09-08) stated they were reading
// "the kai-engine repo" and "the kai-server working tree". Neither was true,
// and nothing in the run could have told them otherwise — the CI job clones
// into `mktemp -d`, so the workspace is a random path like /tmp/tmp.aBc123,
// and the prompt named the repository nowhere. Meanwhile rcReviewSystem
// REQUIRES a repository in the output ("name the boundary you actually
// searched … 'within this repo, the only caller is X' is honest"). The
// instructions demanded an answer the input withheld, so the model supplied a
// plausible sibling from the same ecosystem.
//
// The resolution order mirrors resolveGitHubClient (autofix_cmd.go), so this
// repo has one answer to "which GitHub repo am I in" rather than two:
// GITHUB_REPOSITORY_FULLNAME first — the CI workflow prefers it for exactly
// the case where the kai org name and the GitHub org name differ — then
// GITHUB_REPOSITORY, then the checkout's own origin remote, which is what
// makes this work for a human running review-commit locally.
//
// Returns "" when nothing resolves. The caller then says nothing rather than
// guessing, which is the whole point.
func rcRepoIdentity(dir string) string {
	for _, env := range []string{"GITHUB_REPOSITORY_FULLNAME", "GITHUB_REPOSITORY"} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
	}
	if url, err := gitio.RemoteURL(dir, "origin"); err == nil {
		return autofix.RepoSlugFromRemote(url)
	}
	return ""
}

// rcRepoHeader is the prompt's opening line: which repository this is.
//
// Empty in, empty out. An unnamed boundary is recoverable — the reviewer says
// "this repo" and a reader knows which PR they are looking at — while a
// confidently wrong one is not, and inventing a name here would rebuild the
// exact defect this exists to close.
func rcRepoHeader(repo string) string {
	if repo == "" {
		return ""
	}
	return fmt.Sprintf("REPOSITORY: %s\n(The repository under review. Every path below is relative to its root. "+
		"This is the boundary to name when you write one — \"within %s, the only caller is X\". "+
		"Do not name a different repository as the one you are reading; sibling repos you cannot see "+
		"here are exactly the limit worth stating.)\n\n", repo, repo)
}

// rcRunReviewAgent runs the review through the shared harness runner, set up
// the way the orchestrator sets up its executors: agent.ModeReview supplies
// the harness's review personality + read-only tool whitelist, the graph
// injection seeds turn 0 with real context, the session store and run log make
// the run inspectable (`kai run summary`), and ApplyEffort honors KAI_SPEED.
// rcReviewSystem rides in Options.System underneath the mode prompt.
//
// focus, when not nil, is a re-review's files to read again
// (review_commit_rescope.go): the turn budget and the coverage gate are sized
// to it rather than to every changed file.
//
// readable limits every file the review opens (review_commit_scope.go).
// trace records what each stage decides about each finding, for the
// benchmark (review_commit_trace.go); nil records nothing.
func rcRunReviewAgent(ctx context.Context, set *projects.Set, readable *boundary.Boundary, prov provider.Provider, model, hash, sourceContext, intent, hosts, diff string, changed, focus []string, chain []rcChained, sweep <-chan rcSweepResult, testLane *rcTestLane, trace *rcTrace, callLog *rcCallLog) (string, *rcIncomplete, error) {
	scope := rcReviewablePaths(rcReviewScope(changed, focus), changed)
	publicationCtx := ctx
	primary := set.Primary()
	gdb := asGraphDB(primary.DB)

	var user strings.Builder
	// First line of the prompt, because everything after it is relative to
	// this. rcReviewSystem asks the reviewer to name the boundary it searched;
	// this is the name. Omitted entirely when it cannot be resolved — an
	// unnamed boundary is recoverable, a confidently wrong one is not.
	user.WriteString(rcRepoHeader(rcRepoIdentity(primary.Path)))
	if sc := strings.TrimSpace(sourceContext); sc != "" {
		if len(sc) > rcMaxAuthorContextBytes {
			sc = sc[:rcMaxAuthorContextBytes] + "\n... (context truncated)"
		}
		user.WriteString("AUTHOR CONTEXT (the change author's own description):\n")
		user.WriteString(sc)
		user.WriteString("\n\n")
	}
	// Hand the reviewer the diff's own added/changed symbols up front. The
	// PR#89 dogfood run burned its entire time budget grepping for
	// SendUsageWarning — a name sitting in the diff it had been given —
	// because brand-new symbols resolve poorly through graph search. The
	// reviewer must never spend turns discovering what its input states. Only
	// finding them is ruled out: "do not search for these names" also stopped
	// the reviewer asking who calls or implements a method whose signature it
	// changed, which is how a broken caller or implementer is found.
	declared := map[string]bool{}
	if symbols := rcChangedSymbols(diff); symbols != "" {
		user.WriteString("CHANGED SYMBOLS (extracted from this diff — these are new or modified IN THIS CHANGE. ")
		user.WriteString("They are already located: do not search to find them, open the listed files directly. ")
		user.WriteString("Do look up the callers and implementations of any whose signature or contract changed):\n")
		user.WriteString(symbols)
		user.WriteString("\n\n")
		for _, ln := range strings.Split(symbols, "\n") {
			if i := strings.LastIndex(ln, ": "); i >= 0 {
				declared[strings.TrimSpace(ln[i+2:])] = true
			}
		}
	}
	// The lookups the reviewer would otherwise spend a turn each on. Only the
	// identifiers this change reads or assigns, only where they live, and only
	// when the answer is short enough to be a shortcut. See
	// review_commit_lookups.go for why the graph cannot cover these.
	if lookups := rcIdentifierLookups(diff, primary.Path, declared); lookups != "" {
		user.WriteString("WHERE THESE LIVE (resolved from the repository before this review started — ")
		user.WriteString("treat as already-run searches; do not re-run them):\n")
		user.WriteString(lookups)
		user.WriteString("\n")
	}
	// The contracts this diff rests on that live in OTHER modules. Fetched at
	// the pinned commit where that is possible, named as a limitation where it
	// is not — both rendered from one result, so a block saying "you cannot
	// read these" can never sit beside one containing the source.
	if deps := rcChangedDeps(diff); len(deps) > 0 {
		phase := time.Now()
		src, unresolved := rcFetchDepSources(ctx, deps)
		user.WriteString(rcDepSourceBlock(src))
		user.WriteString(rcDepLimitsBlock(unresolved))
		fmt.Fprintf(os.Stderr, "  dependencies: %d file(s) fetched, %d module(s) unread (%s)\n",
			len(src), len(unresolved), time.Since(phase).Round(time.Millisecond))
	}
	// What Kai said last time about this pull request (review_commit_prior.go).
	prior := rcPriorFromEnv()
	var priorChanged []string
	var priorKnown bool
	// A re-review of code that has not changed only re-checks the earlier
	// points, on a small budget (review_commit_rescope.go). Otherwise a scoped
	// re-review also reads the files around its focus (chain, from
	// review_commit_rescope_chain.go), at one turn per two.
	maxTurns := rcReviewMaxTurns(len(scope))
	recheck := focus != nil && rcReReviewUnchanged(prior, changed, rcChangedSince)
	if recheck {
		maxTurns = rcReCheckChainTurns(len(focus), len(chain))
	} else if focus != nil {
		maxTurns = rcReReviewTurns(len(scope), len(chain), rcPRFileCount(prior, changed))
	}
	if prior != nil {
		priorChanged, priorKnown = rcChangedSince(prior.Head)
		user.WriteString(rcPriorBlock(prior, priorChanged, priorKnown))
		if recheck {
			user.WriteString(rcReCheckBlock(prior, focus, maxTurns, len(chain) > 0))
			user.WriteString(rcReReviewChainBlock(chain))
			fmt.Fprintf(os.Stderr, "  re-review: nothing the pull request changes differs since %s; re-checking earlier points only (%d turns)\n", rcShort(prior.Head), maxTurns)
		} else {
			user.WriteString(rcReReviewFocusBlock(prior, focus, rcPRFileCount(prior, changed), maxTurns))
			user.WriteString(rcReReviewChainBlock(chain))
			if len(chain) > 0 {
				fmt.Fprintf(os.Stderr, "  re-review: %d related file(s) chained from the focus (+%d turn(s))\n", len(chain), maxTurns-rcReviewMaxTurns(len(scope)))
			}
		}
		user.WriteString(rcBaseMovedBlock(prior, focus))
		fmt.Fprintf(os.Stderr, "  previous review: %s, %d point(s), %d file(s) changed since\n", rcShort(prior.Head), len(prior.Points), len(priorChanged))
	}
	// The same for JavaScript and TypeScript: the type declarations of the
	// packages the change newly imports (review_commit_npmdeps.go). They go to
	// the challenge too, which is where "the wrapper drops X" is settled.
	var npmSrc []rcNpmSource
	if deps := rcChangedNpmDeps(diff); len(deps) > 0 {
		phase := time.Now()
		npmSrc = rcFetchNpmSources(ctx, primary.Path, deps, readable)
		user.WriteString(rcNpmSourceBlock(npmSrc))
		fmt.Fprintf(os.Stderr, "  npm packages: %d of %d read (%s)\n", len(npmSrc), len(deps), time.Since(phase).Round(time.Millisecond))
	}
	user.WriteString(hosts)
	user.WriteString(rcReviewHints(diff))
	user.WriteString(rcRulesBlock(changed))
	user.WriteString("INTENT:\n")
	user.WriteString(strings.TrimSpace(intent))
	user.WriteString("\n\nDIFF:\n")
	if strings.TrimSpace(diff) == "" {
		user.WriteString("(no changes)\n")
	} else {
		user.WriteString(diff)
		user.WriteString("\n")
	}

	// Graph-powered turn-0 injection, same as the orchestrator's executors:
	// resolve the diff's entry points against the call graph + command index
	// so the reviewer starts oriented instead of spending turns rediscovering
	// structure. Best-effort — an empty body just skips injection.
	var injected string
	if gdb != nil {
		injected = planner.BuildInjectedContext(user.String(), gdb, planner.LoadCommandIndexIn(readable, primary.Path))
	}

	// Session + run-log plumbing so the review shows up in `kai run summary`
	// like every other harness run. Non-fatal: we review without it.
	if err := session.EnsureSchema(gdb); err != nil {
		fmt.Fprintf(os.Stderr, "warning: agent session schema: %v\n", err)
	}

	kaiBin := "kai"
	if exe, err := os.Executable(); err == nil {
		kaiBin = exe
	}

	ctx, cancel := context.WithTimeout(ctx, rcReviewHardDeadline)
	defer cancel()

	opts := agent.Options{
		Projects:  set,
		Workspace: primary.Path,
		// Every finder, the coverage gate and the test lane copy these options,
		// so all of them read within it.
		Boundary: readable,
		Provider: prov,
		Model:    model,
		Graph:    gdb,
		// The harness's review lane: prepends the review-mode system prompt,
		// scopes graph context to changed functions, and whitelists the
		// read-only tool set (+ kai_impact / kai_diff). ReadOnly is belt and
		// braces on top of the mode's whitelist.
		Mode:       agent.ModeReview,
		System:     rcReviewSystem,
		ReadOnly:   true,
		EnableBash: false,
		MaxTurns:   maxTurns,
		Prompt:     user.String(),
		CacheKey:   rcNewCacheKey(rcStageMain),

		InjectedContext: injected,
		SessionStore:    gdb,
		TaskName:        "review-commit",
		RunLogDir:       kaiDir,
		KaiBinary:       kaiBin,
		// Keep tool results verbatim so prompt caching works across turns —
		// the same lesson every other harness path already carries.
		KeepToolResults: true,

		// The review's time contract: without this a ReadOnly run has no
		// wall-clock bound at all (the runner's coding-run guards are skipped
		// for ReadOnly) and slow harness turns stack up to the CI step timeout.
		SoftTimeBudget:          rcReviewSoftBudget,
		SoftTimeBudgetExtension: rcReviewSoftExtension,
		// Thinking, when the job asks for it (KAI_REVIEW_REASONING_EFFORT, or
		// the review profile's main stage). Unset, the provider keeps GLM's
		// reasoning off, as before.
		ReasoningEffort: rcStageEffort(rcStageMain),
		Hooks: agent.Hooks{
			OnToolCall: func(name, inputJSON string) {
				fmt.Fprintf(os.Stderr, "  → %s %s\n", name, rcOneLine(inputJSON, 90))
			},
			OnRetryWait: func(attempt int, delay time.Duration, err error) {
				fmt.Fprintf(os.Stderr, "  model call %d: %v (waiting %s)\n", attempt, err, delay.Round(time.Millisecond))
			},
		},
	}
	// The set's backups and summarising model, when the server sends them
	// (review_commit_backups.go): the engine then fails over only inside the
	// set. Every copy of these options — the coverage gate's, the second
	// finder's and the specialists' — inherits both. Unsent, the engine keeps
	// its own chains and default summariser, as before.
	backups, backupsSent := rcSetBackups()
	if backupsSent {
		opts.FallbackModels = backups
	}
	if m := rcSummaryModel(); m != "" {
		opts.CompactionModel = m
	}
	// Effort tier LAST, after every deliberate field above — ApplyEffort only
	// tightens. Zero-value Speed resolves KAI_SPEED → thorough (a no-op).
	agent.ApplyEffort(&opts, 0)

	// A second finder on another model family reviews beside the first, or
	// after it with rcFinder2AfterMain (review_commit_ensemble.go); its issues
	// join the draft before the check.
	var second *rcSecondFinder
	if !rcFinder2AfterMain {
		second = rcStartSecondFinder(ctx, publicationCtx, opts, prov, callLog)
	}
	// Specialist finders review beside both, each with one focus
	// (review_commit_specialists.go); off unless a stage names a model.
	specialists := rcStartSpecialists(ctx, publicationCtx, opts, prov, callLog)
	// The test-review lane reads the tests beside them, on its own path: its
	// findings never join the draft (review_commit_testlane.go). Nil, and so
	// inert, unless the repository's rules turn it on. A re-review of code
	// that has not changed has no tests to read again.
	if !recheck {
		testLane.start(ctx, publicationCtx, opts)
	}
	defer testLane.stop()

	started := time.Now()
	firstPassCalls := callLog.about(rcCallSubject{Finder: rcFinderMain, Pass: rcPassFirst})
	runMain := func(ctx context.Context, o agent.Options) (*agent.Result, error) {
		return rcRunAgent(ctx, rcStageMain, o, firstPassCalls)
	}
	var res *agent.Result
	var err error
	active := model
	if backupsSent {
		// A run that ends with no answer is resumed on the same model, then
		// on the set's backups (review_commit_retry.go).
		res, active, err = rcRunWithRetries(ctx, opts, started, backups, runMain)
	} else {
		res, err = runMain(ctx, opts)
	}
	if err != nil {
		// The run itself failed — in practice the model provider failing
		// every retry. Returning the error emitted NO bundle: the job exited
		// with "produced no finding at all", and the only record of why was
		// this line in the job log. Report it the way a failed fact-check is
		// reported instead, so the bundle says which kind of failure it was.
		fmt.Fprintf(os.Stderr, "  review run failed: %v\n", err)
		// A run that failed outright (the provider failing every retry) is
		// reported as a failure, as before the ensemble; the second finder's
		// partial coverage is not published in its place, so stop it rather
		// than let it bill to its deadline (Kai's review of #188).
		rcStopSecondFinder(second)
		rcStopSpecialists(specialists)
		return "", rcRunFailure(model, res, err, time.Since(started), primary.Path, readable), nil
	}
	fmt.Fprintln(os.Stderr)
	// A failover holds for the rest of this run: the coverage gate and the
	// conclusion below go to the model that is answering.
	opts.Model = active

	// Facts about how the run ENDED, gathered whether or not it wrote itself
	// down. When the write-down is missing these are the whole report the PR
	// gets, so they are collected unconditionally and cost nothing.
	inc := &rcIncomplete{
		Model:        active,
		FinishReason: string(res.FinishReason),
		Elapsed:      time.Since(started),
		Turns:        rcTurns(res.Transcript),
		FilesRead:    rcFilesRead(res.Transcript, primary.Path, readable),
		Views:        rcViews(res.Transcript),
	}
	raw := rcRestoreCodaMarker(strings.TrimSpace(res.FinalText))

	// COVERAGE GATE. A review that never opened a changed file is not a
	// verdict on it, and until now the only consequence was a line in the
	// manifest telling the reader so. Ask for the reading instead.
	//
	// This is where the misses actually are. Of 89 real defects found by
	// another reviewer and not by Kai on the same pull requests, 56 were
	// visible in the changed lines themselves — the miss rate is the same
	// whether the evidence sits in the diff (64%), in another file of the
	// same repository (67%), or behind a caller (67%). Distance is not the
	// explanation; not looking is.
	//
	// The pass RESUMES the run's own session rather than starting over, so
	// the model keeps everything it has already read and pays only for the
	// files it skipped. It is skipped entirely when the first run died on
	// the clock — there is no point asking for more reading from a run that
	// ran out of time — and its output is adopted only if it produced a
	// coda, so a failed second pass leaves the first review exactly as it
	// was.
	// transcript is what the conclusion fallback below reads. It is the FIRST
	// run's history until the gate runs, and the gate's afterwards — a resumed
	// session's transcript is the whole conversation, so it is a superset. The
	// gate exists to read files the first pass skipped, and dropping its
	// transcript here would throw away exactly the reading it was run for.
	transcript := res.Transcript

	unopened := rcUnopenedChanged(scope, inc.FilesRead)
	// What the gate did, and the bullets it found, for the benchmark
	// (review_commit_trace_inputs.go).
	gateRecord := rcCoverageGateRecord{Unopened: unopened}
	firstPass := rcIssuesOf(raw)
	if len(unopened) > 0 && res.FinishReason != message.FinishReasonTimeBudget && res.SessionID != "" {
		if left := rcGateHeadroom(started); left <= 0 {
			fmt.Fprintf(os.Stderr, "\n  coverage gate: %d file(s) unopened, but not enough clock left to ask\n", len(unopened))
			gateRecord.Skipped = "not enough clock left"
		} else {
			gateRecord.Ran = true
			fmt.Fprintf(os.Stderr, "\n  coverage gate: %d of %d changed file(s) never opened — asking for them\n",
				len(unopened), len(scope))
			gate := opts
			gate.SessionID = res.SessionID
			gate.MaxTurns = rcCoverageGateTurns(len(unopened))
			gate.Prompt = rcCoverageGatePrompt(unopened)
			gate.InjectedContext = "" // already in the session's history
			// Its own clock. `ctx` carries rcReviewHardDeadline counted from
			// the START of the first pass, so a first run that spent its turns
			// but finished cleanly could hand the gate seconds — and a gate
			// that then died on that inherited deadline would write
			// FinishReasonTimeBudget over a first pass that had finished
			// perfectly well. Same reasoning as rcConcludeFromTranscript's
			// fresh deadline, and the soft budget is scaled down to match.
			gate.SoftTimeBudget = left
			gate.SoftTimeBudgetExtension = 0
			res2, err2 := func() (*agent.Result, error) {
				// Its own scope so the cancel is DEFERRED. It fires on any
				// exit from agent.Run, not only the ordinary one, which is
				// what makes "does the runner leave a session lock or a
				// goroutine behind on an abort?" a question this code does
				// not have to answer.
				gctx, gcancel := context.WithTimeout(context.Background(), left)
				defer gcancel()
				gateCalls := callLog.about(rcCallSubject{Finder: rcFinderMain, Pass: rcPassCoverageGate})
				return rcRunAgent(gctx, rcCostStageCoverageGate, gate, gateCalls)
			}()
			switch {
			case err2 != nil:
				fmt.Fprintf(os.Stderr, "  coverage gate failed (%v) — keeping the first review\n", err2)
				gateRecord.Error = err2.Error()
			default:
				// A resumed session's Transcript is the WHOLE conversation, so
				// these are assignments, not additions. Adding would have
				// counted the first pass's turns twice and republished the
				// very 2x overcount this change removes from the manifest.
				//
				// Verified in kai-engine rather than assumed, because the
				// property lives outside this repo and nothing here can test
				// it: runner.go's resolveSession loads s.History() as the seed
				// `hist` on the opts.SessionID path, and res.Transcript is
				// assigned that same history. res.SessionID is likewise set
				// whenever a session exists (`if sess != nil { res.SessionID =
				// sess.ID }`), and the review always passes SessionStore, so
				// the gate's `res.SessionID != ""` guard is satisfied on every
				// grounded run rather than silently never firing.
				inc.Elapsed = time.Since(started)
				inc.Turns = rcTurns(res2.Transcript)
				inc.FilesRead = rcMergeFilesRead(inc.FilesRead, rcFilesRead(res2.Transcript, primary.Path, readable))
				transcript = res2.Transcript
				// Adopt the second answer only when it is a WHOLE review. A
				// second pass that ran out of turns mid-write can carry the
				// marker and none of the fields behind it, and swapping that
				// in would turn a good first review into an incomplete
				// finding. When it is not usable the first review stands and
				// the fallback below still gets the gate's transcript, so the
				// files it opened are not lost either.
				var adopted bool
				raw, inc.FinishReason, adopted = rcMergeGate(raw, res2.FinalText, string(res2.FinishReason))
				gateRecord.Adopted = adopted
				// What this pass viewed is behind the published review only
				// when that review is this pass's answer or is about to be
				// written from its transcript.
				if adopted || rcNeedsConclusion(raw) {
					inc.Views = append(inc.Views, rcViews(res2.Transcript)...)
				}
				if still := rcUnopenedChanged(scope, inc.FilesRead); len(still) > 0 {
					fmt.Fprintf(os.Stderr, "  coverage gate: %d file(s) still unopened\n", len(still))
				}
			}
		}
	}
	switch {
	case gateRecord.Ran || gateRecord.Skipped != "":
	case len(unopened) == 0:
		gateRecord.Skipped = "every changed file was opened"
	case res.FinishReason == message.FinishReasonTimeBudget:
		gateRecord.Skipped = "the first pass ran out of time"
	default:
		gateRecord.Skipped = "no session to resume"
	}
	trace.coverageGate(gateRecord, firstPass)
	// A run that ran out of road — the soft time budget fired, or the loop
	// ended without ever emitting the structured coda — has read the code
	// but never wrote the review down. Don't ship that as an empty finding:
	// make ONE direct conclusion call over the run's own transcript, forcing
	// the write-down from what was already seen. (PR#89 dogfood: 5m38s of
	// healthy exploration, budget expiry at a turn boundary, hollow finding
	// posted as success.)
	//
	// The condition is the ANSWER, not the finish reason. It used to be
	// "timed out OR no marker", from before rcUsableCoda existed — and once
	// the gate could set inc.FinishReason, a gate that died on the clock
	// would fire this branch and overwrite a perfectly good first review with
	// a transcript conclusion. A run that timed out has no usable coda by
	// construction, so !rcUsableCoda already covers the case the first clause
	// was there for, without covering the one it should not.
	if rcNeedsConclusion(raw) {
		fmt.Fprintf(os.Stderr, "  review ended without a conclusion (finish=%s) — requesting one from the transcript…\n", inc.FinishReason)
		conclusionCalls := callLog.about(rcCallSubject{Finder: rcFinderMain})
		concluded, category := rcConcludeFromTranscript(publicationCtx, prov, active, transcript, conclusionCalls)
		if concluded != "" {
			raw = rcRestoreCodaMarker(concluded)
			// A conclusion over a run that barely started is not a review of
			// the change. Running out of time alone is not this: a run that
			// read the code and timed out concludes from real evidence.
			if inc.Turns < rcPartialMinTurns || len(inc.FilesRead) == 0 {
				rcNotePartial(rcPartialThinConclusion)
			}
		} else {
			inc.ConclusionCategory, inc.ConclusionModel = category, rcStageModel(rcStageConclusion, active)
		}
	}
	// Findings written as prose bullets with no ISSUES section in the coda
	// (review_commit_prose_issues.go).
	fromProse := false
	if recovered, n := rcRecoverProseIssues(raw); n > 0 {
		fmt.Fprintf(os.Stderr, "  coda had no ISSUES section — %d located bullet(s) taken from the prose\n", n)
		raw = recovered
		fromProse = true
	}
	// The second finder's issues join the first's before the sweep and the
	// check (review_commit_ensemble.go), and before the earlier-point tags and
	// section are taken, so its bullets and a stand-in review of its own go
	// through the same handling as the main finder's.
	// Which finders propose each bullet is recorded through the merges, so a
	// repeat a merge drops still counts for the bullet it repeats
	// (review_commit_finders.go).
	finders := newRcFinderLedger()
	if rcUsableCoda(raw) {
		finders.addAll(rcIssuesOf(raw), rcFinderMain)
		trace.proposeDraft(rcFinderMain, inc.Model, rcIssuesOf(raw), fromProse)
	}
	if rcFinder2AfterMain {
		deadline, _ := ctx.Deadline()
		second = rcStartSeededFinder(ctx, publicationCtx, opts, prov, transcript, time.Until(deadline), callLog)
	}
	if !rcUsableCoda(raw) {
		// The main finder wrote nothing to publish, so whatever is published
		// instead (the second finder's review, the sweep's points) does not
		// rest on what it viewed.
		inc.Views = nil
	}
	raw = rcWithSecondFinder(raw, rcAwaitSecondFinder(second), finders, trace)
	specIssues, specBy := rcAwaitSpecialists(specialists, trace)
	raw = rcWithSpecialists(raw, specIssues, specBy, finders, trace)
	// Which ISSUES are earlier points is set aside while the bullets are
	// merged, folded and challenged by their wording (review_commit_earlier.go).
	tagged := raw
	raw, earlier := rcTakeEarlierTags(raw)
	trace.editedDraft("tags taken off", tagged, raw)
	// The reviewer's account of the previous review's points
	// (review_commit_status.go): read now, because the published review is
	// reassembled from the fact-check and carries no EARLIER list.
	raw, earlierClaims := rcTakeEarlierSection(raw)
	// With KAI_REVIEW_PARTIAL off this is the review as it was: a draft with
	// no usable coda skips the sweep, the check, rank and humanize, and its
	// text is returned as it is. On, a draft with no coda is never published:
	// the sweep's proposals go to the check instead (rcDraftForCheck), and
	// the review is marked partial.
	partialOn := rcPartialOn()
	var sw rcSweepResult
	sweepOnly, reviewable := false, rcUsableCoda(raw)
	if partialOn {
		sw = rcAwaitSweep(sweep)
		rcNoteSweepGaps(sw)
		if !reviewable {
			rcNotePartial(rcPartialNoCoda)
		}
		raw, sweepOnly, reviewable = rcDraftForCheck(raw, sw.Issues)
		if sweepOnly {
			fmt.Fprintf(os.Stderr, "  no finder wrote a review — sending the sweep's %d proposal(s) to the check\n", len(sw.Issues))
		}
	} else if reviewable {
		sw = rcAwaitSweep(sweep)
		rcNoteSweepGaps(sw)
	}
	if reviewable {
		// Every bullet the sweeps wrote, and the repeats they dropped beside
		// the review.
		trace.sweepProposals(sw)
		if len(sw.Issues) > 0 {
			before := len(rcIssuesOf(raw))
			// As the sweeps wrote them, for the stage record.
			proposed := append([]string(nil), sw.Issues...)
			// The sweep's bullets carry their own severity tags. They come
			// off before anything matches them by wording — the merge into
			// the draft, the duplicate check, and withholding unsettled
			// proposals after the challenge — and are remembered like the
			// reviewer's (review_commit_earlier.go).
			for i, is := range sw.Issues {
				stripped, tags := rcSplitTags(is)
				sw.Issues[i] = strings.TrimSpace(stripped)
				trace.editPending(is, sw.Issues[i], "tags taken off")
				if tags != "" {
					if earlier == nil {
						earlier = map[string]string{}
					}
					rcRememberTags(earlier, "issues", "- "+sw.Issues[i], tags)
				}
			}
			var matched []string
			draft := raw
			raw, matched = rcDraftWithSweepMatched(draft, sw.Issues)
			finders.merged(sw.Issues, matched, sw.By, rcFinderSweep)
			trace.draftMerge(rcMergeStepSweep, draft, sw.Issues, proposed, matched, sw.By, rcFinderSweep)
			fmt.Fprintf(os.Stderr, "  sweep: %d defect(s) proposed from %d chunk(s) — %d added to the reviewer's %d\n",
				len(sw.Issues), sw.Chunks, len(rcIssuesOf(raw))-before, before)
		}
		// A point whose every cited line is a comment is a nit, whatever
		// the model called it (review_commit_nitline.go).
		unmarked := raw
		raw = rcMarkCommentNits(raw, func(path string) ([]string, bool) { return rcFileLines(hash, path) })
		trace.editedDraft("marked a nit: every line it cites is a comment", unmarked, raw)
		fmt.Fprintln(os.Stderr, "  challenging proposed defects before publication…")
		gateModel := rcChallengeModel(model)
		if gateModel != model {
			fmt.Fprintf(os.Stderr, "  challenge model: %s (review model %s)\n", gateModel, model)
		}
		extra := append(append([]rcSource(nil), sw.Sources...), rcNpmChallengeSources(npmSrc)...)
		extra = append(extra, rcRulesChallengeSources(changed)...)
		checkSources, sandbox := rcChallengeSources(transcript), rcConfiguredSandbox()
		var checkInput *rcCheckInput
		if rcSaveCheckInputOn() {
			checkInput = rcNewCheckInput(publicationCtx, gateModel, raw, checkSources, extra, sandbox != nil, sw.Issues)
		}
		gateWork := &rcGateWork{}
		res, err := rcChallengeReviewWith(publicationCtx, prov, gateModel, raw, checkSources, extra, sandbox, gateWork, trace, callLog)
		gateWork.record(rcRun, rcGateStage(publicationCtx))
		if err == nil {
			res.CheckInput = checkInput
			if n := rcWithholdUnsettledSweep(res, sw.Issues); n > 0 {
				fmt.Fprintf(os.Stderr, "  sweep: %d proposal(s) the check could not settle were withheld\n", n)
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "  review challenge incomplete: %v\n", err)
			inc.ChallengeFailure = err.Error()
			inc.ChallengeCategory, inc.ChallengeModel = rcFailureCategory(err), gateModel
			return "", inc, nil
		}
		// The check settled what is true; the selection step chooses what is
		// worth publishing (review_commit_ensemble.go).
		ranked := rcRankSupported(publicationCtx, prov, intent, diff, len(changed), res, rcRun, callLog)
		// Then only what is in the change and, when both sweeps read the
		// diff, what more than one proposal raised (review_commit_publish.go).
		rcRecordProposers(res, finders)
		rcRecordSeverity(res, earlier)
		rcPublishGate(res, rcRepoFrom(publicationCtx), ranked && sw.Passes >= 2)
		// Then the confirmed findings, reworded for the person reading the PR
		// (review_commit_humanize.go). Wording only: no verdict changes. With
		// the one-claim rewrite on, the rewording runs before the review is
		// taken and its one-defect statement becomes what is posted;
		// KAI_REVIEW_ONE_CLAIM=0 keeps it beside the check's wording instead.
		oneClaim := rcOneClaimOn()
		if oneClaim {
			rcHumanize(publicationCtx, prov, intent, res, callLog)
			if n, kept := rcApplyOneClaim(res, earlier); n+kept > 0 {
				fmt.Fprintf(os.Stderr, "  one claim: rewrote %d of %d posted finding(s) (kept original: %d)\n", n, n+kept, kept)
			}
		}
		raw = res.Review
		if !oneClaim {
			rcHumanize(publicationCtx, prov, intent, res, callLog)
		}
		inc.Challenge = res
		// One root cause, one finding: a short call groups the confirmed
		// findings that repeat each other (review_commit_group.go).
		grouped, grouping := rcGroupDuplicateIssues(publicationCtx, prov, gateModel, raw, earlier, callLog)
		if folded := len(grouping.Folds); folded > 0 {
			fmt.Fprintf(os.Stderr, "  grouping: %d repeated finding(s) folded into the one they repeat\n", folded)
			raw = grouped
		}
		trace.grouping(grouping)
		trace.annotate(res, finders)
	}
	// No review, and no checked sweep finding to publish under its account.
	// A sweep whose proposals all failed says nothing about the change, because
	// nothing else read it: the run is unfinished either way.
	if partialOn && (!reviewable || (sweepOnly && len(rcIssuesOf(raw)) == 0)) {
		fmt.Fprintln(os.Stderr, "  no finder wrote a review and no sweep finding held up — reporting an incomplete review")
		return "", inc, nil
	}
	inc.SweepOnly = sweepOnly
	// The test lane's record, assembled once the defect review has settled
	// what it publishes: a point the defect review already makes appears
	// once, as the defect.
	var publishedDefects []rcAllegationResult
	if inc.Challenge != nil {
		publishedDefects = inc.Challenge.Allegations
	}
	sameAsDefect := testLane.sameAsDefectAsk(publicationCtx, prov)
	inc.Tests = testLane.finish(rcTestLaneGrace, publishedDefects, sameAsDefect)
	final := rcPutEarlierTags(raw, earlier)
	if prior != nil {
		inc.Earlier = rcEarlierStatuses(prior, earlierClaims, final, inc.Challenge, earlier, priorChanged, priorKnown)
		counts := map[string]int{}
		for _, e := range inc.Earlier {
			counts[e.Status]++
		}
		fmt.Fprintf(os.Stderr, "  earlier points: %d fixed, %d withdrawn, %d open, %d unknown\n",
			counts[rcEarlierFixed], counts[rcEarlierWithdrawn], counts[rcEarlierOpen], counts[rcEarlierUnknown])
	}
	return final, inc, nil
}

// rcCommitContextReserve is how much of rcMaxAuthorContextBytes is held back
// for the commit messages, and rcMaxPRDescriptionBytes is what is left for the
// description after it and the block's own header.
//
// Derived rather than chosen, so the guarantee the comment makes is the
// guarantee the arithmetic makes. A flat 6KB cap inside an 8KB context left
// the claim "the description cannot crowd the commits out" true only by
// accident and only approximately: a near-cap description plus the header
// left the commits a sliver, and the truncation that took the rest happened
// somewhere else entirely (rcRunReviewAgent's rcMaxAuthorContextBytes cut).
const (
	rcCommitContextReserve  = 2 * 1024
	rcPRDescriptionHeader   = 256 // the block's own prose, generously rounded
	rcMaxPRDescriptionBytes = rcMaxAuthorContextBytes - rcCommitContextReserve - rcPRDescriptionHeader
)

// rcWithPRDescription puts the pull request's own description at the front of
// the author context.
//
// AUTHOR CONTEXT is what the reviewer tests the code against — the prompt tells
// it to treat this as the author's account of the change. It has always been
// built from commit messages, and on a pull request that is the wrong document:
// it is what the author wrote about a commit, not about the change. Every
// review a customer has had was judged against the wrong statement of intent.
//
// The description leads and the commits follow, so if anything is truncated it
// is the supporting detail rather than the claim being tested.
//
// Read from the environment rather than a flag because the review pod inherits
// it: kai-server injects KAI_PR_TITLE / KAI_PR_BODY into the runner, and the
// built-in workflow needs no change to pass them on. Absent — a local
// review-commit, a push that is not a pull request, an older control plane —
// and the author context is exactly what it is today.
func rcWithPRDescription(commits string) string {
	title := strings.TrimSpace(os.Getenv("KAI_PR_TITLE"))
	body := strings.TrimSpace(os.Getenv("KAI_PR_BODY"))
	if title == "" && body == "" {
		return commits
	}
	var b strings.Builder
	b.WriteString("THE PULL REQUEST, in the author's words. This is the change's stated goal; " +
		"the commit messages below are how it was built.\n\n")
	if title != "" {
		b.WriteString("# ")
		b.WriteString(title)
		b.WriteString("\n\n")
	}
	if body != "" {
		if len(body) > rcMaxPRDescriptionBytes {
			body = body[:rcMaxPRDescriptionBytes] + "\n\n... (description truncated)"
		}
		b.WriteString(body)
		b.WriteString("\n\n")
	}
	if strings.TrimSpace(commits) != "" {
		b.WriteString("--- the commits that make it up ---\n\n")
		b.WriteString(commits)
	}
	return strings.TrimSpace(b.String())
}

// rcPathsOf lists the files a change touches, from the diff STAT rather than
// from the prompt's diff text.
//
// The distinction is the whole point. The prompt's diff is truncated at
// maxReviewCommitDiffBytes, deletions end their hunk at `+++ /dev/null`, and a
// binary or mode-only change has no `+++` header at all — so reading paths out
// of it silently omits files on exactly the large changes the turn budget and
// the coverage gate exist for. rcCommitDiffStat asks git for the file list and
// has none of those holes.
//
// It is also the list the server compares the manifest against
// (changedFilesNotListed reads the bundle's diff.files, which is this), so the
// gate now asks for precisely the files the review will otherwise be shown to
// have skipped.
func rcPathsOf(files []finding.DiffFile) []string {
	out := make([]string, 0, len(files))
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		p := strings.TrimSpace(f.Path)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// rcUnopenedChanged returns the changed files that do not appear in what the
// run recorded opening. It is deliberately the same comparison the server
// renders under the coverage manifest, so the gate and the disclosure can
// never disagree about which files were skipped.
//
// The capture walks tool-call arguments for path fields, so a file can be
// absent from the manifest and still have been read — asking for it again
// costs a turn and is the cheap side of that error.
func rcUnopenedChanged(changed, filesRead []string) []string {
	if len(changed) == 0 {
		return nil
	}
	read := make(map[string]bool, len(filesRead))
	for _, r := range filesRead {
		read[r] = true
	}
	var out []string
	for _, c := range changed {
		if read[c] {
			continue
		}
		// A manifest entry may be an ABSOLUTE path — the run works in a
		// mktemp checkout — so a read path that ends in the changed path
		// counts as having opened it.
		//
		// Only that direction. The mirror test, "the changed path ends in the
		// read path", is unsound: with `db/secrets.go` and `pkg/db/secrets.go`
		// both changed and only the first opened, it declares the second
		// opened too and drops the one file the gate exists to name. Two
		// changed files sharing a tail is not exotic in a repo with parallel
		// package trees, and the failure is silent.
		hit := false
		for _, r := range filesRead {
			if strings.HasSuffix(r, "/"+c) {
				hit = true
				break
			}
		}
		if !hit {
			out = append(out, c)
		}
	}
	return out
}

// rcMergeFilesRead unions two manifests, keeping order and dropping repeats.
func rcMergeFilesRead(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, s := range append(append([]string{}, a...), b...) {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// rcGateMinHeadroom is the least clock worth starting a second pass with, and
// rcGateMaxBudget the most it may take. Below the floor the gate would produce
// a truncated answer and a worse manifest than saying nothing.
const (
	rcGateMinHeadroom = 45 * time.Second
	rcGateMaxBudget   = 4 * time.Minute
)

// rcGateHeadroom is how long the coverage pass may run: what remains of the
// review's hard deadline, capped, or zero when there is not enough left to be
// worth asking. The gate is an addition to a review that already has an
// answer, so it never gets to be the thing that makes the run late.
func rcGateHeadroom(started time.Time) time.Duration {
	left := rcReviewHardDeadline - time.Since(started)
	if left < rcGateMinHeadroom {
		return 0
	}
	if left > rcGateMaxBudget {
		return rcGateMaxBudget
	}
	return left
}

// rcMergeGate decides what a finished coverage pass changes about the review:
// the answer to keep, how the run ended, and whether the second answer was the
// one adopted.
//
// It is a function rather than four lines inside rcRunReviewAgent because the
// two rules in it are the ones that broke, and neither is observable from a
// test that drives the helpers around it:
//
//   - the finish reason belongs to the pass that finished LAST, adopted or
//     not, or the manifest describes a pass that is no longer the last thing
//     to have happened;
//   - a second answer replaces the first only when it is a WHOLE review, or a
//     pass that ran out of turns mid-write turns a good review into an
//     incomplete finding.
//
// Reverting either rule now fails a test instead of nothing.
func rcMergeGate(firstRaw, secondRaw, secondFinish string) (raw, finish string, adopted bool) {
	raw, finish = firstRaw, secondFinish
	if s := rcRestoreCodaMarker(strings.TrimSpace(secondRaw)); rcUsableCoda(s) {
		return s, secondFinish, true
	}
	return raw, finish, false
}

// rcNeedsConclusion reports whether the review still has to be written down.
//
// The ANSWER decides, not the finish reason. It used to be "timed out OR no
// marker", from before rcUsableCoda existed — and once the gate could set the
// finish reason, a gate that died on the clock fired this branch and
// overwrote a perfectly good first review with a transcript conclusion. A run
// that timed out has no usable coda by construction, so this covers the case
// the timeout clause was there for and not the one it should not.
func rcNeedsConclusion(raw string) bool { return !rcUsableCoda(raw) }

// rcRestoreCodaMarker puts back the marker line when the answer carries the
// coda's fields without it. The reviewer model drops that line far more often
// than it keeps it — 78 of 84 finished answers across seven regression runs
// ended in a complete INTENT_MATCH / MERGE_READY / SUMMARY / ISSUES block with
// no marker above it — and every one of them was then treated as a review
// that never concluded: thrown away, the coverage gate's rewrite thrown away
// with it, and replaced by a tool-less conclusion written from the transcript.
//
// The coda starts at the LAST line that opens with INTENT_MATCH: and is
// followed by MERGE_READY: or SUMMARY:, so prose that merely mentions the
// field, or quotes an example block earlier on, is left alone. A horizontal
// rule the model put between prose and coda goes with the marker it stood in
// for.
func rcRestoreCodaMarker(raw string) string {
	if strings.Contains(raw, rcReviewDataMarker) {
		return raw
	}
	lines := strings.Split(raw, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), "INTENT_MATCH:") {
			continue
		}
		tail := strings.Join(lines[i+1:], "\n")
		if !strings.Contains(tail, "MERGE_READY:") && !strings.Contains(tail, "SUMMARY:") {
			return raw
		}
		prose := strings.TrimSpace(strings.Join(lines[:i], "\n"))
		prose = strings.TrimSpace(strings.TrimSuffix(prose, "---"))
		coda := strings.Join(lines[i:], "\n")
		if prose == "" {
			return rcReviewDataMarker + "\n" + coda
		}
		return prose + "\n\n" + rcReviewDataMarker + "\n" + coda
	}
	return raw
}

// rcUsableCoda reports whether a raw answer carries a machine coda the
// pipeline can actually read, rather than just the line that introduces one.
//
// The distinction matters wherever one answer replaces another. A pass that
// ran out of turns mid-write emits the marker and stops, and treating that as
// a review would swap a complete one for an incomplete finding.
func rcUsableCoda(raw string) bool {
	i := strings.Index(raw, rcReviewDataMarker)
	if i < 0 {
		return false
	}
	tail := raw[i+len(rcReviewDataMarker):]
	return strings.Contains(tail, "INTENT_MATCH:") || strings.Contains(tail, "SUMMARY:")
}

// rcCoverageGateTurns bounds the second pass: a turn to open each skipped file
// and a few to fold what they contain back into the review. Small on purpose —
// this pass exists to close a hole, not to start the review over.
func rcCoverageGateTurns(unopened int) int {
	n := unopened + 4
	if n > 16 {
		return 16
	}
	return n
}

// rcCoverageGatePrompt is the second pass's whole instruction. It names the
// files rather than asking the model to work out what it skipped, and it asks
// for the WHOLE review again rather than a supplement, because the coda is
// what the pipeline parses and a partial second answer would have to be
// merged with the first by hand.
func rcCoverageGatePrompt(unopened []string) string {
	var b strings.Builder
	b.WriteString("Before your review can stand, these files are part of this change and you did not open them:\n\n")
	const cap = 12
	shown := unopened
	if len(shown) > cap {
		shown = shown[:cap]
	}
	for _, p := range shown {
		b.WriteString("- ")
		b.WriteString(p)
		b.WriteString("\n")
	}
	if len(unopened) > cap {
		fmt.Fprintf(&b, "- …and %d more\n", len(unopened)-cap)
	}
	b.WriteString("\nOpen each one and apply the same sweep you applied to the rest of the change. " +
		"Then output your review AGAIN in full, ending with the machine coda exactly once — " +
		"revised if what you just read changes it, unchanged if it does not. " +
		"Do not describe what you did in this pass; write the review.")
	return b.String()
}

// rcTurns counts the model's turns in a transcript.
//
// Not len(transcript): that is the MESSAGE count — the prompt, each assistant
// turn, and each tool result — which is roughly twice the number of turns.
// The coverage manifest published it as "turns" and told every reader of a
// review that it had run about twice as long as it did. A manifest that exists
// to stop overclaiming cannot overclaim by 2x.
func rcTurns(transcript []message.Message) int {
	n := 0
	for _, m := range transcript {
		if m.Role == message.RoleAssistant {
			n++
		}
	}
	return n
}

// rcIncomplete records how a review run ENDED, so a run that never wrote
// itself down can still say something true about itself.
//
// The 2026-09-08 kai-server#184 shape: 12m7s of real reviewing against a
// 39-file diff, the soft budget expires at a turn boundary
// (FinishReasonTimeBudget), the transcript-conclusion fallback then blows its
// own deadline, and rcParseReviewOutput sees nothing. The old behaviour was to
// return an error here — which, because the review step runs the CLI unguarded
// under set -eu, aborted the job BEFORE the ingest and left the PR with
// "Couldn't finish reviewing this change" and no trace of the twelve minutes.
// Losing the work is not the same as reporting that it did not finish.
type rcIncomplete struct {
	ChallengeFailure string
	FinishReason     string
	// Model is the review agent's model. The categories and the stage models
	// below are fixed labels and model ids, never error text: they ride in the
	// bundle (rcIncompleteReasonOf), which the server stores and logs.
	Model              string
	ChallengeCategory  string
	ChallengeModel     string
	ConclusionCategory string
	ConclusionModel    string
	// RunFailure is the review agent's own error when the run failed
	// outright; RunCategory is rcFailureCategory's label for it.
	RunFailure  string
	RunCategory string
	Elapsed     time.Duration
	Turns       int
	FilesRead   []string
	// Views is what the run's file views answered (review_commit_views.go).
	Views []rcView
	// Challenge is the gate's structured record when it PUBLISHED a review.
	// Unlike ChallengeFailure, the review body is real and kept; items it
	// could not settle are listed in it under "Could not verify".
	Challenge *rcChallengeResult
	// Earlier is what became of each point of the previous review
	// (review_commit_status.go); nil when there was none.
	Earlier []rcEarlierStatus
	// SweepOnly marks a run where no finder wrote a review but the sweep's
	// proposals were checked and some held up: its findings are real, and the
	// review is still unfinished.
	SweepOnly bool
	// Tests is the test-review lane's record (review_commit_testlane.go),
	// nil when the lane is off.
	Tests *rcTestLaneReview
}

// rcTestsOf is the test lane's record a bundle carries, nil for none.
func rcTestsOf(inc *rcIncomplete) *rcTestLaneReview {
	if inc == nil {
		return nil
	}
	return inc.Tests
}

// rcTestSectionOf is the review's "Tests" section, "" for none.
func rcTestSectionOf(inc *rcIncomplete) string {
	if tests := rcTestsOf(inc); tests != nil {
		return tests.Section
	}
	return ""
}

// rcEarlierOf is the earlier-point statuses a bundle carries: none from a
// review that did not finish.
func rcEarlierOf(inc *rcIncomplete, incomplete bool) []rcEarlierStatus {
	if inc == nil || incomplete {
		return nil
	}
	return inc.Earlier
}

// rcCoverage is the machine-written record of what a review actually did:
// which files it opened, over how many turns, in how long.
//
// It exists because the reviewer's own "Scope:" paragraph is model-authored
// prose, and prose can be wrong about itself — reviews on kai-desktop#288 and
// #300 named the repository they were reading as kai-engine and kai-server.
// A reader cannot tell a confident clean verdict that read everything from a
// confident clean verdict that read two files, and neither can we. This is the
// half of the answer that cannot hallucinate.
//
// These facts were already gathered on every grounded run and thrown away
// unless the run died (see rcIncomplete). Now they always ship.
type rcCoverage struct {
	FilesRead []string `json:"filesRead,omitempty"`
	Turns     int      `json:"turns,omitempty"`
	Seconds   int      `json:"seconds,omitempty"`
}

// rcCoverageOf converts the run's own account of itself into the bundle's
// coverage record. Nil in, nil out: the fast pass makes one call over the diff
// and opens nothing, so it has no manifest to publish and omitempty drops the
// field entirely rather than claiming it read zero files.
func rcCoverageOf(inc *rcIncomplete) *rcCoverage {
	if inc == nil {
		return nil
	}
	return &rcCoverage{
		FilesRead: inc.FilesRead,
		Turns:     inc.Turns,
		Seconds:   int(inc.Elapsed.Round(time.Second).Seconds()),
	}
}

// rcFilesRead pulls the distinct FILES the run actually opened out of its tool
// calls. Deliberately cheap and schema-loose, like rcChangedSymbols: any tool
// that names a file names it in a "path" or "file_path" field, and a missed one
// only shortens a list that is already a courtesy.
//
// Directories are dropped, and root is how. The same "path" argument that a
// file read uses is also what a directory listing passes, so the manifest
// published "What I opened — 6 files" over a list whose first two entries were
// `frontend` and `frontend/dist` (kai-desktop#314), and "4 files" over one
// containing `cmd/kai` (kai-cli#99). A coverage report that miscounts its own
// coverage is the one thing this feature cannot afford.
//
// Only a CONFIRMED directory is dropped. A path that does not resolve — an
// absolute path from another tree, a bare name, anything stat cannot answer —
// is kept, because the cost is asymmetric: an extra entry slightly overstates
// what was read, while a wrongly dropped one makes changedFilesNotListed
// accuse the review of skipping a file it actually opened.
func rcFilesRead(transcript []message.Message, root string, readable *boundary.Boundary) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range transcript {
		for _, pt := range m.Parts {
			tc, ok := pt.(message.ToolCall)
			if !ok {
				continue
			}
			var args struct {
				FilePath string `json:"file_path"`
				Path     string `json:"path"`
			}
			if json.Unmarshal([]byte(tc.Input), &args) != nil {
				continue
			}
			for _, p := range []string{args.FilePath, args.Path} {
				if p == "" || seen[p] {
					continue
				}
				seen[p] = true
				if rcIsDir(root, p, readable) {
					continue
				}
				out = append(out, p)
			}
		}
	}
	sort.Strings(out)
	return out
}

// rcIsDir reports whether p names a directory in the reviewed checkout.
//
// Answers only what the filesystem confirms: a stat that fails, for any reason,
// is not a directory as far as this is concerned. See rcFilesRead for why the
// uncertain case keeps the entry rather than dropping it.
func rcIsDir(root, p string, readable *boundary.Boundary) bool {
	full := p
	if !filepath.IsAbs(full) {
		if root == "" {
			return false
		}
		full = filepath.Join(root, p)
	}
	fi, err := readable.Stat(full)
	return err == nil && fi.IsDir()
}

// rcIncompleteProse is the review of last resort: not a review at all, but an
// honest account of a run that read code and ran out of road. It exists so the
// finding still carries something a human can act on — how long it ran, why it
// stopped, and what it had opened when it did — instead of the PR being told
// the review could not be started.
//
// It never guesses a verdict. The caller leaves match and readiness Unknown,
// which is the one value that means "I have no opinion" rather than any point
// on the merge/do-not-merge scale.
func rcIncompleteProse(inc *rcIncomplete) string {
	if inc == nil {
		return ""
	}
	if inc.ChallengeFailure != "" {
		return "**This review did not finish.** The draft's defect claims could not be checked before publication. " +
			"The unchecked draft has been withheld; this is not an approval or a verdict on the change. Re-run the review."
	}
	if inc.RunFailure != "" {
		return "**This review did not finish.** " + rcProseRunFailed + " after " + inc.Elapsed.Round(time.Second).String() +
			", so nothing here is a verdict on the change. Re-run the review."
	}
	reason := "the run ended without writing its review down"
	if inc.FinishReason == string(message.FinishReasonTimeBudget) {
		reason = "the review ran out of time before it could write its conclusion"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**This review did not finish.** After %s and %d turns, %s, and the follow-up request for a conclusion from the transcript also failed.\n\n",
		inc.Elapsed.Round(time.Second), inc.Turns, reason)
	if n := len(inc.FilesRead); n > 0 {
		const cap = 20
		shown := inc.FilesRead
		more := ""
		if n > cap {
			shown = shown[:cap]
			more = fmt.Sprintf("\n- …and %d more", n-cap)
		}
		fmt.Fprintf(&b, "It had opened %d file(s) before it stopped:\n\n- %s%s\n\n", n, strings.Join(shown, "\n- "), more)
	} else {
		b.WriteString("It had not opened any files before it stopped.\n\n")
	}
	if inc.SweepOnly {
		b.WriteString("The line-by-line sweep of the diff did finish, and the findings below are the proposals from it " +
			"that held up when checked. Nothing else is a verdict on the change: nothing followed its callers or " +
			"assessed it as a whole, so apart from these findings treat it as \"not reviewed\" rather than " +
			"\"reviewed and clean\". Re-run the review.")
		return b.String()
	}
	b.WriteString("Nothing here is a verdict on the change: no claim was checked to completion, " +
		"so treat this as \"not reviewed\" rather than \"reviewed and clean\". Re-run the review, " +
		"or split the change into smaller pieces if it keeps exhausting the budget.")
	return b.String()
}

// rcConcludeFromTranscript asks for the final write-up over the review run's
// message history. Best-effort: any failure returns "" and the caller keeps
// whatever the run produced. The second result is rcFailureCategory's label
// for why it returned "".
//
// With KAI_REVIEW_PARTIAL off it is one call, as it always was, and any text
// is adopted. On, only a reply that carries a usable coda is returned, with
// stray tool-call text removed: anything less is no review, and adopting it
// published text like "<tool_call>kai_code_read add.go" under "Nothing jumped
// out". A reply with nothing usable is asked for once more on the same model,
// then — when the server sent the set's backups — on each backup in order.
func rcConcludeFromTranscript(ctx context.Context, prov provider.Provider, model string, transcript []message.Message, callLog *rcCallLog) (string, string) {
	first := rcStageModel(rcStageConclusion, model)
	if !rcPartialOn() {
		return rcConcludeWithModel(ctx, prov, rcStageConclusion, first, transcript, callLog)
	}
	// This walks the backups itself, so each call is a plain one.
	ctx = rcWithoutSendBackups(ctx)
	attempt := func(m string) (string, string) {
		text, category := rcConcludeWithModel(ctx, prov, rcStageConclusion, m, transcript, callLog)
		if text == "" {
			return "", category
		}
		if text = rcRestoreCodaMarker(rcWithoutStrayToolCalls(text)); rcUsableCoda(text) {
			return text, ""
		}
		fmt.Fprintf(os.Stderr, "  conclusion from %s carried no review; rejecting it\n", m)
		return "", rcConclusionCategoryNoCoda
	}
	text, category := attempt(first)
	retry, sameModel := rcConcludeRetryable(category)
	if text == "" && retry && sameModel {
		text, category = attempt(first)
		retry, _ = rcConcludeRetryable(category)
	}
	if text != "" || !retry {
		return text, category
	}
	backups, _ := rcSetBackups()
	reason := rcSwapTransient
	switch category {
	case "empty":
		reason = rcSwapEmpty
	case rcConclusionCategoryNoCoda:
		reason = rcSwapNoCoda
	}
	for _, b := range backups {
		if ctx.Err() != nil {
			break
		}
		if strings.EqualFold(b, first) {
			continue
		}
		fmt.Fprintf(os.Stderr, "  conclusion: failing over from %s to the set's backup %s\n", first, b)
		rcRun.swapped(rcStageConclusion, first, b, reason)
		t, c := attempt(b)
		if t != "" {
			return t, ""
		}
		if c == "usage_limit" {
			// The budget is spent for every model, as in rcSendOnSet: no
			// further backup can answer, and this, not the first failure,
			// says why the conclusion failed. Other failures can be one
			// model's own, so the next backup is still worth asking.
			return "", c
		}
	}
	return text, category
}

// rcConclusionPrompt asks a finder to write its review down from what it has
// already seen. With KAI_REVIEW_PARTIAL on it also says no tools are left,
// because a model that carries on as if it had them writes tool-call syntax
// as its answer; off, the request is exactly as it was.
func rcConclusionPrompt(partialOn bool) string {
	noTools := ""
	if partialOn {
		noTools = "You have no tools now, so do not write a tool call. "
	}
	return "Finish the review using only the evidence already present. " + noTools +
		"Do not invent runtime behavior or promote a suspicion into a defect to finish the task. " +
		"State unresolved questions as limitations. Output the human review and a complete " +
		rcReviewDataMarker + " coda with INTENT_MATCH, MERGE_READY, SUMMARY, ISSUES and DECISIONS."
}

// rcConcludeWithModel is rcConcludeFromTranscript on exactly the model given,
// for a finder whose transcript must be concluded by the model that wrote it
// (the second finder, review_commit_ensemble.go). stage labels the call:
// rcStageConclusion for the main finder, <finder>_conclusion for the others.
func rcConcludeWithModel(ctx context.Context, prov provider.Provider, stage, model string, transcript []message.Message, callLog *rcCallLog) (string, string) {
	if len(transcript) == 0 {
		return "", "no_transcript"
	}
	// Preserve the actual evidence. Prefix trimming can remove the changed
	// function while retaining the model's allegation about it. Desktop #418's
	// incorrect shell review went through this fallback.
	// If full evidence cannot fit, leave this review incomplete.
	encoded, err := json.Marshal(transcript)
	if err != nil || len(encoded) > rcEvidenceLimit {
		fmt.Fprintln(os.Stderr, "  conclusion evidence is too large; refusing to discard source material")
		return "", "evidence_too_large"
	}
	msgs := append(append([]message.Message(nil), transcript...), message.Message{
		Role:  message.RoleUser,
		Parts: []message.ContentPart{message.TextContent{Text: rcConclusionPrompt(rcPartialOn())}},
	})
	// The conclusion is a deliberate grace period BEYOND the run, so it gets
	// a FRESH deadline — hanging it off the run's context handed it whatever
	// scraps remained of the 12-minute hard deadline, which after a 9-minute
	// review was not enough for one completion (the PR#90 failure).
	send := func(m []message.Message) (provider.Response, error) {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		return rcSend(rcCostStage(cctx, stage), prov, provider.Request{
			Model:           model,
			System:          rcReviewSystem,
			MaxTokens:       rcTokensFor(2500, rcStageEffort(rcStageConclusion)),
			Messages:        m,
			ReasoningEffort: rcStageEffort(rcStageConclusion),
		}, callLog)
	}
	resp, err := send(msgs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  conclusion call failed: %v\n", err)
		return "", rcFailureCategory(err)
	}
	var out strings.Builder
	for _, p := range resp.Parts {
		if t, ok := p.(message.TextContent); ok {
			out.WriteString(t.Text)
		}
	}
	if text := strings.TrimSpace(out.String()); text != "" {
		return text, ""
	}
	return "", "empty"
}

// rcChangedSymbols extracts top-level declarations the diff ADDS or touches,
// grouped by file, so the reviewer starts knowing the names this change
// introduces. Line-regex over the unified diff — deliberately cheap and
// language-loose (Go keywords + class/function for the frontend); a missed
// symbol costs nothing, the reviewer just discovers it the old way.
func rcChangedSymbols(diff string) string {
	var b strings.Builder
	file := ""
	count := 0
	seen := map[string]bool{}
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "+++ b/") {
			file = strings.TrimPrefix(line, "+++ b/")
			continue
		}
		if file == "" || len(line) < 2 || line[0] != '+' || strings.HasPrefix(line, "+++") {
			continue
		}
		t := strings.TrimSpace(line[1:])
		var name string
		for _, kw := range []string{"func ", "type ", "class ", "function "} {
			if strings.HasPrefix(t, kw) {
				rest := t[len(kw):]
				// Method receivers: skip "(r *T) " to the method name.
				if strings.HasPrefix(rest, "(") {
					if i := strings.Index(rest, ")"); i >= 0 {
						rest = strings.TrimSpace(rest[i+1:])
					}
				}
				name = rest
				for i, c := range name {
					if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
						name = name[:i]
						break
					}
				}
				break
			}
		}
		if name == "" || seen[file+"|"+name] {
			continue
		}
		seen[file+"|"+name] = true
		fmt.Fprintf(&b, "- %s: %s\n", file, name)
		count++
		if count >= 40 {
			b.WriteString("- … (more omitted)\n")
			break
		}
	}
	return b.String()
}

// rcErrIncompleteReview is returned AFTER an incomplete-review finding has
// already been written to stdout. It exists so the exit code still says "this
// review did not finish" while the bundle that says so is deliverable — the
// two halves of a graceful failure.
var rcErrIncompleteReview = errors.New("review did not finish — an incomplete-review finding was emitted; re-run the review")

// rcReviewDataMarker separates the human review (everything before it) from
// the machine coda (INTENT_MATCH / MERGE_READY / SUMMARY / ISSUES) the
// pipeline parses.
const rcReviewDataMarker = "===REVIEW-DATA==="

var rcIntentVerdicts = map[string]finding.Match{
	"verified": finding.MatchVerified,
	"matches":  finding.MatchVerified,
	"partial":  finding.MatchPartial,
	"diverges": finding.MatchDiverges,
}

func rcMachineLine(line string) (key, value string, ok bool) {
	i := strings.Index(line, ":")
	if i < 0 {
		return "", "", false
	}
	key = strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(line[:i]), "#*`")))
	if key == "" {
		return "", "", false
	}
	value = strings.TrimSpace(line[i+1:])
	if opener := rcMarkdownOpener(line); opener != "" {
		value = strings.TrimSpace(strings.TrimPrefix(value, opener))
		value = strings.TrimSpace(strings.TrimSuffix(value, opener))
	}
	return key, value, true
}

func rcMarkdownOpener(line string) string {
	t := strings.TrimSpace(line)
	i := 0
	for i < len(t) && (t[i] == '*' || t[i] == '`') {
		i++
	}
	return t[:i]
}

func rcUnwrapMachineBullet(line string) string {
	t := strings.TrimSpace(line)
	if opener := rcMarkdownOpener(t); opener != "" {
		t = strings.TrimSpace(strings.TrimPrefix(t, opener))
		t = strings.TrimSpace(strings.TrimSuffix(t, opener))
	}
	return t
}

// rcIntentVerdict reads only the first word after INTENT_MATCH. This accepts a
// trailing period or explanation without turning "not verified" into verified.
func rcIntentVerdict(value string) (finding.Match, bool) {
	words := strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
		return !unicode.IsLetter(r)
	})
	if len(words) == 0 {
		return finding.MatchUnknown, false
	}
	m, ok := rcIntentVerdicts[words[0]]
	return m, ok
}

// rcParseReviewOutput splits the reviewer's output into the human review prose
// and the structured fields the finding carries. Tolerant of the legacy shape
// (no marker; FINDINGS:/NOTE: lines inline) so an old model answer still parses.
func rcParseReviewOutput(raw string) (prose string, risks, decisions []string, match finding.Match, readiness finding.Readiness, note string) {
	match = finding.MatchUnknown
	readiness = finding.ReadinessUnknown
	var statedMatch finding.Match
	matchConflict := false
	coda := raw
	if i := strings.Index(raw, rcReviewDataMarker); i >= 0 {
		prose = strings.TrimSpace(raw[:i])
		coda = raw[i+len(rcReviewDataMarker):]
	}
	// section tracks which bulleted list the parser is inside: "issues" (a
	// defect) or "decisions" (a correct change that still needs a human's
	// yes). Empty means neither, so a stray bullet outside a list header is
	// ignored rather than silently filed as a defect.
	section := ""
	var proseEnd int // legacy: prose runs until the first machine line
	sawMachineLine := false
	seenIssuesHeader := false
	supersededBlock := false
	for _, line := range strings.Split(coda, "\n") {
		t := strings.TrimSpace(line)
		key, value, labelled := rcMachineLine(t)
		switch {
		case labelled && (key == "issues" || key == "findings"):
			// The reviewer sometimes quotes an example block before its real
			// closing block. A repeated header supersedes that earlier block as a
			// unit; otherwise quoted risks, verdicts, and notes leak into the
			// finding. Do not reset on the first header, because legacy output may
			// put its verdict before FINDINGS.
			if seenIssuesHeader {
				supersededBlock = true
				risks = nil
				decisions = nil
				statedMatch = ""
				matchConflict = false
				readiness = finding.ReadinessUnknown
				note = ""
			}
			seenIssuesHeader = true
			section = "issues"
			sawMachineLine = true
		case labelled && key == "decisions":
			section = "decisions"
			sawMachineLine = true
		case labelled && key == "earlier":
			// Statuses of the previous review's points (review_commit_status.go),
			// read separately. Never findings: a bullet here must not be
			// filed under the ISSUES or DECISIONS before it.
			section = "earlier"
			sawMachineLine = true
		case labelled && key == "intent_match":
			section = ""
			sawMachineLine = true
			if m, ok := rcIntentVerdict(value); ok {
				if statedMatch != "" && statedMatch != m {
					matchConflict = true
				}
				statedMatch = m
			}
		case labelled && key == "merge_ready":
			section = ""
			sawMachineLine = true
			if r, ok := rcParseReadinessLine(t); ok {
				readiness = r
			}
		case labelled && key == "summary":
			section = ""
			sawMachineLine = true
			note = value
		case labelled && key == "note": // legacy spelling
			section = ""
			sawMachineLine = true
			note = value
		case section != "" && strings.HasPrefix(rcUnwrapMachineBullet(t), "-"):
			// "- (none)" under a header the model was told to omit when
			// empty is an empty list, not a finding (kai-server
			// rc-d93f2dc3595c38e0 shipped one as a verified claim).
			bullet := rcUnwrapMachineBullet(t)
			if item := strings.TrimSpace(strings.TrimPrefix(bullet, "-")); item != "" && !rcIsEmptyListItem(item) {
				switch section {
				case "decisions":
					decisions = append(decisions, item)
				case "issues":
					risks = append(risks, item)
				}
			}
		default:
			if !sawMachineLine {
				proseEnd += len(line) + 1
			}
		}
	}
	if !matchConflict && statedMatch != "" {
		match = statedMatch
	}
	// Legacy shape: no marker — whatever preceded the first machine line is
	// the review prose (may be empty for the old strict-block output). The
	// clamp covers the final line's missing trailing newline.
	if prose == "" && proseEnd > 0 {
		if proseEnd > len(coda) {
			proseEnd = len(coda)
		}
		prose = strings.TrimSpace(coda[:proseEnd])
	}
	// The score, wherever the model actually put it.
	//
	// The coda is where it is ASKED for, and when the model obeys, the
	// loop above already has it. On 2026-09-06 it did not: the review of
	// kai-desktop#244 ended its prose with "**Merge readiness:** small
	// fixes first" and emitted no MERGE_READY line at all. The score was
	// right, the parser saw nothing, the bundle carried no readiness, and
	// the surface built to show it rendered nothing — the score was back
	// to being prose nobody downstream can read, which is the entire
	// failure the field exists to end.
	//
	// A prompt is a request. This is the part that does not depend on the
	// model choosing to comply.
	// Once a repeated findings header supersedes an earlier block, prose before
	// that block is not a safe fallback: it may be the quoted example's prose
	// readiness, which would restore the score we deliberately cleared above.
	if readiness == finding.ReadinessUnknown && !supersededBlock {
		for _, line := range strings.Split(prose, "\n") {
			if r, ok := rcParseReadinessLine(strings.TrimSpace(line)); ok {
				readiness = r
				break
			}
		}
	}
	return prose, risks, decisions, match, readiness, note
}

// rcReadinessLabels maps the canonical phrase for each score back to the
// score, for a model that answered in words instead of the digit. The
// phrases are finding.Readiness.Label()'s, which is what the prompt shows
// the model, so this recognizes the vocabulary the reviewer was taught.
//
// Longest first: "ready to merge" is a suffix of nothing here, but "needs
// work" and "do not merge" both appear inside longer sentences, and an
// anchored longest-match keeps "your call, then merge" from reading as a
// merge.
var rcReadinessLabels = []struct {
	phrase string
	score  finding.Readiness
}{
	{"your call, then merge", finding.ReadinessDecideThenMerge},
	{"your call then merge", finding.ReadinessDecideThenMerge},
	{"small fixes first", finding.ReadinessSmallFixes},
	{"ready to merge", finding.ReadinessMerge},
	{"do not merge", finding.ReadinessBlocked},
	{"needs work", finding.ReadinessNeedsWork},
}

// rcReadinessKeys are the ways a line can announce the score, in the
// canonical form rcReadinessKey produces (letters only). Only a LABELLED
// line counts: the reviewer says "ready to merge" in ordinary prose all
// the time, and reading that as a 5 would invent a verdict nobody gave —
// the same mistake as dropping one, pointed the other way.
var rcReadinessKeys = map[string]bool{
	"mergeready":     true, // the machine coda: MERGE_READY
	"mergereadiness": true, // what the model writes in prose
	"readiness":      true,
}

// rcReadinessKey reduces a line's key to letters, so MERGE_READY,
// "**Merge readiness**", "### Merge-readiness" and "merge ready" all
// land on the same string. Underscores, spaces, hyphens and markdown are
// decoration around the word; only the letters carry the meaning.
func rcReadinessKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// rcParseReadinessLine reads a score off one line, in either the machine
// form ("MERGE_READY: 3") or the prose form the model actually writes
// ("**Merge readiness:** small fixes first — ..."). Reports whether it
// found one.
//
// An unparseable or out-of-range value yields nothing rather than a guess
// at an end of the scale: "the reviewer did not say" and "do not merge"
// are different claims, and a missing score must never render as the
// harsher one.
func rcParseReadinessLine(line string) (finding.Readiness, bool) {
	i := strings.Index(line, ":")
	if i < 0 {
		return finding.ReadinessUnknown, false
	}
	if !rcReadinessKeys[rcReadinessKey(line[:i])] {
		return finding.ReadinessUnknown, false
	}
	// Markdown is decoration around the value, never part of it.
	value := strings.TrimSpace(strings.NewReplacer("*", "", "`", "", "#", "").Replace(line[i+1:]))
	if value == "" {
		return finding.ReadinessUnknown, false
	}
	// The digit, when the model gave one. First field only: anything
	// after it ("4 — pending your call") is commentary.
	if f := strings.Fields(value); len(f) > 0 {
		if n, err := strconv.Atoi(strings.TrimRight(f[0], ".:,")); err == nil {
			if r := finding.Readiness(n); r.Valid() {
				return r, true
			}
			return finding.ReadinessUnknown, false
		}
	}
	// Otherwise the words, anchored at the start so a label named later
	// in a sentence about something else cannot win.
	lower := strings.ToLower(value)
	for _, l := range rcReadinessLabels {
		if strings.HasPrefix(lower, l.phrase) {
			return l.score, true
		}
	}
	return finding.ReadinessUnknown, false
}

func rcCommitMeta(ref string) (hash, subject, body string, err error) {
	h, e := exec.Command("git", "rev-parse", ref).Output()
	if e != nil {
		return "", "", "", fmt.Errorf("resolve commit %q: %w", ref, e)
	}
	hash = strings.TrimSpace(string(h))
	s, _ := exec.Command("git", "log", "-1", "--format=%s", hash).Output()
	b, _ := exec.Command("git", "log", "-1", "--format=%b", hash).Output()
	return hash, strings.TrimSpace(string(s)), strings.TrimSpace(string(b)), nil
}

// raw is git's whole diff, so the new-host check still sees omitted and cut-off files.
// size is both diffs' sizes for the run report, and the changed files when any
// of them was cut or shortened; its RankBytes is left 0.
func rcCommitDiff(base, ref string, maxBytes int) (diff, raw string, size rcRunDiff) {
	var out []byte
	var err error
	if strings.TrimSpace(base) != "" {
		out, err = exec.Command("git", "--no-pager", "diff", "--no-color", base+"..."+ref).Output()
	} else {
		out, err = exec.Command("git", "--no-pager", "show", "--no-color", "--format=", ref).Output()
	}
	if err != nil || len(out) == 0 {
		return "", "", rcRunDiff{}
	}
	return rcSplitCommitDiff(string(out), maxBytes)
}

func rcSplitCommitDiff(out string, maxBytes int) (diff, raw string, size rcRunDiff) {
	// Before the cut, so a lockfile cannot push code past maxBytes.
	d, sections := rcRenderReviewDiff(out)
	size = rcRunDiff{RawBytes: len(out), Bytes: len(d), FindersBytes: min(len(d), maxBytes)}
	if len(d) > maxBytes || rcAnyReduced(sections) {
		size.FindersFiles = rcFinderFiles(sections, size.FindersBytes)
	}
	if len(d) > maxBytes {
		return d[:maxBytes] + "\n... (diff truncated)\n", out, size
	}
	return d, out, size
}

func rcCommitDiffStat(base, ref string) (added, removed int, files []finding.DiffFile) {
	var out []byte
	var err error
	if strings.TrimSpace(base) != "" {
		out, err = exec.Command("git", "--no-pager", "diff", "--numstat", base+"..."+ref).Output()
	} else {
		out, err = exec.Command("git", "--no-pager", "show", "--numstat", "--format=", ref).Output()
	}
	if err != nil {
		return 0, 0, nil
	}
	// Also capture the actual unified diff hunks per file so the findings inbox
	// Code tab renders real added/removed lines, not just counts. numstat alone
	// gave us Added/Removed but left DiffFile.Patch empty (blank Code tab).
	patches := rcCommitPatches(base, ref)
	patchBytes := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		a, _ := strconv.Atoi(fields[0])
		r, _ := strconv.Atoi(fields[1])
		added += a
		removed += r
		path := fields[2]
		patch := rcBudgetPatch(patches[path], rcPatchTotalBudget-patchBytes)
		patchBytes += len(patch)
		files = append(files, finding.DiffFile{Path: path, Action: "modified", Added: a, Removed: r, Patch: patch})
	}
	return added, removed, files
}

// The bundle's per-file patches feed one thing, the finding page's Code tab,
// and they are most of the bundle on a large change: FalkorDB#3172 (691 new
// Lean files, +139,644 lines) wrote 7.4 MB of patches into a 7.7 MB bundle,
// the control plane refused it past its body limit, and the finished review
// was lost. Each patch is held to rcPatchFileBudget and the bundle's to
// rcPatchTotalBudget; kai-server applies the same budget on ingest
// (finding_patch_budget.go) and the two are kept equal.
const (
	rcPatchFileBudget  = 64 << 10
	rcPatchTotalBudget = 1 << 20
	// The notes start with "\" so the Code tab renders them as diff meta
	// lines, like "\ No newline at end of file".
	rcPatchCutNote     = "\\ Patch cut here by Kai: the rest of this file's change is in the pull request."
	rcPatchOmittedNote = "\\ Patch not kept by Kai: this change is too large to store every file's diff."
)

// rcBudgetPatch is one file's patch within its own budget and what remains of
// the bundle's: whole if it fits, else cut at the last line boundary that does
// and ended with a note, or only the note when there is no room.
func rcBudgetPatch(patch string, remaining int) string {
	limit := rcPatchFileBudget
	if remaining < limit {
		limit = remaining
	}
	if len(patch) <= limit {
		return patch
	}
	room := limit - len(rcPatchCutNote) - 1
	if room <= 0 {
		return rcPatchOmittedNote
	}
	head := patch[:room]
	nl := strings.LastIndexByte(head, '\n')
	if nl <= 0 {
		return rcPatchOmittedNote
	}
	return head[:nl+1] + rcPatchCutNote
}

// rcCommitPatches returns the unified-diff hunks for each changed file over the
// same base...ref range rcCommitDiffStat counts, keyed by (b-side) path. File
// headers (diff --git, index, ---/+++, mode/rename lines) are stripped; hunk
// headers (@@) and the +/-/context body are kept so the inbox can colorize them.
func rcCommitPatches(base, ref string) map[string]string {
	var out []byte
	var err error
	if strings.TrimSpace(base) != "" {
		out, err = exec.Command("git", "--no-pager", "diff", base+"..."+ref).Output()
	} else {
		out, err = exec.Command("git", "--no-pager", "show", "--format=", ref).Output()
	}
	if err != nil {
		return nil
	}
	patches := map[string]string{}
	var curPath string
	var buf strings.Builder
	flush := func() {
		if curPath != "" {
			patches[curPath] = strings.TrimRight(buf.String(), "\n")
		}
		buf.Reset()
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			f := strings.Fields(line)
			curPath = ""
			if len(f) >= 4 {
				curPath = strings.TrimPrefix(f[len(f)-1], "b/")
			}
			continue
		}
		if curPath == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "index "),
			strings.HasPrefix(line, "--- "),
			strings.HasPrefix(line, "+++ "),
			strings.HasPrefix(line, "new file mode "),
			strings.HasPrefix(line, "deleted file mode "),
			strings.HasPrefix(line, "old mode "),
			strings.HasPrefix(line, "new mode "),
			strings.HasPrefix(line, "similarity index "),
			strings.HasPrefix(line, "rename "),
			strings.HasPrefix(line, "Binary files "):
			continue
		}
		buf.WriteString(line)
		buf.WriteString("\n")
	}
	flush()
	return patches
}

func rcCommitAuthor(hash string) string {
	out, _ := exec.Command("git", "log", "-1", "--format=%an", hash).Output()
	return strings.TrimSpace(string(out))
}

func rcParentHash(hash string) string {
	out, err := exec.Command("git", "rev-parse", hash+"^").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func rcFindingID(hash string) string {
	if len(hash) >= 16 {
		return "rc-" + hash[:16]
	}
	return "rc-" + hash
}

func rcShort(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

func rcOneLine(s string, n int) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\t", " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
