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
		test := rcGateTest(a, repo, ranged, corroborate, rcGatePassMain)
		a.record.Gate = test
		switch test.Rule {
		case rcGateRuleDistance:
			outside++
		case rcGateRuleSingleVote:
			single++
		default:
			kept++
			continue
		}
		a.keptReason = a.Reason
		a.Status, a.Reason = rcStatusRefuted, rcSelectionSkipPrefix+test.why()
	}
	if first < 0 {
		return
	}
	fallback := kept == 0
	if fallback {
		res.Allegations[first].Status, res.Allegations[first].Reason = rcStatusSupported, firstReason
		res.Allegations[first].record.Gate.Fallback = true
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

// The rules the gate decides by, as its test names them.
const (
	rcGateRuleNone       = "none"        // it passes
	rcGateRuleDistance   = "distance"    // no cited line near the change
	rcGateRuleSingleVote = "single_vote" // raised by one proposal only
)

// The passes of the gate that test an allegation.
const (
	rcGatePassMain       = "gate"        // a published allegation
	rcGatePassRefill     = "refill"      // one the cap cut, for a freed slot
	rcGatePassVoteBypass = "vote_bypass" // one the cap cut, raised 3+ times
)

// rcGateRecord is the gate's test of one allegation: the rule that decided,
// what the distance rule measured, and what the pass did with it. It is the
// gate's decision, and the stage record keeps it (review_commit_trace.go).
type rcGateRecord struct {
	// Pass is the pass that tested it; for an allegation both the refill and
	// the vote bypass tested, the later.
	Pass string `json:"pass"`
	// Rule is the first rule that withholds it, or none.
	Rule string `json:"rule"`
	// Path and Line are the cited location nearest the change, NearestChanged
	// the changed line nearest it, and Distance the lines between (0 on a
	// changed line). NearestChanged and Distance are absent when no cited
	// location is in a file with known changed lines.
	Path           string `json:"path,omitempty"`
	Line           int    `json:"line,omitempty"`
	NearestChanged int    `json:"nearestChanged,omitempty"`
	Distance       *int   `json:"distance,omitempty"`
	Votes          int    `json:"votes"`
	// Which rules applied: distance when the change's lines were known,
	// single vote when both sweeps read the diff and the selection ran.
	DistanceRule   bool `json:"distanceRule"`
	SingleVoteRule bool `json:"singleVoteRule"`
	// Fallback: the gate withheld every published allegation and kept this
	// one, the selection's first, anyway. Restored: the refill or the vote
	// bypass published it again.
	Fallback bool `json:"fallback,omitempty"`
	Restored bool `json:"restored,omitempty"`
}

// rcGateTest is pass's test of allegation: which rule, if any, withholds
// it. A location is near the change within rcPublishRadius lines of a
// changed line; an issue that cites no location is near.
func rcGateTest(allegation *rcAllegationResult, repo *rcRepo, ranged, corroborate bool, pass string) *rcGateRecord {
	test := &rcGateRecord{Pass: pass, Rule: rcGateRuleNone, Votes: allegation.Votes, DistanceRule: ranged, SingleVoteRule: corroborate}
	nearest, cited := rcNearestChange(allegation.Issue, repo)
	if cited {
		test.Path, test.Line = nearest.path, nearest.line
	}
	if nearest.known {
		distance := nearest.distance
		test.NearestChanged, test.Distance = nearest.changed, &distance
	}
	near := !cited || (nearest.known && nearest.distance <= rcPublishRadius)
	switch {
	case ranged && !near:
		test.Rule = rcGateRuleDistance
	case corroborate && allegation.Votes < 2:
		test.Rule = rcGateRuleSingleVote
	}
	return test
}

// why is the gate's reason for withholding, or "" when the test passed.
func (g *rcGateRecord) why() string {
	switch g.Rule {
	case rcGateRuleDistance:
		return fmt.Sprintf("outside the change: no cited line is within %d lines of a changed line", rcPublishRadius)
	case rcGateRuleSingleVote:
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
		test := rcGateTest(a, repo, ranged, corroborate, rcGatePassRefill)
		test.Restored = test.Rule == rcGateRuleNone
		a.record.Gate = test
		if !test.Restored {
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
		test := rcGateTest(a, repo, ranged, corroborate, rcGatePassVoteBypass)
		test.Restored = test.Rule == rcGateRuleNone
		a.record.Gate = test
		if !test.Restored {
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
	members := map[int][]int{}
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
		members[r] = append(members[r], a.ID)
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
		a.record.voteGroup = members[r]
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

// rcChangeDistance is how far a cited location is from the change.
type rcChangeDistance struct {
	path string
	line int
	// known: the location's file has changed lines. changed is then the
	// changed line nearest it, and distance the lines between.
	known             bool
	changed, distance int
}

// rcNearestChange is the location an issue cites (its lead and its
// "(also: …)" list) nearest a changed line; the first cited when none is in
// a changed file. cited is false when the issue cites no location.
func rcNearestChange(issue string, repo *rcRepo) (nearest rcChangeDistance, cited bool) {
	locs := rcIssueLocations(issue)
	if len(locs) == 0 {
		return rcChangeDistance{}, false
	}
	nearest = rcChangeDistance{path: locs[0].path, line: locs[0].line}
	if repo == nil {
		return nearest, true
	}
	for _, loc := range locs {
		for _, changedRange := range repo.changed[repo.changedPath(loc.path)] {
			changed, distance := loc.line, 0
			switch {
			case loc.line < changedRange[0]:
				changed, distance = changedRange[0], changedRange[0]-loc.line
			case loc.line > changedRange[1]:
				changed, distance = changedRange[1], loc.line-changedRange[1]
			}
			if !nearest.known || distance < nearest.distance {
				nearest = rcChangeDistance{path: loc.path, line: loc.line, known: true, changed: changed, distance: distance}
			}
		}
	}
	return nearest, true
}
