package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// votesFixture is a review whose finders are known: each defect sits on its
// own line in the change (a.go:10-12), so no two bullets share a location.
//
//	1      main, and the sweep's repeat a merge folded into it
//	2, 3   main twice: the check folded 3 into 2
//	4      the sweep, and a specialist's repeat
//	5, 6   no finder known for either: the check folded 6 into 5
//	7, 8   main, and an allegation no finder is known for, folded into 7
//	9      the second finder alone
func votesFixture() (*rcChallengeResult, *rcFinderLedger) {
	res := &rcChallengeResult{Allegations: []rcAllegationResult{
		{ID: 1, Issue: "a.go:7 — defect one", Status: rcStatusSupported},
		{ID: 2, Issue: "a.go:8 — defect two", Status: rcStatusSupported},
		{ID: 3, Issue: "a.go:9 — defect two, again", Status: rcStatusRefuted, Reason: "Duplicate of issue 2", DuplicateOf: 2},
		{ID: 4, Issue: "a.go:10 — defect four", Status: rcStatusSupported},
		{ID: 5, Issue: "a.go:11 — defect five", Status: rcStatusSupported},
		{ID: 6, Issue: "a.go:12 — defect five, again", Status: rcStatusRefuted, Reason: "Duplicate of issue 5", DuplicateOf: 5},
		{ID: 7, Issue: "a.go:13 — defect seven", Status: rcStatusSupported},
		{ID: 8, Issue: "a.go:14 — defect seven, again", Status: rcStatusRefuted, Reason: "Duplicate of issue 7", DuplicateOf: 7},
		{ID: 9, Issue: "a.go:15 — defect nine", Status: rcStatusSupported},
	}}
	l := newRcFinderLedger()
	l.add("a.go:7 — defect one", rcFinderMain)
	l.merged([]string{"a.go:7 — defect one, as the sweep put it"}, []string{"a.go:7 — defect one"}, nil, rcFinderSweep)
	l.add("a.go:8 — defect two", rcFinderMain)
	l.add("a.go:9 — defect two, again", rcFinderMain)
	l.add("a.go:10 — defect four", rcFinderSweep)
	l.specialists().merged([]string{"a.go:10 — defect four | trigger: x | evidence: a.go:10"}, []string{"a.go:10 — defect four"},
		map[string][]string{rcFinderKeyOnly("a.go:10 — defect four | trigger: x | evidence: a.go:10"): {rcStageSpecLogic}}, rcFinderUnknown)
	l.add("a.go:13 — defect seven", rcFinderMain)
	l.add("a.go:15 — defect nine", rcFinderSecond)
	return res, l
}

func votesOf(res *rcChallengeResult) (votes map[int]int, status map[int]string) {
	votes, status = map[int]int{}, map[int]string{}
	for _, a := range res.Allegations {
		votes[a.ID], status[a.ID] = a.Votes, a.Status
	}
	return
}

// A defect scores one vote for each finder behind it, specialists included,
// however many of its bullets reached the check: a repeat a merge folded
// still counts, and a finder that raised it twice counts once. A defect no
// finder is known for scores its allegations, as every defect did before; an
// allegation no finder is known for adds nothing to one whose finders are.
func TestPublishGateCountsOneVotePerFinder(t *testing.T) {
	t.Setenv("KAI_REVIEW_TIER", "")
	t.Setenv("KAI_REVIEW_FINDER_VOTES", "")
	res, l := votesFixture()
	rcRecordProposers(res, l)
	rcPublishGate(res, gateRepo(), true)
	votes, status := votesOf(res)
	wantVotes := map[int]int{1: 2, 2: 1, 3: 1, 4: 2, 5: 2, 6: 2, 7: 1, 8: 1, 9: 1}
	if !reflect.DeepEqual(votes, wantVotes) {
		t.Errorf("votes = %v, want %v", votes, wantVotes)
	}
	for id, want := range map[int]string{1: rcStatusSupported, 2: rcStatusRefuted, 4: rcStatusSupported, 5: rcStatusSupported, 7: rcStatusRefuted, 9: rcStatusRefuted} {
		if status[id] != want {
			t.Errorf("allegation %d is %s, want %s", id, status[id], want)
		}
	}
	for _, a := range res.Allegations {
		switch a.ID {
		case 1:
			if !reflect.DeepEqual(a.Voters, []string{rcFinderMain, rcFinderSweep}) || a.VoteGroup != 1 {
				t.Errorf("1: voters %q, group %d; want main and sweep, a group of 1", a.Voters, a.VoteGroup)
			}
		case 2:
			if a.Reason != rcSelectionSkipPrefix+"raised by one finder only" {
				t.Errorf("2 withheld with %q", a.Reason)
			}
			if !reflect.DeepEqual(a.Voters, []string{rcFinderMain}) || a.VoteGroup != 2 {
				t.Errorf("2: voters %q, group %d; want main, a group of 2", a.Voters, a.VoteGroup)
			}
		case 4:
			if !reflect.DeepEqual(a.Voters, []string{rcStageSpecLogic, rcFinderSweep}) {
				t.Errorf("4: voters %q, want spec_logic and sweep", a.Voters)
			}
			if !reflect.DeepEqual(a.Proposers, []string{rcFinderSweep}) {
				t.Errorf("4: proposers %q, want the sweep alone: specialists are voters, not proposers", a.Proposers)
			}
		case 5:
			if a.Voters != nil || a.VoteGroup != 2 {
				t.Errorf("5: voters %q, group %d; want none known, a group of 2", a.Voters, a.VoteGroup)
			}
		case 7:
			if !reflect.DeepEqual(a.Voters, []string{rcFinderMain}) || a.VoteGroup != 2 {
				t.Errorf("7: voters %q, group %d; want main, a group of 2", a.Voters, a.VoteGroup)
			}
		}
	}
}

// KAI_REVIEW_FINDER_VOTES=0 counts linked allegations, as the gate did
// before; the finders are still recorded.
func TestPublishGateFinderVotesSwitchOff(t *testing.T) {
	t.Setenv("KAI_REVIEW_TIER", "")
	t.Setenv("KAI_REVIEW_FINDER_VOTES", "0")
	res, l := votesFixture()
	rcRecordProposers(res, l)
	rcPublishGate(res, gateRepo(), true)
	votes, status := votesOf(res)
	wantVotes := map[int]int{1: 1, 2: 2, 3: 2, 4: 1, 5: 2, 6: 2, 7: 2, 8: 2, 9: 1}
	if !reflect.DeepEqual(votes, wantVotes) {
		t.Errorf("votes = %v, want %v", votes, wantVotes)
	}
	for id, want := range map[int]string{1: rcStatusRefuted, 2: rcStatusSupported, 4: rcStatusRefuted, 5: rcStatusSupported, 7: rcStatusSupported, 9: rcStatusRefuted} {
		if status[id] != want {
			t.Errorf("allegation %d is %s, want %s", id, status[id], want)
		}
	}
	if a := res.Allegations[0]; a.Reason != rcSelectionSkipPrefix+"raised by one proposal only" || !reflect.DeepEqual(a.Voters, []string{rcFinderMain, rcFinderSweep}) {
		t.Errorf("1 = %+v, want withheld as one proposal, with its two finders recorded", a)
	}
}

// The vote bypass reads the same votes: a defect the cap cut that three
// finders raised is published though only one bullet of it reached the check.
func TestVoteBypassCountsFinders(t *testing.T) {
	for _, tc := range []struct {
		switchVal string
		want      []int
	}{{"", []int{1, 2}}, {"0", []int{1}}} {
		t.Setenv("KAI_REVIEW_TIER", "standard")
		t.Setenv("KAI_REVIEW_FINDER_VOTES", tc.switchVal)
		res, repo := bypassFixture(1, []int{1, 2}, map[int]int{2: 1}, []int{1, 2}, "a.go")
		l := newRcFinderLedger()
		l.add("a.go:200 — defect 2", rcFinderMain, rcFinderSecond, rcFinderSweep)
		rcRecordProposers(res, l)
		rcPublishGate(res, repo, true)
		ids, by := bypassPublished(res)
		if !reflect.DeepEqual(ids, tc.want) {
			t.Errorf("KAI_REVIEW_FINDER_VOTES=%q: published %v (bypassed %v), want %v", tc.switchVal, ids, by, tc.want)
		}
	}
}

// A replay reads the votes back from the saved record: the voters it was
// saved with, or on a record from before them, its proposers and its origin.
func TestReplayCountsSavedVoters(t *testing.T) {
	t.Setenv("KAI_REVIEW_FINDER_VOTES", "")
	res, l := votesFixture()
	rcRecordProposers(res, l)
	rcCountVotes(res)
	b, err := json.Marshal(res.Allegations)
	if err != nil {
		t.Fatal(err)
	}
	var saved []rcAllegationResult
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	again := &rcChallengeResult{Allegations: saved}
	rcReplayRestore(again)
	rcCountVotes(again)
	for i, a := range again.Allegations {
		o := res.Allegations[i]
		if a.Votes != o.Votes || !reflect.DeepEqual(a.Voters, o.Voters) || a.VoteGroup != o.VoteGroup {
			t.Errorf("replayed %d: votes %d %q group %d, saved run had %d %q group %d", a.ID, a.Votes, a.Voters, a.VoteGroup, o.Votes, o.Voters, o.VoteGroup)
		}
	}

	var old []rcAllegationResult
	if err := json.Unmarshal([]byte(`[
		{"id": 1, "issue": "a.go:7 — x", "status": "supported", "votes": 1, "proposers": ["sweep"], "origin_stage": "spec_logic"},
		{"id": 2, "issue": "a.go:8 — y", "status": "supported", "votes": 1}]`), &old); err != nil {
		t.Fatal(err)
	}
	pre := &rcChallengeResult{Allegations: old}
	rcCountVotes(pre)
	if v := []int{pre.Allegations[0].Votes, pre.Allegations[1].Votes}; !reflect.DeepEqual(v, []int{2, 1}) {
		t.Errorf("a record from before voters: votes %v, want 2 (sweep and spec_logic) and 1 (no finder known)", v)
	}
}

// The review as a whole, with both sweeps and the selection step on, so the
// gate asks for a second vote. The main finder, the second finder and both
// sweeps raise the same two defects on the same lines; the merges fold every
// repeat into the main finder's bullet, so each defect reaches the check as
// one allegation. Counted per finder, both are published; counted by
// allegation, each has one vote and only the fallback's first is.
func TestReviewVotesCountFindersAcrossMerges(t *testing.T) {
	for _, tc := range []struct {
		name, switchVal string
		published       int
	}{{"per finder", "", 2}, {"by allegation", "0", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRcFakeModelServer(t, rcFakeScenario{Main: "review"})
			f.root = rcFakeRepo(t)
			rcFakeReviewEnv(t, f, "z-ai/glm-5.2", nil)
			t.Setenv("KAI_REVIEW_FINDER_VOTES", tc.switchVal)
			// The second sweep runs only on a model other than the first's.
			t.Setenv("KAI_SWEEP2_MODEL", "moonshotai/kimi-k2.6")
			out, err := rcFakeRunReview(t)
			if err != nil {
				t.Fatalf("review: %v", err)
			}
			var b struct {
				Challenge rcChallengeResult `json:"challenge"`
			}
			if err := json.Unmarshal([]byte(out), &b); err != nil {
				t.Fatalf("bundle: %v\n%s", err, out)
			}
			if len(b.Challenge.Allegations) != 2 {
				t.Fatalf("allegations = %+v, want the two seeded defects", b.Challenge.Allegations)
			}
			published := 0
			for _, a := range b.Challenge.Allegations {
				if a.Status == rcStatusSupported {
					published++
				} else if !strings.HasPrefix(a.Reason, rcSelectionSkipPrefix+"raised by one") {
					t.Errorf("%q withheld for %q", a.Issue, a.Reason)
				}
				want := []string{rcFinderMain, rcFinderSecond, rcFinderSweep, rcFinderSweep2}
				if a.VoteGroup != 1 || !reflect.DeepEqual(a.Voters, want) {
					t.Errorf("%q: voters %q in a group of %d, want %q behind one allegation", a.Issue, a.Voters, a.VoteGroup, want)
				}
				if wantVotes := map[string]int{"": 4, "0": 1}[tc.switchVal]; a.Votes != wantVotes {
					t.Errorf("%q has %d votes, want %d", a.Issue, a.Votes, wantVotes)
				}
			}
			if published != tc.published {
				t.Errorf("published %d, want %d", published, tc.published)
			}
		})
	}
}
