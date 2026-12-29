package main

// review_commit_issues_runs.go — each separate call of the issue judge, kept
// under an id of its own. kai-server is sent what every call said, and the
// files the judge was shown, and works out the result itself: a combined "met"
// alone cannot be checked.

import (
	"strings"

	"github.com/google/uuid"
)

// rcIssueJudgeRun is one call of the judge.
type rcIssueJudgeRun struct {
	RunID   string                  `json:"runId"`
	Answers []rcIssueJudgeRunAnswer `json:"answers"`
}

// rcIssueJudgeRunAnswer is what one call said of one criterion.
type rcIssueJudgeRunAnswer struct {
	Issue         int      `json:"issue"`
	Key           string   `json:"key"`
	Revision      string   `json:"revision"`
	Result        string   `json:"result"`
	Reason        string   `json:"reason"`
	RelevantFiles []string `json:"relevant_files,omitempty"`
}

// rcNewIssueJudgeRun records one call under a new id. Every review criterion
// has an answer in it: one the judge left out is unsure.
func rcNewIssueJudgeRun(linked *rcLinkedIssues, answers map[rcIssueCriterionID]rcIssueJudgeAnswer) rcIssueJudgeRun {
	run := rcIssueJudgeRun{RunID: uuid.NewString()}
	for _, issue := range linked.Issues {
		for _, criterion := range issue.Criteria {
			if criterion.Kind != rcCriterionReview {
				continue
			}
			recorded := rcIssueJudgeRunAnswer{Issue: issue.Number, Key: criterion.Key, Revision: criterion.Revision,
				Result: rcEvidenceUnsure, Reason: rcIssueJudgeNoAnswer}
			if answer, answered := answers[rcIssueCriterionID{Issue: issue.Number, Key: criterion.Key}]; answered {
				recorded.Result = rcIssueResultOf(answer.Answer)
				recorded.Reason = rcClip(strings.Join(strings.Fields(answer.Reason), " "), rcIssueDetailMaxRunes)
				recorded.RelevantFiles = answer.Files
			}
			run.Answers = append(run.Answers, recorded)
		}
	}
	return run
}

// rcIssueJudgeRunEvidence is one call of the judge in the evidence request. It
// names the commits it judged, so it cannot be read as being about others.
type rcIssueJudgeRunEvidence struct {
	RunID   string                  `json:"run_id"`
	BaseSHA string                  `json:"base_sha"`
	HeadSHA string                  `json:"head_sha"`
	Answers []rcIssueJudgeRunAnswer `json:"answers"`
}

// rcIssueJudgeRunRequests is the report's runs for the evidence request, none
// when they cannot be sent: the changed files were not listed, so the judged
// commits are not known, or the server named no revision for a criterion. Such
// a server is older than the runs, and gets the request it always got.
func rcIssueJudgeRunRequests(report *rcIssueCriteriaReport) []rcIssueJudgeRunEvidence {
	if report == nil || report.Manifest == nil {
		return nil
	}
	var requests []rcIssueJudgeRunEvidence
	for _, run := range report.Runs {
		for _, answer := range run.Answers {
			if answer.Revision == "" {
				return nil
			}
		}
		requests = append(requests, rcIssueJudgeRunEvidence{RunID: run.RunID, BaseSHA: report.Manifest.BaseSHA, HeadSHA: report.Manifest.HeadSHA, Answers: run.Answers})
	}
	return requests
}
