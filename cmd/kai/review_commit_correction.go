package main

import (
	"fmt"
	"os"
	"slices"
)

// The check's one correction: which allegations its answer left out, and what
// the corrected answer may change.
//
// A model can settle every allegation in its reasoning and then submit an
// answer with an empty list of checks. That answer is well formed, so nothing
// rejects it, and every real defect in its batch is withheld as unresolved.
// rcValidateOrRepair therefore asks once for the checks that are missing, in
// the same request that sends back invalid citations and contradicted verdicts.

// rcUnassessedAllegations lists the allegations the answer gave no check for.
func rcUnassessedAllegations(result *rcChallengeResult) []rcAllegationResult {
	var unassessed []rcAllegationResult
	for _, allegation := range result.Allegations {
		if allegation.unassessed {
			unassessed = append(unassessed, allegation)
		}
	}
	return unassessed
}

// rcSentBackAllegations reports, by index, the allegations a correction settles:
// those with no check, those with an invalid citation, the contradicted
// refutations, and those tied to any of these as duplicates.
//
// "Duplicate of issue N" does not say whether the defect is real, only that
// issue N carries it, so one answer has to settle both. Taken from two answers,
// each could be refuted as a repeat of the other, and the defect lost. A defect
// the original answer confirmed is not reopened: it is there to be repeated.
func rcSentBackAllegations(original, corrected *rcChallengeResult, contradicted []rcVerdictProblem) []bool {
	issueCount := len(original.Allegations)
	sentBack := make([]bool, issueCount)
	for i, allegation := range original.Allegations {
		sentBack[i] = allegation.unassessed || allegation.invalidCitation
	}
	for _, problem := range contradicted {
		sentBack[problem.Index] = true
	}
	// Each reopened allegation can reopen the next one in a chain of duplicates.
	for reopened := true; reopened; {
		reopened = false
		reopen := func(index int) {
			if !sentBack[index] && original.Allegations[index].Status != rcStatusSupported {
				sentBack[index], reopened = true, true
			}
		}
		for i := range issueCount {
			if target, ok := rcDuplicateTarget(original.Allegations[i].Reason, issueCount); ok && sentBack[target] {
				reopen(i)
			}
			if target, ok := rcDuplicateTarget(corrected.Allegations[i].Reason, issueCount); ok && sentBack[i] {
				reopen(target)
			}
		}
	}
	return sentBack
}

// rcReopenRepeatsOfUnchecked leaves unresolved each allegation the correction
// refuted only as a repeat of an issue it gave no check for. That refutation
// clears a defect on the word of an issue nobody settled in the same answer:
// the first answer may have refuted issue N for its own reasons, or as a repeat
// of this very allegation. A repeat of a confirmed defect stays refuted.
func rcReopenRepeatsOfUnchecked(result, corrected *rcChallengeResult, sentBack []bool) {
	for i, allegation := range corrected.Allegations {
		target, isRepeat := rcDuplicateTarget(allegation.Reason, len(corrected.Allegations))
		if !isRepeat || !sentBack[i] || allegation.Status != rcStatusRefuted {
			continue
		}
		if corrected.Allegations[target].unassessed && result.Allegations[target].Status != rcStatusSupported {
			result.Allegations[i].Status = rcStatusUnresolved
			result.Allegations[i].Reason = "the correction called this a repeat of an issue it did not check: " + allegation.Reason
		}
	}
}

// rcAnswersWithChecks is the answers that checked at least one allegation, or
// all of them when none did. An answer without checks has no findings behind
// its intent and readiness, so they must not outweigh an answer that has.
func rcAnswersWithChecks(answers ...*rcChallengeResult) []*rcChallengeResult {
	var withChecks []*rcChallengeResult
	for _, answer := range answers {
		if len(rcUnassessedAllegations(answer)) < len(answer.Allegations) {
			withChecks = append(withChecks, answer)
		}
	}
	if len(withChecks) == 0 {
		return answers
	}
	return withChecks
}

// rcApplyCorrection is the original answer's result with the corrected answer's
// verdicts on the items that were sent back (rcSentBackAllegations; a decision
// is sent back when it has no entry or an invalid citation). Both results must
// come from the same issues and decisions.
//
// Every other verdict stands as first given, whether the correction leaves it
// out or changes it. It was valid, and a model asked to fix something else has
// no new evidence about it: letting the correction change it lost confirmed
// defects.
//
// The result rests on both answers, so like merged batches (rcMergeBatches) it
// covers what either one covered and takes the less favourable intent and
// readiness, except from an answer without checks (rcAnswersWithChecks).
func rcApplyCorrection(original, corrected *rcChallengeResult, contradicted []rcVerdictProblem) *rcChallengeResult {
	judging := rcAnswersWithChecks(original, corrected)
	readiness := judging[0].proposed
	for _, answer := range judging {
		readiness = min(readiness, answer.proposed)
	}
	result := &rcChallengeResult{
		Allegations: slices.Clone(original.Allegations),
		Decisions:   slices.Clone(original.Decisions),
		scope:       rcUnionStrings(original.scope, corrected.scope),
		limitations: rcUnionStrings(original.limitations, corrected.limitations),
		match:       rcWorstMatch(judging),
		proposed:    readiness,
	}
	sentBackAllegations := rcSentBackAllegations(original, corrected, contradicted)
	for i, allegation := range corrected.Allegations {
		first := original.Allegations[i]
		if sentBackAllegations[i] && !allegation.unassessed {
			result.Allegations[i] = allegation
		} else if first.Status != allegation.Status {
			fmt.Fprintf(os.Stderr, "  challenge: the first answer's verdict stands, %s — %s\n", first.Status, first.Issue)
		}
	}
	rcReopenRepeatsOfUnchecked(result, corrected, sentBackAllegations)
	for i, decision := range corrected.Decisions {
		first := original.Decisions[i]
		sentBack := first.unassessed || first.invalidCitation
		if sentBack && !decision.unassessed {
			result.Decisions[i] = decision
		} else if first.Status != decision.Status {
			fmt.Fprintf(os.Stderr, "  challenge: the first answer's verdict stands, %s — decision: %s\n", first.Status, first.Decision)
		}
	}
	rcFinalize(result)
	return result
}

// rcUnionStrings is every string of either list once, in order.
func rcUnionStrings(first, second []string) []string {
	var union []string
	for _, text := range slices.Concat(first, second) {
		if !slices.Contains(union, text) {
			union = append(union, text)
		}
	}
	return union
}
