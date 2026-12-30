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

// rcApplyCorrection is the original answer's result with the corrected answer's
// verdicts on the items that were sent back: those with no check, those with an
// invalid citation, and the contradicted refutations. Both results must come
// from the same issues and decisions.
//
// Every other verdict stands as first given, whether the correction leaves it
// out or changes it. It was valid, and a model asked to fix something else has
// no new evidence about it: letting the correction change it lost confirmed
// defects.
//
// The result rests on both answers, so like merged batches (rcMergeBatches) it
// covers what either one covered and takes the less favourable intent and
// readiness.
func rcApplyCorrection(original, corrected *rcChallengeResult, contradicted []rcVerdictProblem) *rcChallengeResult {
	result := &rcChallengeResult{
		Allegations: slices.Clone(original.Allegations),
		Decisions:   slices.Clone(original.Decisions),
		scope:       rcUnionStrings(original.scope, corrected.scope),
		limitations: rcUnionStrings(original.limitations, corrected.limitations),
		match:       rcWorstMatch([]*rcChallengeResult{original, corrected}),
		proposed:    min(original.proposed, corrected.proposed),
	}
	contradictedAllegation := map[int]bool{}
	for _, problem := range contradicted {
		contradictedAllegation[problem.Index] = true
	}
	for i, allegation := range corrected.Allegations {
		first := original.Allegations[i]
		sentBack := first.unassessed || first.invalidCitation || contradictedAllegation[i]
		if sentBack && !allegation.unassessed {
			result.Allegations[i] = allegation
		} else if first.Status != allegation.Status {
			fmt.Fprintf(os.Stderr, "  challenge: kept the first answer's verdict, %s, over the correction's — %s\n", first.Status, first.Issue)
		}
	}
	for i, decision := range corrected.Decisions {
		first := original.Decisions[i]
		sentBack := first.unassessed || first.invalidCitation
		if sentBack && !decision.unassessed {
			result.Decisions[i] = decision
		} else if first.Status != decision.Status {
			fmt.Fprintf(os.Stderr, "  challenge: kept the first answer's verdict, %s, over the correction's — decision: %s\n", first.Status, first.Decision)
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
