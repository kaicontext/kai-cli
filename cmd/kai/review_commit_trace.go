package main

// What each stage decided about each finding, for the benchmark.
//
// The bundle keeps one final status and one reason per allegation. When a real
// bug is lost, that names the stage with the last word, not what the stages
// before it decided: the fact-check's own reason is replaced when the
// selection or the gate cuts a finding, its confidence is logged only when it
// changes the status, the gate's distance rule answers yes or no, and the
// merges before the check drop repeats with no record but the finder name in
// Proposers. With KAI_REVIEW_TRACE=1 the bundle also carries:
//
//   - on each allegation, the check's own verdict, reason, confidence and
//     impact, the score's change of status, the position in the selection's
//     answer, the gate's test, the finding the grouping folded it into, and
//     how many candidates each merge folded into it before the check;
//   - on the review (challenge.merges), every candidate a merge dropped before
//     the check, every near miss (an added bullet that would have merged had
//     it cited the same line as a similar one), the pairs of allegations at
//     one line that were checked apart and whether any merge compared them,
//     and the counts.
//
// It also carries every candidate's history (review_commit_history.go), what
// the stages were given and answered (review_commit_trace_inputs.go) and
// every model call (review_commit_calls.go); the calls' requests and raw
// answers only with KAI_REVIEW_TRACE_CALLS=1 as well.
//
// Off, the bundle is exactly what it was: kai-server stores the whole bundle,
// and production never sets the flag. On, nothing changes but the record:
// no decision reads it.
//
// The stages after the check record their decisions on the allegation itself
// (rcAllegationResult.record), on every review, because the allegation is
// what passes through them; annotate copies that record into the bundle only
// when tracing. The merges happen before there are allegations, so they are
// given to the recorder; a nil recorder records nothing, like the finder
// ledger (review_commit_finders.go).

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	"kai/internal/envflag"
)

// rcReviewTraceOn reports whether KAI_REVIEW_TRACE asks for the stage record
// in the bundle.
func rcReviewTraceOn() bool {
	return envflag.On("KAI_REVIEW_TRACE")
}

// The steps that drop a candidate as a repeat before the fact-check.
const (
	// rcWithSecondFinder: the second finder's bullets into the draft.
	rcMergeStepFinder2 = "finder2_into_draft"
	// rcWithSpecialists: the specialists' bullets into the draft.
	rcMergeStepSpecialists = "specialists_into_draft"
	// The sweeps' proposals into the draft (rcRunReviewAgent).
	rcMergeStepSweep = "sweep_into_draft"
	// rcMergeSweeps: the second sweep's proposals into the first's.
	rcMergeStepBetweenSweeps = "between_sweeps"
	// rcRunSweepWith: one sweep's repeated bullet, across its chunks.
	rcMergeStepWithinSweep = "within_sweep"
	// rcFoldRepeatedIssues, inside the check: a repeat into the bullet it
	// repeats, as "(also: …)".
	rcMergeStepRepeat = "repeat_fold"
)

// rcMergeSteps lists the steps in the order a review runs them, for counts.
var rcMergeSteps = []string{rcMergeStepWithinSweep, rcMergeStepBetweenSweeps, rcMergeStepFinder2,
	rcMergeStepSpecialists, rcMergeStepSweep, rcMergeStepRepeat}

// The rules a merge step drops a repeat by.
const (
	// The draft merges: the same "path:line", and at least
	// rcSameDefectOverlap of the shorter bullet's substantive words shared.
	rcMergeRuleSameLine = "same line, shared words"
	// The sweep merges: the same text once normalised, location included.
	rcMergeRuleIdentical = "identical text"
	// The repeat fold: a bullet that opens as a repeat ("same …",
	// "likewise") folds into the latest bullet sharing two content words.
	rcMergeRuleOpener = "repeat opener"
	// The repeat fold: a long sentence repeated word for word at another
	// place folds into its first.
	rcMergeRuleSentence = "repeated sentence"
)

// rcMergeRecord is one candidate a step dropped before the fact-check as a
// repeat of another bullet.
type rcMergeRecord struct {
	Step string `json:"step"`
	Rule string `json:"rule"`
	// The dropped candidate: who proposed it; its text as the step received
	// it, which for the merges into the draft and between the sweeps is as
	// the finder wrote it, tags included; its location; and that line's text
	// at the reviewed commit.
	Candidate string   `json:"candidate,omitempty"`
	Finders   []string `json:"finders,omitempty"`
	Text      string   `json:"text"`
	At        string   `json:"at,omitempty"`
	LineText  string   `json:"lineText,omitempty"`
	// The bullet it merged into, its candidate, its location and the
	// allegation it became (0 when none is found: that bullet was itself
	// dropped unrecorded).
	Into          string `json:"into"`
	IntoCandidate string `json:"intoCandidate,omitempty"`
	IntoAt        string `json:"intoAt,omitempty"`
	IntoID        int    `json:"intoId,omitempty"`
	// The rule's detail. The draft merges: the share of the shorter bullet's
	// substantive words the two share, and those words. The repeat fold: the
	// opener that marked a repeat, and the content words it shares with its
	// target.
	Overlap float64  `json:"overlap,omitempty"`
	Shared  []string `json:"shared,omitempty"`
	Opener  string   `json:"opener,omitempty"`
}

// rcNearMiss is a bullet a draft merge added although an existing bullet in
// the same file, at another line, shares at least rcSameDefectOverlap of its
// substantive words: had the two cited one line, it would have merged. The
// "before" count for a change to where line numbers come from.
type rcNearMiss struct {
	Step    string   `json:"step"`
	Finders []string `json:"finders,omitempty"`
	// The added bullet, as the step received it, and its allegation.
	Text string `json:"text"`
	At   string `json:"at"`
	ID   int    `json:"id,omitempty"`
	// The existing bullet most like it, and its allegation.
	Similar   string `json:"similar"`
	SimilarAt string `json:"similarAt"`
	SimilarID int    `json:"similarId,omitempty"`
	// Overlap and Shared as in rcMergeRecord; Distance is the lines between.
	Overlap  float64  `json:"overlap"`
	Shared   []string `json:"shared,omitempty"`
	Distance int      `json:"distance"`
}

// rcMergeSummary is the review's record of the merges before the check.
type rcMergeSummary struct {
	// Counts is how many candidates each step dropped, every step listed.
	Counts map[string]int `json:"counts"`
	// NearMissCount is len(NearMisses).
	NearMissCount int `json:"nearMissCount"`
	// SingleVoteHeldMultiFinder counts the allegations the gate's
	// single-vote rule withheld although Proposers names two or more
	// finders: a merge before the check adds no vote (rcCountVotes), so a
	// defect two finders raised can still count as one proposal.
	SingleVoteHeldMultiFinder int             `json:"singleVoteHeldMultiFinder"`
	Merged                    []rcMergeRecord `json:"merged,omitempty"`
	NearMisses                []rcNearMiss    `json:"nearMisses,omitempty"`
	// SameLine are the pairs of allegations at one line that were checked
	// apart, and SameLineNeverCompared how many of them no merge compared.
	SameLineCount         int              `json:"sameLineCount"`
	SameLineNeverCompared int              `json:"sameLineNeverCompared"`
	SameLine              []rcSameLinePair `json:"sameLine,omitempty"`
}

// rcSameLinePair is two allegations that cite the same line and were checked
// apart: one defect can stay two candidates this way. Compared is the merge
// step that compared their words and kept both (their overlap fell short),
// "" when none did: two bullets of one finder's draft, or two sweep bullets,
// which only an identical text merges.
type rcSameLinePair struct {
	At              string   `json:"at"`
	First           int      `json:"first"`
	Second          int      `json:"second"`
	FirstCandidate  string   `json:"firstCandidate,omitempty"`
	SecondCandidate string   `json:"secondCandidate,omitempty"`
	FirstText       string   `json:"firstText"`
	SecondText      string   `json:"secondText"`
	Overlap         float64  `json:"overlap"`
	Shared          []string `json:"shared,omitempty"`
	Compared        string   `json:"compared,omitempty"`
}

// rcStageRecord is what the stages after the merges decided about one
// allegation. The stages fill rcAllegationResult.record; the bundle carries
// the copy embedded in rcAllegationResult, set only by annotate.
type rcStageRecord struct {
	// CheckVerdict and CheckReason are the fact-check's own verdict, in the
	// status words ("unverified" is unresolved), and its reason, as it gave
	// them: before an unresolvable citation, the score, the sweep's
	// withholding, the selection or the gate changed Status and Reason.
	// Empty when no check answered for it: its batch failed, or it was
	// dropped as speculative before the check.
	CheckVerdict string `json:"checkVerdict,omitempty"`
	CheckReason  string `json:"checkReason,omitempty"`
	// Confidence (0-10) and CheckImpact are the check's score, as given.
	// CheckImpact, because Impact is the humanize pass's plain words.
	Confidence  *int   `json:"confidence,omitempty"`
	CheckImpact string `json:"checkImpact,omitempty"`
	// FirstCheck is the first check's verdict and score when a nearby
	// refutation sent the allegation to a second check (rcReconcileSiblings);
	// the Check fields are then the second check's, empty when it did not
	// finish.
	FirstCheck *rcCheckVerdict `json:"firstCheck,omitempty"`
	// Scored is the change of status the check's score made, if any.
	Scored *rcScoreChange `json:"scored,omitempty"`
	// RankPosition is the place in the selection's answer, publish list
	// then minor list, from 1; 0 when the selection did not list it.
	RankPosition int `json:"rankPosition,omitempty"`
	// Gate is the publish gate's test, when a pass of the gate tested it.
	Gate *rcGateRecord `json:"gate,omitempty"`
	// GroupedInto is the allegation the grouping step folded this one into.
	GroupedInto int `json:"groupedInto,omitempty"`
	// MergedRepeats counts, by step, the candidates merged into this one
	// before the check, through merges of merges.
	MergedRepeats map[string]int `json:"mergedRepeats,omitempty"`
	// Candidates are the finder bullets behind this allegation
	// (review_commit_history.go): the one it was checked as, then every one
	// merged into it.
	Candidates []string `json:"candidates,omitempty"`
	// CheckBatch is the batch it was checked in, of CheckBatches, when the
	// check ran in batches; CheckCalls are the fact-check calls that checked
	// it, by id in the bundle's calls (review_commit_calls.go).
	CheckBatch   int   `json:"checkBatch,omitempty"`
	CheckBatches int   `json:"checkBatches,omitempty"`
	CheckCalls   []int `json:"checkCalls,omitempty"`

	// For the candidates' histories only: the check's finding, which only a
	// supported allegation keeps; whether the sweep's withholding refuted
	// it; the allegations of its vote group; and why the selection left it
	// out.
	finding   string
	withheld  bool
	voteGroup []int
	rankWhy   string
}

// rcCheckVerdict is one check's verdict and reason, its score as given
// (Confidence 0-10 and Impact, empty when the check gave none), and the
// finding and evidence it gave.
type rcCheckVerdict struct {
	Verdict    string          `json:"verdict"`
	Reason     string          `json:"reason,omitempty"`
	Confidence *int            `json:"confidence,omitempty"`
	Impact     string          `json:"impact,omitempty"`
	Finding    string          `json:"finding,omitempty"`
	Evidence   []rcCitationRef `json:"evidence,omitempty"`
}

// checkVerdict is the record's check, with the evidence it cited: kept as
// the first check when a second check replaces it.
func (record rcStageRecord) checkVerdict(evidence []rcCitationRef) *rcCheckVerdict {
	verdict := &rcCheckVerdict{Verdict: record.CheckVerdict, Reason: record.CheckReason, Impact: record.CheckImpact,
		Finding: record.finding, Evidence: append([]rcCitationRef(nil), evidence...)}
	if record.Confidence != nil {
		confidence := *record.Confidence
		verdict.Confidence = &confidence
	}
	return verdict
}

// rcScoreChange is a change of status the check's score made
// (rcScoredStatus): From and To, and the confidence Bar the Impact needed
// (an impact the check did not give counts as medium).
type rcScoreChange struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Bar    int    `json:"bar"`
	Impact string `json:"impact"`
}

// rcCheckRecord is the check's own verdict on one allegation, before
// anything after it changes Status and Reason.
func rcCheckRecord(status, reason string, check rcIssueCheck) rcStageRecord {
	record := rcStageRecord{CheckVerdict: status, CheckReason: reason, CheckImpact: check.Impact, finding: strings.TrimSpace(check.Finding)}
	if check.Confidence != nil {
		confidence := *check.Confidence
		record.Confidence = &confidence
	}
	return record
}

// rcTrace records the merges before the fact-check and writes the stage
// record into the bundle. A nil *rcTrace records nothing. The review calls
// it from one goroutine; the sweeps, which run beside it, hand their merges
// back in their result instead.
type rcTrace struct {
	// readFile reads a file at the reviewed commit, for a cited line's text.
	readFile func(path string) ([]string, bool)
	// files caches readFile, an unreadable file as nil.
	files   map[string][]string
	merges  []rcMergeRecord
	near    []rcNearMiss
	grouped []rcGroupFold
	// compared are the pairs of candidates a draft merge compared and kept
	// apart, by their ids in order, with the step.
	compared map[[2]string]string
	// What the stages were given and answered (review_commit_trace_inputs.go).
	intent      string
	diffCuts    []rcDiffCut
	gate        *rcCoverageGateRecord
	firstPass   []string
	groupAnswer string
	// The candidates' histories (review_commit_history.go): every finder
	// bullet in the order proposed, the ids given per finder, and the
	// published findings as grounded.
	candidates   []*rcCandidate
	counts       map[string]int
	publications []rcPublication
	// checkOnly: the trace of a review-recheck run, which has only the
	// check (newRcCheckTrace).
	checkOnly bool
}

func newRcTrace(readFile func(path string) ([]string, bool)) *rcTrace {
	return &rcTrace{readFile: readFile, files: map[string][]string{}, compared: map[[2]string]string{}}
}

// rcTraceFileReader reads a file at the reviewed commit hash, resolving a
// partial path the way the gate does (rcRepo.changedPath).
func rcTraceFileReader(hash string, repo *rcRepo) func(path string) ([]string, bool) {
	return func(path string) ([]string, bool) {
		if repo != nil {
			path = repo.changedPath(path)
		}
		return rcFileLines(hash, path)
	}
}

// rcMaxLineText bounds a recorded line: a minified file's line is a file.
const rcMaxLineText = 300

// lineAt is the text of the line at loc ("path:line") in the reviewed
// commit, "" when it cannot be read.
func (t *rcTrace) lineAt(loc string) string {
	path, line, ok := rcSplitLoc(loc)
	if !ok || t.readFile == nil {
		return ""
	}
	lines, cached := t.files[path]
	if !cached {
		read, found := t.readFile(path)
		if !found {
			read = nil
		}
		t.files[path] = read
		lines = read
	}
	if line > len(lines) {
		return ""
	}
	return rcClip(strings.TrimRight(lines[line-1], " \t\r"), rcMaxLineText)
}

// rcSplitLoc splits a "path:line" location.
func rcSplitLoc(loc string) (path string, line int, ok bool) {
	colon := strings.LastIndex(loc, ":")
	if colon <= 0 {
		return "", 0, false
	}
	line, err := strconv.Atoi(loc[colon+1:])
	if err != nil || line <= 0 {
		return "", 0, false
	}
	return loc[:colon], line, true
}

// rcShare rounds a word overlap for the record.
func rcShare(overlap float64) float64 {
	return math.Round(overlap*100) / 100
}

// rcSharedWords lists the words two word sets have in common, sorted.
func rcSharedWords(first, second map[string]bool) []string {
	var out []string
	for word := range first {
		if second[word] {
			out = append(out, word)
		}
	}
	sort.Strings(out)
	return out
}

// draftMerge records one merge into the draft (rcDraftWithSweepMatched):
// each extra bullet it dropped as a repeat, with the bullet it repeats and
// the words they share, and each one it added that is a near miss. draft is
// the draft before the merge; proposed, when not nil, is extra as the
// finders wrote it (the sweep's, before its tags came off); by and fallback
// name each bullet's finders as the ledger does.
func (t *rcTrace) draftMerge(step, draft string, extra, proposed, matched []string, by map[string][]string, fallback string) {
	if t == nil {
		return
	}
	existing := rcIssuesOf(draft)
	for i, item := range extra {
		text := item
		if i < len(proposed) {
			text = proposed[i]
		}
		finders := rcKnownFinders(rcProposersOf(item, by, fallback))
		at := rcSweepLocation(item)
		candidate := t.find(item, rcCandPending, finders)
		if i < len(matched) && matched[i] != "" {
			words, intoWords := rcDefectWords(item), rcDefectWords(matched[i])
			overlap := rcWordOverlap(words, intoWords)
			record := rcMergeRecord{
				Step: step, Rule: rcMergeRuleSameLine, Finders: finders,
				Text: text, At: at, LineText: t.lineAt(at),
				Into: matched[i], IntoAt: rcSweepLocation(matched[i]),
				Overlap: rcShare(overlap), Shared: rcSharedWords(words, intoWords),
			}
			t.merge(candidate, t.find(matched[i], rcCandDraft, nil), &record)
			t.merges = append(t.merges, record)
			continue
		}
		t.noteCompared(step, candidate, item, existing)
		similar, found := rcSimilarElsewhere(item, existing)
		if !found {
			t.joined(candidate, step, nil)
			continue
		}
		near := rcNearMiss{
			Step: step, Finders: finders, Text: text, At: at,
			Similar: similar.item, SimilarAt: similar.at,
			Overlap: rcShare(similar.overlap), Shared: similar.shared, Distance: similar.distance,
		}
		t.joined(candidate, step, &near)
		t.near = append(t.near, near)
	}
}

// noteCompared records that step compared item, a candidate it added, with
// each bullet of existing at the same line, and kept them apart.
func (t *rcTrace) noteCompared(step string, candidate *rcCandidate, item string, existing []string) {
	at := rcSweepLocation(item)
	if candidate == nil || at == "" {
		return
	}
	for _, other := range existing {
		if rcSweepLocation(other) != at {
			continue
		}
		if into := t.find(other, rcCandDraft, nil); into != nil {
			t.compared[rcCandidatePair(candidate.id, into.id)] = step
		}
	}
}

// rcCandidatePair is two candidate ids in order, as a key.
func rcCandidatePair(first, second string) [2]string {
	if second < first {
		first, second = second, first
	}
	return [2]string{first, second}
}

// sameLine is the pairs of allegations that cite the same line, with
// whether a merge compared them. candidates are each allegation's
// candidates, its own first.
func (t *rcTrace) sameLine(res *rcChallengeResult, candidates map[int][]string) []rcSameLinePair {
	type located struct {
		id   int
		text string
	}
	byLine := map[string][]located{}
	var lines []string
	for _, allegation := range res.Allegations {
		text := rcCheckText(allegation)
		at := rcSweepLocation(text)
		if at == "" {
			continue
		}
		if _, seen := byLine[at]; !seen {
			lines = append(lines, at)
		}
		byLine[at] = append(byLine[at], located{id: allegation.ID, text: text})
	}
	var pairs []rcSameLinePair
	for _, at := range lines {
		here := byLine[at]
		for i := 0; i < len(here); i++ {
			for j := i + 1; j < len(here); j++ {
				first, second := here[i], here[j]
				words, otherWords := rcDefectWords(first.text), rcDefectWords(second.text)
				overlap := rcWordOverlap(words, otherWords)
				pair := rcSameLinePair{At: at, First: first.id, Second: second.id, FirstText: first.text, SecondText: second.text,
					Overlap: rcShare(overlap), Shared: rcSharedWords(words, otherWords)}
				if own := candidates[first.id]; len(own) > 0 {
					pair.FirstCandidate = own[0]
				}
				if own := candidates[second.id]; len(own) > 0 {
					pair.SecondCandidate = own[0]
				}
				if pair.FirstCandidate != "" && pair.SecondCandidate != "" {
					pair.Compared = t.compared[rcCandidatePair(pair.FirstCandidate, pair.SecondCandidate)]
				}
				pairs = append(pairs, pair)
			}
		}
	}
	return pairs
}

// rcSimilarBullet is an existing bullet like a new one, at another line.
type rcSimilarBullet struct {
	item, at string
	overlap  float64
	shared   []string
	distance int
}

// rcSimilarElsewhere is the bullet of existing most like item in item's file
// at another line, when they share at least rcSameDefectOverlap of the
// shorter one's substantive words: the most words shared first, then the
// nearest line, then the first listed.
func rcSimilarElsewhere(item string, existing []string) (rcSimilarBullet, bool) {
	path, line, ok := rcSweepLocationParts(item)
	if !ok {
		return rcSimilarBullet{}, false
	}
	words := rcDefectWords(item)
	var best rcSimilarBullet
	found := false
	for _, other := range existing {
		otherPath, otherLine, located := rcSweepLocationParts(other)
		if !located || otherPath != path || otherLine == line {
			continue
		}
		otherWords := rcDefectWords(other)
		overlap := rcWordOverlap(words, otherWords)
		if overlap < rcSameDefectOverlap {
			continue
		}
		distance := otherLine - line
		if distance < 0 {
			distance = -distance
		}
		if found && (overlap < best.overlap || (overlap == best.overlap && distance >= best.distance)) {
			continue
		}
		best = rcSimilarBullet{item: other, at: rcSweepLocation(other), overlap: overlap, shared: rcSharedWords(words, otherWords), distance: distance}
		found = true
	}
	return best, found
}

// addMerges records merges a step made elsewhere (the sweeps, which run
// beside the review), with each dropped line's text.
func (t *rcTrace) addMerges(records []rcMergeRecord) {
	if t == nil {
		return
	}
	for _, record := range records {
		record.LineText = t.lineAt(record.At)
		t.merges = append(t.merges, record)
	}
}

// repeatFolds records the fold of repeated bullets before the check
// (rcFoldRepeatedIssues). The folded bullets' finders are named when the
// review is annotated, from the ledger.
func (t *rcTrace) repeatFolds(folds []rcRepeatFold) {
	if t == nil {
		return
	}
	folded := map[string]string{}
	var into []string
	for _, fold := range folds {
		rule := rcMergeRuleSentence
		if fold.Opener != "" {
			rule = rcMergeRuleOpener
		}
		intoAt, _ := rcEarlierKey(fold.Into)
		record := rcMergeRecord{
			Step: rcMergeStepRepeat, Rule: rule,
			Text: fold.Item, At: fold.At, LineText: t.lineAt(fold.At),
			Into: fold.Into, IntoAt: intoAt,
			Opener: fold.Opener, Shared: fold.Shared,
		}
		t.merge(t.find(fold.Item, rcCandDraft, nil), t.find(fold.Into, rcCandDraft, nil), &record)
		t.merges = append(t.merges, record)
		if _, seen := folded[fold.Into]; !seen {
			into = append(into, fold.Into)
		}
		folded[fold.Into] = fold.Folded
	}
	// The bullets folded into now list the folded locations.
	for _, item := range into {
		t.edit(rcCandDraft, item, folded[item], "the repeat fold listed the locations folded into it")
	}
}

// annotate writes the stage record into res, which the bundle then carries:
// each allegation's own record, the merges, and their counts. finders names
// the bullets the repeat fold dropped. Run last, after the grouping step.
func (t *rcTrace) annotate(res *rcChallengeResult, finders *rcFinderLedger) {
	if t == nil || res == nil {
		return
	}
	candidates := t.claimAllegations(res)
	allegationOf := rcAllegationIndex(res, t.merges)
	merged := map[int]map[string]int{}
	counts := map[string]int{}
	for _, step := range rcMergeSteps {
		counts[step] = 0
	}
	for i := range t.merges {
		record := &t.merges[i]
		if len(record.Finders) == 0 {
			record.Finders = finders.proposersOf(record.Text)
		}
		record.IntoID = t.allegationOfCandidate(record.IntoCandidate)
		if record.IntoID == 0 {
			record.IntoID = allegationOf(record.Into)
		}
		counts[record.Step]++
		if record.IntoID == 0 {
			continue
		}
		if merged[record.IntoID] == nil {
			merged[record.IntoID] = map[string]int{}
		}
		merged[record.IntoID][record.Step]++
	}
	for i := range t.near {
		t.near[i].ID = allegationOf(t.near[i].Text)
		t.near[i].SimilarID = allegationOf(t.near[i].Similar)
	}
	t.checkEvents(res)
	grouped := rcGroupedInto(res, t.grouped)
	t.annotateInputs(res, grouped)
	held := 0
	for i := range res.Allegations {
		allegation := &res.Allegations[i]
		allegation.record.Candidates = candidates[allegation.ID]
		allegation.rcStageRecord = allegation.record
		allegation.RankPosition = allegation.rankPos
		allegation.GroupedInto = grouped[allegation.ID]
		allegation.MergedRepeats = merged[allegation.ID]
		if gate := allegation.record.Gate; gate != nil && gate.Pass == rcGatePassMain && gate.Rule == rcGateRuleSingleVote &&
			!gate.Fallback && len(allegation.Proposers) >= 2 {
			held++
		}
	}
	sameLine := t.sameLine(res, candidates)
	neverCompared := 0
	for _, pair := range sameLine {
		if pair.Compared == "" {
			neverCompared++
		}
	}
	res.Merges = &rcMergeSummary{Counts: counts, NearMissCount: len(t.near), SingleVoteHeldMultiFinder: held,
		Merged: t.merges, NearMisses: t.near, SameLineCount: len(sameLine), SameLineNeverCompared: neverCompared, SameLine: sameLine}
	fmt.Fprintf(os.Stderr, "  trace: %d candidate(s) merged before the check, %d near miss(es), %d single-vote hold(s) with 2+ finders, %d same-line pair(s) checked apart (%d never compared)\n",
		len(t.merges), len(t.near), held, len(sameLine), neverCompared)
}

// allegationOfCandidate is the allegation the candidate id became or was
// merged into, 0 when none or when id names no candidate.
func (t *rcTrace) allegationOfCandidate(id string) int {
	candidate := t.byID(id).root()
	if candidate == nil || candidate.state != rcCandAllegation {
		return 0
	}
	return candidate.allegation
}

// rcAllegationIndex returns a function giving the allegation a bullet
// became: the allegation with its key (rcFinderKey, which ignores tags, a nit
// marker and an "(also: …)" list), the check's wording counting for one the
// one-claim rewrite reworded. A bullet no allegation has, because a merge
// dropped it, is followed to the bullet it merged into. 0 when none is found.
func rcAllegationIndex(res *rcChallengeResult, merges []rcMergeRecord) func(bullet string) int {
	ids := map[string]int{}
	note := func(issue string, id int) {
		key := rcFinderKeyOnly(issue)
		if prev, ok := ids[key]; !ok || id < prev {
			ids[key] = id
		}
	}
	for _, allegation := range res.Allegations {
		note(allegation.Issue, allegation.ID)
		if allegation.Original != nil {
			note(allegation.Original.Issue, allegation.ID)
		}
	}
	into := map[string]string{}
	for _, record := range merges {
		dropped, target := rcFinderKeyOnly(record.Text), rcFinderKeyOnly(record.Into)
		if _, ok := into[dropped]; !ok && dropped != target {
			into[dropped] = target
		}
	}
	return func(bullet string) int {
		key := rcFinderKeyOnly(bullet)
		seen := map[string]bool{}
		for !seen[key] {
			if id, ok := ids[key]; ok {
				return id
			}
			seen[key] = true
			next, ok := into[key]
			if !ok {
				return 0
			}
			key = next
		}
		return 0
	}
}

// rcGroupedInto maps each allegation the grouping folded to the one it was
// folded into. The grouping reads the review's ISSUES, which are the
// published allegations' Issue exactly.
func rcGroupedInto(res *rcChallengeResult, folds []rcGroupFold) map[int]int {
	if len(folds) == 0 {
		return nil
	}
	ids := map[string]int{}
	for _, allegation := range res.Allegations {
		if _, ok := ids[allegation.Issue]; !ok && allegation.Status == rcStatusSupported {
			ids[allegation.Issue] = allegation.ID
		}
	}
	out := map[int]int{}
	for _, fold := range folds {
		if repeat, into := ids[fold.Repeat], ids[fold.Into]; repeat != 0 && into != 0 {
			out[repeat] = into
		}
	}
	return out
}
