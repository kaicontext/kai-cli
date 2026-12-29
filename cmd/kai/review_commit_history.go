package main

// The history of each candidate, for the benchmark (KAI_REVIEW_TRACE=1).
//
// The stage record (review_commit_trace.go) says what each stage decided
// about each allegation. A candidate's history says what happened to one
// bullet a finder wrote, from the moment it was parsed to where it ended:
// published, or the stage that stopped it. It is what is read to follow one
// real bug through the review by hand.
//
// Every finder bullet gets an id when it is first parsed: main-3, finder2-1,
// spec_logic-1, and for the sweeps the chunk and the bullet's place in that
// chunk's answer (sweep-c4-2, sweep2-c4-1). The recorder follows each one by
// its text: every step that rewrites the draft's bullets hands it the text
// before and after, and every merge names the bullet dropped and the one it
// was merged into. At the fact-check each allegation is matched to the
// bullet it was checked as, and the stages after the check are read off the
// allegation's own record.
//
// Every history ends in exactly one place, and the counts are checked:
// proposed = dropped by a parser + merged + never joined a draft + became an
// allegation, and every allegation came from exactly one candidate. A review
// whose counts do not add up says so in its log and in the bundle.

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/kaicontext/kai-engine/finding"
)

// The stages of a candidate's history, in the order a review runs them.
const (
	rcEventProposed    = "proposed"
	rcEventParser      = "parser"
	rcEventEdited      = "edited"
	rcEventJoined      = "joined"
	rcEventMerged      = "merged"
	rcEventNoDraft     = "no_draft"
	rcEventSpeculative = "speculative"
	rcEventFactCheck   = "fact_check"
	rcEventScored      = "scored"
	rcEventWithheld    = "withheld"
	rcEventVotes       = "votes"
	rcEventRank        = "rank"
	rcEventGate        = "gate"
	rcEventReworded    = "reworded"
	rcEventGrouped     = "grouped"
	rcEventFinal       = "final"
)

// Where a candidate's history ends: published, or the stage that stopped it.
// In a review-recheck run, which has only the check, what the check
// supported ends at supported (review_recheck_trace.go).
const (
	rcEndPublished   = "published"
	rcEndSupported   = "supported"
	rcEndUnaccounted = "unaccounted"
)

// A candidate's place in the review, as the recorder follows it.
const (
	rcCandPending     = "pending"     // proposed, not yet merged into the draft
	rcCandDraft       = "draft"       // a bullet of the draft
	rcCandSpeculative = "speculative" // dropped from the draft as speculative: an allegation
	rcCandMerged      = "merged"      // merged into another candidate
	rcCandDropped     = "dropped"     // dropped by its parser
	rcCandAllegation  = "allegation"  // the bullet an allegation was checked as
)

// rcMaxCitedLines bounds the cited text an event keeps per evidence range.
const rcMaxCitedLines = 40

// rcTraceEvent is one thing a stage did to a candidate.
type rcTraceEvent struct {
	Stage  string `json:"stage"`
	Action string `json:"action"`
	// Before and After are the candidate's text around an edit; After alone
	// is the bullet as proposed.
	Before  string         `json:"before,omitempty"`
	After   string         `json:"after,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// rcCandidateTrace is one candidate's history in the bundle.
type rcCandidateTrace struct {
	ID     string `json:"id"`
	Finder string `json:"finder"`
	// Pass is the main finder's pass that wrote it: first, or coverage_gate
	// when the gate's answer replaced the first pass's and added it.
	Pass string `json:"pass,omitempty"`
	// Allegation is the allegation it became or, through merges, was merged
	// into; 0 when neither.
	Allegation int `json:"allegation,omitempty"`
	// End is where its history ends: "published", or the stage that stopped
	// it ("parser", "merged", "no_draft", "speculative", "fact_check",
	// "withheld", "rank", "gate", "grouped"); "unaccounted" when the
	// recorder lost it.
	End    string         `json:"end"`
	Events []rcTraceEvent `json:"events"`
}

// rcTraceAccounting checks that every candidate is accounted for.
type rcTraceAccounting struct {
	Proposed        int `json:"proposed"`
	DroppedByParser int `json:"droppedByParser"`
	Merged          int `json:"merged"`
	// NoDraft were proposed but never merged into a draft: there was no
	// review to merge them into.
	NoDraft int `json:"noDraft"`
	// Allegations are the candidates that became an allegation, and
	// AllegationsInReview the allegations the review has; Orphans are
	// allegations no candidate became.
	Allegations         int   `json:"allegations"`
	AllegationsInReview int   `json:"allegationsInReview"`
	Orphans             []int `json:"orphans,omitempty"`
	// Unaccounted are candidates whose history ends nowhere.
	Unaccounted []string `json:"unaccounted,omitempty"`
	OK          bool     `json:"ok"`
}

// rcCandidate is one finder bullet as the recorder follows it.
type rcCandidate struct {
	id, finder string
	// pass is the main finder's pass that wrote it (rcTrace.mainPass).
	pass string
	// text is the bullet as it reads now; proposed as the finder wrote it.
	text, proposed string
	state          string
	into           *rcCandidate
	allegation     int
	// speculative: dropped before the check (rcWithoutSpeculativeIssues).
	speculative bool
	end         string
	events      []rcTraceEvent
}

func (c *rcCandidate) add(event rcTraceEvent) {
	c.events = append(c.events, event)
}

// propose records bullets a finder wrote that wait to be merged into the
// draft (the second finder's, the specialists').
func (t *rcTrace) propose(finder, model string, items []string) {
	if t == nil {
		return
	}
	for _, item := range items {
		t.newCandidate(t.nextID(finder), finder, model, item, rcCandPending, nil)
	}
}

// proposeDraft records bullets that make up the draft as a finder wrote it:
// the main finder's, or the second finder's when it stands in. fromProse
// says they were taken from the prose (rcRecoverProseIssues).
func (t *rcTrace) proposeDraft(finder, model string, items []string, fromProse bool) {
	if t == nil {
		return
	}
	for _, item := range items {
		var details map[string]any
		pass := ""
		if finder == rcFinderMain {
			pass = t.mainPass(item)
			details = map[string]any{"pass": pass}
		}
		candidate := t.newCandidate(t.nextID(finder), finder, model, item, rcCandDraft, details)
		candidate.pass = pass
		if fromProse {
			candidate.add(rcTraceEvent{Stage: rcEventEdited, Action: "taken from the prose: the coda had no ISSUES list"})
		}
	}
	if finder == rcFinderMain {
		t.firstPassOnly(items)
	}
}

// dropByParser records that a finder's parser dropped a bullet it proposed.
func (t *rcTrace) dropByParser(finder, text, reason string) {
	if t == nil {
		return
	}
	candidate := t.find(text, rcCandPending, []string{finder})
	if candidate == nil {
		return
	}
	candidate.state, candidate.end = rcCandDropped, rcEventParser
	candidate.add(rcTraceEvent{Stage: rcEventParser, Action: "dropped", Details: map[string]any{"reason": reason}})
}

// sweepProposals records every bullet the sweeps wrote, what their parser
// dropped, and the repeats they merged within and between themselves.
func (t *rcTrace) sweepProposals(sw rcSweepResult) {
	if t == nil {
		return
	}
	for _, proposal := range sw.Proposals {
		details := map[string]any{"chunk": proposal.Chunk}
		if proposal.Chunk >= 1 && proposal.Chunk <= len(sw.ChunkFiles) {
			details["chunkFiles"] = sw.ChunkFiles[proposal.Chunk-1]
		}
		state := rcCandPending
		if proposal.Dropped != "" {
			state = rcCandDropped
		}
		candidate := t.newCandidate(proposal.ID, proposal.Finder, proposal.Model, proposal.Text, state, details)
		if proposal.Item != "" {
			candidate.text = proposal.Item
		}
		if proposal.Dropped != "" {
			candidate.end = rcEventParser
			candidate.add(rcTraceEvent{Stage: rcEventParser, Action: "dropped", Details: map[string]any{"reason": proposal.Dropped}})
		}
	}
	records := append([]rcMergeRecord(nil), sw.Merged...)
	for i := range records {
		record := &records[i]
		dropped := t.byID(record.Candidate)
		if dropped == nil {
			dropped = t.find(record.Text, rcCandPending, record.Finders)
		}
		into := t.byID(record.IntoCandidate)
		if into == nil {
			into = t.find(record.Into, rcCandPending, nil)
		}
		t.merge(dropped, into, record)
	}
	t.addMerges(records)
}

// editPending records an edit of a bullet still waiting to be merged (the
// sweep's tags coming off).
func (t *rcTrace) editPending(before, after, action string) {
	if t == nil || before == after {
		return
	}
	t.edit(rcCandPending, before, after, action)
}

// editedDraft records an edit that rewrote the draft's bullets in place, one
// for one (the tags taken off, the nit marking).
func (t *rcTrace) editedDraft(action, before, after string) {
	if t == nil || before == after {
		return
	}
	was, now := rcIssuesOf(before), rcIssuesOf(after)
	if len(was) != len(now) {
		return
	}
	for i := range was {
		if was[i] != now[i] {
			t.edit(rcCandDraft, was[i], now[i], action)
		}
	}
}

// speculative records the bullets dropped before the check because their
// trigger is a future change (rcWithoutSpeculativeIssues). Each is an
// allegation of its own.
func (t *rcTrace) speculative(dropped []rcAllegationResult) {
	if t == nil {
		return
	}
	for _, allegation := range dropped {
		candidate := t.find(allegation.Issue, rcCandDraft, nil)
		if candidate == nil {
			continue
		}
		candidate.state, candidate.speculative = rcCandSpeculative, true
		candidate.add(rcTraceEvent{Stage: rcEventSpeculative, Action: "dropped before the check", Details: map[string]any{"reason": allegation.Reason}})
	}
}

// published records one published finding: its ISSUES bullet, the bullet
// after location grounding (rcLocateNamedIssue), and the claim made of it.
func (t *rcTrace) published(item, located string, claim finding.Claim) {
	if t == nil {
		return
	}
	t.publications = append(t.publications, rcPublication{item: item, located: located, claim: claim})
}

// rcPublication is a published finding as runReviewCommit grounds it.
type rcPublication struct {
	item, located string
	claim         finding.Claim
}

func (t *rcTrace) nextID(finder string) string {
	if t.counts == nil {
		t.counts = map[string]int{}
	}
	t.counts[finder]++
	return fmt.Sprintf("%s-%d", finder, t.counts[finder])
}

// newCandidate records a proposed bullet: who wrote it, on which model, its
// text, its severity tag and the code at the line it cites.
func (t *rcTrace) newCandidate(id, finder, model, text, state string, details map[string]any) *rcCandidate {
	if details == nil {
		details = map[string]any{}
	}
	details["model"] = model
	if _, severity := rcTagParts(text); severity != "" {
		details["severity"] = strings.TrimSuffix(strings.TrimPrefix(severity, "(severity: "), ")")
	}
	if path, line, ok := rcIssueLocation(text); ok {
		at := fmt.Sprintf("%s:%d", path, line)
		details["at"] = at
		if code := t.lineAt(at); code != "" {
			details["code"] = code
		}
	}
	candidate := &rcCandidate{id: id, finder: finder, text: text, proposed: text, state: state}
	candidate.add(rcTraceEvent{Stage: rcEventProposed, Action: "proposed by " + finder, After: text, Details: details})
	t.candidates = append(t.candidates, candidate)
	return candidate
}

func (t *rcTrace) byID(id string) *rcCandidate {
	if id == "" {
		return nil
	}
	for _, candidate := range t.candidates {
		if candidate.id == id {
			return candidate
		}
	}
	return nil
}

// find is the first candidate, in proposal order, in state whose bullet reads
// text: one proposed by finders when any is named, else by anyone. A bullet
// a step re-spaced or re-quoted is found by its rcFinderKey.
func (t *rcTrace) find(text, state string, finders []string) *rcCandidate {
	key := rcFinderKeyOnly(text)
	for _, exact := range []bool{true, false} {
		for _, byFinder := range []bool{true, false} {
			if byFinder && len(finders) == 0 {
				continue
			}
			for _, candidate := range t.candidates {
				if candidate.state != state || (byFinder && !slices.Contains(finders, candidate.finder)) {
					continue
				}
				if (exact && candidate.text == text) || (!exact && rcFinderKeyOnly(candidate.text) == key) {
					return candidate
				}
			}
		}
	}
	return nil
}

// edit records that a step rewrote the bullet of the candidate in state that
// read before.
func (t *rcTrace) edit(state, before, after, action string) {
	candidate := t.find(before, state, nil)
	if candidate == nil {
		return
	}
	candidate.text = after
	candidate.add(rcTraceEvent{Stage: rcEventEdited, Action: action, Before: before, After: after})
}

// merge records that dropped was merged into into, and names both in record.
func (t *rcTrace) merge(dropped, into *rcCandidate, record *rcMergeRecord) {
	if dropped == nil {
		return
	}
	record.Candidate = dropped.id
	details := map[string]any{"step": record.Step, "rule": record.Rule, "into": record.Into}
	if record.Overlap > 0 {
		details["overlap"] = record.Overlap
	}
	if len(record.Shared) > 0 {
		details["shared"] = record.Shared
	}
	if record.Opener != "" {
		details["opener"] = record.Opener
	}
	action := "merged into a bullet no candidate holds"
	if into != nil {
		record.IntoCandidate = into.id
		action = "merged into " + into.id
	}
	dropped.state, dropped.into, dropped.end = rcCandMerged, into, rcEventMerged
	dropped.add(rcTraceEvent{Stage: rcEventMerged, Action: action, Details: details})
}

// joined records that a waiting bullet was added to the draft, and the near
// miss it is, if it is one.
func (t *rcTrace) joined(candidate *rcCandidate, step string, near *rcNearMiss) {
	if candidate == nil {
		return
	}
	candidate.state = rcCandDraft
	event := rcTraceEvent{Stage: rcEventJoined, Action: "added to the draft by " + step}
	if near != nil {
		event.Details = map[string]any{"nearMiss": near.SimilarAt, "nearMissDistance": near.Distance, "nearMissOverlap": near.Overlap}
	}
	candidate.add(event)
}

// rcCheckText is the text an allegation was checked as: the check's wording
// when the one-claim rewrite replaced it.
func rcCheckText(allegation rcAllegationResult) string {
	if allegation.Original != nil {
		return allegation.Original.Issue
	}
	return allegation.Issue
}

// claimAllegations matches each allegation to the candidate it was checked
// as, and returns each allegation's candidates: its own first, then every one
// merged into it, through merges of merges.
func (t *rcTrace) claimAllegations(res *rcChallengeResult) map[int][]string {
	for _, allegation := range res.Allegations {
		text := rcCheckText(allegation)
		candidate := t.find(text, rcCandDraft, nil)
		if candidate == nil {
			candidate = t.find(text, rcCandSpeculative, nil)
		}
		if candidate == nil {
			continue
		}
		candidate.state, candidate.allegation = rcCandAllegation, allegation.ID
	}
	out := map[int][]string{}
	for _, candidate := range t.candidates {
		if candidate.state == rcCandAllegation {
			out[candidate.allegation] = append([]string{candidate.id}, out[candidate.allegation]...)
		}
	}
	for _, candidate := range t.candidates {
		if root := candidate.root(); candidate.state == rcCandMerged && root != nil && root.state == rcCandAllegation {
			candidate.allegation = root.allegation
			out[root.allegation] = append(out[root.allegation], candidate.id)
		}
	}
	return out
}

// root is the candidate a merged one ends in, following its merges.
func (c *rcCandidate) root() *rcCandidate {
	seen := map[*rcCandidate]bool{}
	for c != nil && c.state == rcCandMerged && !seen[c] {
		seen[c] = true
		c = c.into
	}
	return c
}

// checkEvents records, on each allegation's own candidate, what the stages
// from the fact-check to the grouping decided, read off the allegation.
func (t *rcTrace) checkEvents(res *rcChallengeResult) {
	own := map[int]*rcCandidate{}
	for _, candidate := range t.candidates {
		if candidate.state == rcCandAllegation {
			own[candidate.allegation] = candidate
		}
	}
	for _, allegation := range res.Allegations {
		candidate := own[allegation.ID]
		if candidate == nil {
			continue
		}
		for _, event := range rcAllegationEvents(allegation, res.Selection, candidate.speculative) {
			candidate.add(event)
		}
	}
}

// rcAddScore adds a check's confidence and impact to an event's details,
// when the check gave them.
func rcAddScore(details map[string]any, confidence *int, impact string) {
	if confidence != nil {
		details["confidence"] = *confidence
	}
	if impact != "" {
		details["impact"] = impact
	}
}

// rcAllegationEvents is what the stages after the merges did to a, in the
// order they ran. A speculative allegation was never checked.
func rcAllegationEvents(allegation rcAllegationResult, selection *rcSelectionRecord, speculative bool) []rcTraceEvent {
	var out []rcTraceEvent
	record := allegation.record
	if first := record.FirstCheck; first != nil {
		details := map[string]any{"reason": first.Reason, "note": "a nearby refutation sent it to a second check"}
		rcAddScore(details, first.Confidence, first.Impact)
		if first.Finding != "" {
			details["finding"] = first.Finding
		}
		if evidence := rcEvidenceDetails(first.Evidence); len(evidence) > 0 {
			details["evidence"] = evidence
		}
		out = append(out, rcTraceEvent{Stage: rcEventFactCheck, Action: first.Verdict, Details: details})
	}
	switch {
	case speculative:
	case allegation.unchecked:
		out = append(out, rcTraceEvent{Stage: rcEventFactCheck, Action: "not checked", Details: map[string]any{"reason": allegation.Reason}})
	case record.CheckVerdict != "":
		details := map[string]any{"reason": record.CheckReason}
		if record.CheckBatches > 0 {
			details["batch"] = fmt.Sprintf("%d of %d", record.CheckBatch, record.CheckBatches)
		}
		rcAddScore(details, record.Confidence, record.CheckImpact)
		if record.finding != "" {
			details["finding"] = record.finding
		}
		if allegation.DuplicateOf != 0 {
			details["duplicateOf"] = allegation.DuplicateOf
		}
		if evidence := rcEvidenceDetails(allegation.Evidence); len(evidence) > 0 {
			details["evidence"] = evidence
		}
		out = append(out, rcTraceEvent{Stage: rcEventFactCheck, Action: record.CheckVerdict, Details: details})
	case record.FirstCheck != nil:
		out = append(out, rcTraceEvent{Stage: rcEventFactCheck, Action: "second check did not finish", Details: map[string]any{"reason": allegation.Reason}})
	default:
		out = append(out, rcTraceEvent{Stage: rcEventFactCheck, Action: "no verdict", Details: map[string]any{"reason": allegation.Reason}})
	}
	if score := record.Scored; score != nil {
		out = append(out, rcTraceEvent{Stage: rcEventScored, Action: score.From + " → " + score.To,
			Details: map[string]any{"bar": score.Bar, "impact": score.Impact}})
	}
	if record.withheld {
		out = append(out, rcTraceEvent{Stage: rcEventWithheld, Action: "withheld: a sweep proposal the check could not settle"})
	}
	if len(record.voteGroup) > 0 {
		out = append(out, rcTraceEvent{Stage: rcEventVotes, Action: fmt.Sprintf("%d vote(s)", len(record.voteGroup)),
			Details: map[string]any{"group": record.voteGroup, "proposers": allegation.Proposers}})
	}
	if allegation.Rank != "" {
		details := map[string]any{}
		if allegation.rankPos > 0 {
			details["position"] = allegation.rankPos
		}
		if selection != nil {
			details["cap"], details["minorCap"] = selection.Cap, selection.MinorCap
		}
		if record.rankWhy != "" {
			details["reason"] = record.rankWhy
		}
		out = append(out, rcTraceEvent{Stage: rcEventRank, Action: allegation.Rank, Details: details})
	}
	if gate := record.Gate; gate != nil {
		action := "passed"
		switch {
		case gate.Fallback:
			action = "withheld by " + gate.Rule + ", kept as the review's only finding"
		case gate.Rule != rcGateRuleNone:
			action = "withheld by " + gate.Rule
		case gate.Restored:
			action = "restored by the " + gate.Pass
		}
		out = append(out, rcTraceEvent{Stage: rcEventGate, Action: action, Details: rcGateDetails(gate)})
	}
	if allegation.Title != "" || allegation.Plain != "" {
		out = append(out, rcTraceEvent{Stage: rcEventReworded, Action: "humanized", Details: map[string]any{"title": allegation.Title, "plain": allegation.Plain}})
	}
	if allegation.Original != nil {
		out = append(out, rcTraceEvent{Stage: rcEventReworded, Action: "one-claim rewrite", Before: allegation.Original.Issue, After: allegation.Issue})
	}
	if allegation.GroupedInto != 0 {
		out = append(out, rcTraceEvent{Stage: rcEventGrouped, Action: fmt.Sprintf("folded into allegation %d", allegation.GroupedInto)})
	}
	return out
}

// rcEvidenceDetails is an allegation's evidence with the lines it cites.
func rcEvidenceDetails(refs []rcCitationRef) []map[string]any {
	var out []map[string]any
	for _, ref := range refs {
		entry := map[string]any{"source": ref.Source, "lines": fmt.Sprintf("%d-%d", ref.LineStart, ref.LineEnd), "coord": ref.Coord}
		if ref.Path != "" {
			entry["path"] = ref.Path
		}
		if ref.text != "" {
			entry["text"] = ref.text
		}
		out = append(out, entry)
	}
	return out
}

// rcGateDetails is the gate's test as event details.
func rcGateDetails(gate *rcGateRecord) map[string]any {
	details := map[string]any{"pass": gate.Pass, "rule": gate.Rule, "votes": gate.Votes,
		"distanceRule": gate.DistanceRule, "singleVoteRule": gate.SingleVoteRule}
	if gate.Path != "" {
		details["at"] = fmt.Sprintf("%s:%d", gate.Path, gate.Line)
	}
	if gate.Distance != nil {
		details["nearestChanged"], details["distance"] = gate.NearestChanged, *gate.Distance
	}
	return details
}

// rcCitedText is the text a citation names, at most rcMaxCitedLines lines.
func rcCitedText(text string) string {
	lines := strings.Split(text, "\n")
	if len(lines) <= rcMaxCitedLines {
		return text
	}
	return strings.Join(lines[:rcMaxCitedLines], "\n") + fmt.Sprintf("\n… (%d more lines)", len(lines)-rcMaxCitedLines)
}

// finish ends every candidate's history: where it was published, or the
// stage that stopped it. It checks the accounting, logs a mismatch, and
// writes the histories into res. Run after the published findings are
// grounded (runReviewCommit).
func (t *rcTrace) finish(res *rcChallengeResult) {
	if t == nil || res == nil {
		return
	}
	byID := map[int]*rcAllegationResult{}
	for i := range res.Allegations {
		byID[res.Allegations[i].ID] = &res.Allegations[i]
	}
	published := t.groundedPublications(res)
	for _, candidate := range t.candidates {
		switch candidate.state {
		case rcCandPending:
			candidate.end = rcEventNoDraft
			candidate.add(rcTraceEvent{Stage: rcEventFinal, Action: "never merged into a draft: there was no review to merge it into"})
		case rcCandAllegation:
			allegation := byID[candidate.allegation]
			if allegation == nil {
				candidate.end = rcEndUnaccounted
				candidate.add(rcTraceEvent{Stage: rcEventFinal, Action: fmt.Sprintf("allegation %d is not in the review", candidate.allegation)})
				continue
			}
			candidate.end = rcFinalStage(*allegation, candidate.speculative)
			event := rcTraceEvent{Stage: rcEventFinal, Action: "stopped at " + candidate.end, Details: map[string]any{"status": allegation.Status, "reason": allegation.Reason}}
			switch {
			case candidate.end == rcEndPublished && t.checkOnly:
				candidate.end = rcEndSupported
				event.Action = "supported by the check, the last stage a recheck runs"
			case candidate.end == rcEndPublished:
				event = rcPublishedEvent(published[allegation.ID])
			}
			candidate.add(event)
		case rcCandMerged:
			action := "merged away before the check"
			if candidate.allegation != 0 {
				action = fmt.Sprintf("merged away before the check, into allegation %d", candidate.allegation)
			}
			candidate.add(rcTraceEvent{Stage: rcEventFinal, Action: action})
		case rcCandDropped:
			candidate.add(rcTraceEvent{Stage: rcEventFinal, Action: "dropped by the parser"})
		default:
			candidate.end = rcEndUnaccounted
			candidate.add(rcTraceEvent{Stage: rcEventFinal, Action: "no allegation was checked as this bullet", Details: map[string]any{"text": candidate.text}})
		}
	}
	accounting := rcAccount(t.candidates, res.Allegations)
	if !accounting.OK {
		fmt.Fprintf(os.Stderr, "  trace: the accounting does not add up — %s\n", rcAccountingProblem(accounting))
	}
	res.Trace = make([]rcCandidateTrace, 0, len(t.candidates))
	for _, candidate := range t.candidates {
		res.Trace = append(res.Trace, rcCandidateTrace{ID: candidate.id, Finder: candidate.finder, Pass: candidate.pass, Allegation: candidate.allegation, End: candidate.end, Events: candidate.events})
	}
	res.TraceAccounting = &accounting
}

// groundedPublications records the location grounding of each published
// finding on its candidate and returns the publications by allegation.
func (t *rcTrace) groundedPublications(res *rcChallengeResult) map[int]rcPublication {
	own := map[int]*rcCandidate{}
	for _, candidate := range t.candidates {
		if candidate.state == rcCandAllegation {
			own[candidate.allegation] = candidate
		}
	}
	out := map[int]rcPublication{}
	for _, publication := range t.publications {
		key := rcFinderKeyOnly(publication.item)
		for _, allegation := range res.Allegations {
			if _, taken := out[allegation.ID]; taken || allegation.Status != rcStatusSupported || rcFinderKeyOnly(allegation.Issue) != key {
				continue
			}
			out[allegation.ID] = publication
			if candidate := own[allegation.ID]; candidate != nil && publication.located != publication.item {
				candidate.add(rcTraceEvent{Stage: rcEventEdited, Action: "location grounded", Before: publication.item, After: publication.located})
			}
			break
		}
	}
	return out
}

// rcPublishedEvent is the final event of a published finding: where it was
// posted, or that its location was held.
func rcPublishedEvent(publication rcPublication) rcTraceEvent {
	event := rcTraceEvent{Stage: rcEventFinal, Action: rcEndPublished}
	if path, line, ok := rcIssueLocation(publication.located); ok {
		event.Action = fmt.Sprintf("published at %s:%d", path, line)
	}
	if publication.claim.Lookup != "" && !publication.claim.Resolved {
		event.Details = map[string]any{"held": publication.claim.Lookup}
	}
	return event
}

// rcFinalStage is where an allegation's history ends.
func rcFinalStage(allegation rcAllegationResult, speculative bool) string {
	switch {
	case speculative:
		return rcEventSpeculative
	case allegation.Status == rcStatusSupported && allegation.GroupedInto != 0:
		return rcEventGrouped
	case allegation.Status == rcStatusSupported:
		return rcEndPublished
	case allegation.record.withheld:
		return rcEventWithheld
	case strings.HasPrefix(allegation.Reason, rcSelectionSkipPrefix):
		if gate := allegation.record.Gate; gate != nil && gate.Pass == rcGatePassMain && gate.Rule != rcGateRuleNone {
			return rcEventGate
		}
		return rcEventRank
	}
	return rcEventFactCheck
}

// rcAccount counts where the candidates' histories end against the
// allegations.
func rcAccount(candidates []*rcCandidate, allegations []rcAllegationResult) rcTraceAccounting {
	acc := rcTraceAccounting{Proposed: len(candidates), AllegationsInReview: len(allegations)}
	became := map[int]bool{}
	for _, candidate := range candidates {
		if candidate.end == rcEndUnaccounted {
			acc.Unaccounted = append(acc.Unaccounted, candidate.id)
			continue
		}
		switch candidate.state {
		case rcCandDropped:
			acc.DroppedByParser++
		case rcCandMerged:
			acc.Merged++
		case rcCandPending:
			acc.NoDraft++
		case rcCandAllegation:
			acc.Allegations++
			became[candidate.allegation] = true
		default:
			acc.Unaccounted = append(acc.Unaccounted, candidate.id)
		}
	}
	for _, allegation := range allegations {
		if !became[allegation.ID] {
			acc.Orphans = append(acc.Orphans, allegation.ID)
		}
	}
	acc.OK = len(acc.Unaccounted) == 0 && len(acc.Orphans) == 0 &&
		acc.Proposed == acc.DroppedByParser+acc.Merged+acc.NoDraft+acc.Allegations &&
		acc.Allegations == acc.AllegationsInReview
	return acc
}

// rcAccountingProblem says why an accounting does not add up.
func rcAccountingProblem(acc rcTraceAccounting) string {
	var parts []string
	if sum := acc.DroppedByParser + acc.Merged + acc.NoDraft + acc.Allegations; sum != acc.Proposed {
		parts = append(parts, fmt.Sprintf("%d proposed, but %d dropped by a parser + %d merged + %d never in a draft + %d allegations = %d",
			acc.Proposed, acc.DroppedByParser, acc.Merged, acc.NoDraft, acc.Allegations, sum))
	}
	if acc.Allegations != acc.AllegationsInReview {
		parts = append(parts, fmt.Sprintf("%d candidates became allegations, the review has %d", acc.Allegations, acc.AllegationsInReview))
	}
	if len(acc.Orphans) > 0 {
		parts = append(parts, fmt.Sprintf("no candidate for allegation(s) %v", acc.Orphans))
	}
	if len(acc.Unaccounted) > 0 {
		parts = append(parts, fmt.Sprintf("no end for %v", acc.Unaccounted))
	}
	return strings.Join(parts, "; ")
}
