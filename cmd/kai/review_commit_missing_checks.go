package main

// Allegations the check's answer left out.
//
// A model can settle every allegation in its reasoning and then submit an
// answer with an empty list of checks. That answer is well formed, so nothing
// rejects it, and every real defect in its batch is withheld as unresolved.
// rcValidateOrRepair therefore asks once for the checks that are missing.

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

// rcRestoreOmittedVerdicts puts back every verdict the original answer gave and
// the corrected one left out, and reports how many. Both results must come from
// the same issues and decisions. A correction asked for the missing checks may
// send only those, and that must not cost the verdicts already given.
//
// A result built from two answers takes the less favourable intent and
// readiness of the two, as merged batches do (rcMergeBatches).
func rcRestoreOmittedVerdicts(corrected, original *rcChallengeResult) int {
	restored := 0
	for i, allegation := range original.Allegations {
		if corrected.Allegations[i].unassessed && !allegation.unassessed {
			corrected.Allegations[i] = allegation
			restored++
		}
	}
	for i, decision := range original.Decisions {
		if corrected.Decisions[i].unassessed && !decision.unassessed {
			corrected.Decisions[i] = decision
			restored++
		}
	}
	if restored == 0 {
		return 0
	}
	corrected.match = rcWorstMatch([]*rcChallengeResult{corrected, original})
	corrected.proposed = min(corrected.proposed, original.proposed)
	rcFinalize(corrected)
	return restored
}
