package main

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// The publish gate: a defect the check confirmed and the selection chose is
// published only when it sits in the change and, when enough proposers ran,
// when more than one finder raised it.
//
// Benchmark run 43 (2026-10-23): a published finding that no other proposal
// repeated matched the answer key 15% of the time, below the ~25% at which
// one more comment pays for itself; raised two or more times, 45–80%. A
// finding whose every cited line sat more than 3 lines from the change hit
// 12%. KAI_REVIEW_PUBLISH_GATE=0 turns the gate off.
//
// A defect's votes are one point for each finder that raised it — the main
// finder, the second finder, the two sweeps and the specialists — over its
// vote group (rcCountVotes). They used to be the allegations the check's
// duplicates and the selection's repeats link together, which counts only
// the repeats that reach the check as bullets of their own. Since finders
// quote the line they mean (review_commit_locate.go), repeats land on the
// same line and the merges fold them before the check, so that count fell
// and fewer defects passed. The finder ledger (review_commit_finders.go)
// follows every merge, so a repeat a merge folded still counts.
// KAI_REVIEW_FINDER_VOTES=0 counts linked allegations again.

// rcPublishRadius is how close to a changed line a published finding must be.
const rcPublishRadius = 3

// rcDuplicateOfRe reads the check's fold of a repeat ("Duplicate of issue N").
var rcDuplicateOfRe = regexp.MustCompile(`^Duplicate of issue \[?(\d+)`)

// rcRepeatOfRe reads the selection step's fold of a repeat, after its prefix
// ("repeat of N", "covered by N").
var rcRepeatOfRe = regexp.MustCompile(`(?i)^(?:repeat of|covered by)\s*\[?(\d+)`)

// rcPublishGate withholds published allegations that cite no line near the
// change and, when corroborate is set, those with fewer than two votes. A
// withheld one keeps its record with the selection step's prefix, so it reads
// as "not published", not as refuted. A review that had a published defect
// keeps at least one: the selection's first.
func rcPublishGate(res *rcChallengeResult, repo *rcRepo, corroborate bool) {
	if res == nil || os.Getenv("KAI_REVIEW_PUBLISH_GATE") == "0" {
		return
	}
	rcCountVotes(res)
	ranged := repo != nil && len(repo.changed) > 0
	first, firstReason := -1, ""
	total, kept, single, outside, distinct := 0, 0, 0, 0, 0
	voted, linked := 0, 0
	for i := range res.Allegations {
		a := &res.Allegations[i]
		if a.Status != rcStatusSupported {
			continue
		}
		total++
		if len(a.Proposers) >= 2 {
			distinct++
		}
		if a.Votes >= 2 {
			voted++
		}
		if a.VoteGroup >= 2 {
			linked++
		}
		if first < 0 {
			first, firstReason = i, a.Reason
		}
		why := rcGateWhy(a, repo, ranged, corroborate)
		switch {
		case strings.HasPrefix(why, "outside"):
			outside++
		case why != "":
			single++
		default:
			kept++
			continue
		}
		a.keptReason = a.Reason
		a.Status, a.Reason = rcStatusRefuted, rcSelectionSkipPrefix+why
	}
	if first < 0 {
		return
	}
	fallback := kept == 0
	if fallback {
		res.Allegations[first].Status, res.Allegations[first].Reason = rcStatusSupported, firstReason
		kept = 1
	}
	refilled := 0
	if rcRefillOn() && !fallback {
		refilled = rcRefillFromCap(res, repo, ranged, corroborate, outside+single)
		kept += refilled
	}
	bypassed := 0
	if rcVoteBypassOn() {
		bypassed = rcVoteBypassCap(res, repo, ranged, corroborate)
		kept += bypassed
	}
	if (outside+single > 0 || bypassed > 0) && res.match != "" {
		rcFinalize(res)
	}
	fmt.Fprintf(os.Stderr, "  publish gate: kept %d of %d (single-proposal %d, outside change %d, fallback %v; corroboration %v; distinct finders >=2: %d of %d)\n",
		kept, total, single, outside, fallback, corroborate, distinct, total)
	fmt.Fprintf(os.Stderr, "  votes: %s — 2+ for %d of %d (by linked allegations: %d)\n", rcVoteCountName(), voted, total, linked)
	if refilled > 0 {
		fmt.Fprintf(os.Stderr, "  refill: %d defect(s) the cap had left out took the slots the gate freed\n", refilled)
	}
	if bypassed > 0 {
		fmt.Fprintf(os.Stderr, "  vote bypass: %d defect(s) with 3+ votes the cap had left out\n", bypassed)
	}
}

// rcGateWhy is the gate's reason for withholding a published allegation, or
// "" when it passes.
func rcGateWhy(a *rcAllegationResult, repo *rcRepo, ranged, corroborate bool) string {
	switch {
	case ranged && !rcNearChange(a.Issue, repo):
		return fmt.Sprintf("outside the change: no cited line is within %d lines of a changed line", rcPublishRadius)
	case corroborate && a.Votes < 2:
		if rcFinderVotesOn() {
			return "raised by one finder only"
		}
		return "raised by one proposal only"
	}
	return ""
}

// rcRefillOn reports whether the refill is on. It follows the review depth
// the server chose (KAI_REVIEW_TIER): on for standard, deep and auto (auto
// runs Standard for a change rated S or M and Deep for the rest, so it only
// ever lands on a depth that has the refill), off for light and for every
// other value, including unset (free, baseline, or a repo running its own
// workflow). KAI_REVIEW_REFILL=0 turns it off in every depth and
// KAI_REVIEW_REFILL=1 forces it on.
func rcRefillOn() bool {
	switch strings.TrimSpace(os.Getenv("KAI_REVIEW_REFILL")) {
	case "0":
		return false
	case "1":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KAI_REVIEW_TIER"))) {
	case "standard", "deep", "auto":
		return true
	}
	return false
}

// rcRefillFromCap gives the slots the gate freed back to the allegations the
// cap left out. The cap runs before the gate, so a defect it cut never came
// back when the gate then withheld one of the published ones; here the cut
// ones, in the selection's order, take the freed slots when they pass the same
// gate. Returns how many were brought back.
func rcRefillFromCap(res *rcChallengeResult, repo *rcRepo, ranged, corroborate bool, slots int) int {
	var cut []int
	for i, a := range res.Allegations {
		if a.Status == rcStatusRefuted && strings.HasPrefix(a.Reason, rcSelectionSkipPrefix+"outside the ") &&
			strings.Contains(a.Reason, "most important") && a.rankPos > 0 {
			cut = append(cut, i)
		}
	}
	sort.SliceStable(cut, func(x, y int) bool { return res.Allegations[cut[x]].rankPos < res.Allegations[cut[y]].rankPos })
	back := 0
	for _, i := range cut {
		if back == slots {
			break
		}
		a := &res.Allegations[i]
		if rcGateWhy(a, repo, ranged, corroborate) != "" {
			continue
		}
		a.Status, a.Reason = rcStatusSupported, a.keptReason
		back++
	}
	return back
}

// rcVoteBypassMinVotes is how many votes (rcCountVotes) a defect needs to get
// past the cap.
const rcVoteBypassMinVotes = 3

// rcVoteBypassOn reports whether the vote bypass is on. Same switches as the
// refill: on for standard, deep and auto (KAI_REVIEW_TIER), off for light and
// for every other value including unset. KAI_REVIEW_VOTE_BYPASS=0 turns it off
// in every depth and =1 forces it on. Light is off because no Light run was
// part of the evidence.
func rcVoteBypassOn() bool {
	switch strings.TrimSpace(os.Getenv("KAI_REVIEW_VOTE_BYPASS")) {
	case "0":
		return false
	case "1":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KAI_REVIEW_TIER"))) {
	case "standard", "deep", "auto":
		return true
	}
	return false
}

// rcVoteBypassCap publishes every defect the cap cut that has three or more
// votes and passes the same gate, with no slot limit. It runs after the
// refill, so it takes what the cut set has left. Benchmark runs 51, Gate A and
// 59, when votes counted linked allegations: such defects matched a missed
// golden 54-75% of the time (break-even ~27%) and never cost one. Returns how
// many it restored.
func rcVoteBypassCap(res *rcChallengeResult, repo *rcRepo, ranged, corroborate bool) int {
	back := 0
	for i := range res.Allegations {
		a := &res.Allegations[i]
		if a.Status != rcStatusRefuted || !strings.HasPrefix(a.Reason, rcSelectionSkipPrefix+"outside the ") ||
			!strings.Contains(a.Reason, "most important") || a.Votes < rcVoteBypassMinVotes {
			continue
		}
		if rcGateWhy(a, repo, ranged, corroborate) != "" {
			continue
		}
		a.Status, a.Reason = rcStatusSupported, a.keptReason
		a.VoteBypass = true
		back++
	}
	return back
}

// rcFinderVotesOn reports whether votes count finders (the default) rather
// than linked allegations. KAI_REVIEW_FINDER_VOTES=0 turns it off.
func rcFinderVotesOn() bool {
	return strings.TrimSpace(os.Getenv("KAI_REVIEW_FINDER_VOTES")) != "0"
}

// rcVoteCountName names what votes count, for the log.
func rcVoteCountName() string {
	if rcFinderVotesOn() {
		return "one per finder"
	}
	return "one per linked allegation"
}

// rcCountVotes sets each allegation's Votes, the score the gate decides on.
// The check's duplicates and the selection's repeats link allegations into
// vote groups. A group scores one point for each distinct finder behind it
// (Voters: the four finders and the specialists, from the ledger in
// review_commit_finders.go, which follows the merges), so a finder that
// raised the defect twice scores once. A group no finder is known for scores
// its allegations (VoteGroup), as every group did before; so does every
// group with KAI_REVIEW_FINDER_VOTES=0.
//
// It also widens each allegation's Proposers to every finder behind its
// group, and sets OriginStage from the stages behind the group.
func rcCountVotes(res *rcChallengeResult) {
	byID := map[int]int{}
	parent := make([]int, len(res.Allegations))
	for i, a := range res.Allegations {
		byID[a.ID], parent[i] = i, i
	}
	find := func(i int) int {
		for parent[i] != i {
			i = parent[i]
		}
		return i
	}
	link := func(i, id int) {
		if j, ok := byID[id]; ok && id != 0 {
			parent[find(i)] = find(j)
		}
	}
	for i, a := range res.Allegations {
		link(i, a.DuplicateOf)
		if why, ok := strings.CutPrefix(a.Reason, rcSelectionSkipPrefix); ok {
			if m := rcRepeatOfRe.FindStringSubmatch(why); m != nil {
				id, _ := strconv.Atoi(m[1])
				link(i, id)
			}
		}
	}
	size := map[int]int{}
	finders := map[int]map[string]bool{}
	stages := map[int]map[string]bool{}
	voters := map[int]map[string]bool{}
	add := func(m map[int]map[string]bool, r int, names ...string) {
		for _, n := range names {
			if n == rcFinderUnknown {
				continue
			}
			if m[r] == nil {
				m[r] = map[string]bool{}
			}
			m[r][n] = true
		}
	}
	for i, a := range res.Allegations {
		r := find(i)
		size[r]++
		add(finders, r, a.Proposers...)
		add(stages, r, a.stages...)
		add(voters, r, rcOwnVoters(a)...)
	}
	perFinder := rcFinderVotesOn()
	for i := range res.Allegations {
		r := find(i)
		a := &res.Allegations[i]
		a.VoteGroup = size[r]
		a.Voters = rcOriginSorted(voters[r])
		a.Votes = size[r]
		if perFinder && len(a.Voters) > 0 {
			a.Votes = len(a.Voters)
		}
		a.Proposers = rcSortedFinders(finders[r])
		a.stages = rcOriginSorted(stages[r])
		a.OriginStage = ""
		if len(a.stages) > 0 {
			a.OriginStage = a.stages[0]
		}
	}
}

// rcOwnVoters is every finder and specialist known to have raised a's own
// bullet: its stages and Proposers as rcRecordProposers set them, and, on a
// saved record a replay reads (review_replay.go), the Voters and OriginStage
// it was saved with.
func rcOwnVoters(a rcAllegationResult) []string {
	own := append(append([]string(nil), a.stages...), a.Proposers...)
	own = append(own, a.Voters...)
	if a.OriginStage != "" {
		own = append(own, a.OriginStage)
	}
	return own
}

// rcNearChange reports whether any location an issue cites is within
// rcPublishRadius lines of a changed line. An issue with no location is kept.
func rcNearChange(issue string, repo *rcRepo) bool {
	locs := rcIssueLocations(issue)
	if len(locs) == 0 {
		return true
	}
	for _, l := range locs {
		if _, ok := repo.changedNear(l.path, l.line, rcPublishRadius); ok {
			return true
		}
	}
	return false
}
