package main

// review_commit_issues_evidence.go — telling the control plane what the
// review found for each linked issue's criteria.
//
// POST /-/analysis/issue-evidence (kai-server api/issue_hooks.go
// IngestIssueEvidence) records one piece of evidence per criterion, and the
// issue closes on the linked pull request's merge only when every criterion
// is verified or waived. It sits behind the same secret as the findings
// ingest, and this sends it the way the review workflow sends a finding
// (kai-server reviewwf): to KAILAB_URL, else GITHUB_SERVER_URL, with
// the job's own ingest token (the file the runner writes, kai-server
// runner/ingest_secret.go) in X-Kailab-Ingest-Token and KAILAB_INGEST_SECRET in
// X-Kailab-Ingest-Secret, naming the repository and pull request from
// GITHUB_REPOSITORY and GITHUB_PR_NUMBER.
//
// A failed post never fails the review: the review is the product, and the
// criteria stay unchecked on the issue, which is what they were.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	rcIssueEvidencePath = "/-/analysis/issue-evidence"
	// rcIssueEvidenceSource is the evidence's source: a review criterion
	// accepts no other (kai-server db.CheckEvidence).
	rcIssueEvidenceSource = "review"
	// rcIssueEvidenceAttempts is how many times the post is tried; the
	// control plane restarting is back within seconds.
	rcIssueEvidenceAttempts = 3
	// rcIngestTokenPath is where the runner writes a built-in job's ingest token.
	rcIngestTokenPath = "/tmp/.kai-ingest-token"
)

// rcIssueEvidenceTimeout bounds one attempt, and rcIssueEvidenceRetryWait is
// the pause before the next.
var (
	// The server checks the changed files against GitHub before it answers.
	rcIssueEvidenceTimeout   = 30 * time.Second
	rcIssueEvidenceRetryWait = 3 * time.Second
)

// rcIssueEvidenceTarget is where the evidence goes and what it is about.
type rcIssueEvidenceTarget struct {
	ServerURL string
	Secret    string
	TokenFile string // read on each attempt: a pod taken over gets a new token
	Repo      string
	PRNumber  int
	HeadSHA   string
	BaseSHA   string
}

// rcIssueEvidenceTargetFromEnv reads the target from the review job's
// environment. headSHA is the reviewed commit; baseSHA is used when the job
// does not name the base (KAI_BASE_SHA).
func rcIssueEvidenceTargetFromEnv(headSHA, baseSHA string) rcIssueEvidenceTarget {
	serverURL := strings.TrimSpace(os.Getenv("KAILAB_URL"))
	if serverURL == "" {
		serverURL = strings.TrimSpace(os.Getenv("GITHUB_SERVER_URL"))
	}
	if jobBase := strings.TrimSpace(os.Getenv("KAI_BASE_SHA")); jobBase != "" {
		baseSHA = jobBase
	}
	prNumber, err := strconv.Atoi(strings.TrimSpace(os.Getenv("GITHUB_PR_NUMBER")))
	if err != nil {
		prNumber = 0 // not a pull request's review; checkIssueEvidenceTarget refuses it
	}
	return rcIssueEvidenceTarget{
		ServerURL: strings.TrimRight(serverURL, "/"),
		Secret:    os.Getenv("KAILAB_INGEST_SECRET"),
		TokenFile: rcIngestTokenPath,
		Repo:      strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY")),
		PRNumber:  prNumber,
		HeadSHA:   headSHA,
		BaseSHA:   baseSHA,
	}
}

// rcIssueEvidenceCriterion is one criterion's evidence in the request.
type rcIssueEvidenceCriterion struct {
	Issue  int    `json:"issue"`
	Key    string `json:"key"`
	Result string `json:"result"`
	Detail string `json:"detail"`
	// Judgments is how many runs of the judge gave Result. kai-server
	// refuses a review criterion's "met" with fewer than two.
	Judgments int `json:"judgments,omitempty"`
	// HeadRunID and BaseRunID are the runs behind a test criterion: the one
	// that passed on the head and the one that failed on the base. This
	// review runs no tests and never sets them.
	HeadRunID string `json:"head_run_id,omitempty"`
	BaseRunID string `json:"base_run_id,omitempty"`
}

// rcIssueEvidenceRequest is the body of POST /-/analysis/issue-evidence.
type rcIssueEvidenceRequest struct {
	Repo     string                     `json:"repo"`
	PRNumber int                        `json:"pr_number"`
	HeadSHA  string                     `json:"head_sha"`
	BaseSHA  string                     `json:"base_sha"`
	Source   string                     `json:"source"`
	Criteria []rcIssueEvidenceCriterion `json:"criteria"`
	// Manifest and JudgeRuns are what the results in Criteria were worked out
	// from: the server works them out again itself. Both are left out for a
	// server that does not take them (rcIssueJudgeRunRequests).
	Manifest  *rcJudgeManifest          `json:"manifest,omitempty"`
	JudgeRuns []rcIssueJudgeRunEvidence `json:"judge_runs,omitempty"`
}

// rcIssueEvidenceRefusal is one criterion the control plane did not record.
type rcIssueEvidenceRefusal struct {
	Issue int    `json:"issue"`
	Key   string `json:"key"`
	Error string `json:"error"`
}

// rcIssueEvidenceOutcome is what became of the post.
type rcIssueEvidenceOutcome struct {
	Sent     int                      `json:"sent"`
	Recorded int                      `json:"recorded"`
	Refused  []rcIssueEvidenceRefusal `json:"refused,omitempty"`
	// Error says why nothing was delivered, "" when the post went through.
	Error string `json:"error,omitempty"`
}

// rcIssueEvidenceCriteria is the evidence a report supports: one entry per
// review criterion the judge settled as met, unmet or unsure. A criterion
// the review did not check sends nothing, so a test criterion is never
// reported met without its two runs.
func rcIssueEvidenceCriteria(report *rcIssueCriteriaReport) []rcIssueEvidenceCriterion {
	var criteria []rcIssueEvidenceCriterion
	if report == nil {
		return nil
	}
	for _, issue := range report.Issues {
		for _, criterion := range issue.Criteria {
			if criterion.Kind != rcCriterionReview || criterion.Result == rcIssueNotChecked {
				continue
			}
			criteria = append(criteria, rcIssueEvidenceCriterion{Issue: issue.Number, Key: criterion.Key, Result: criterion.Result, Detail: criterion.Detail, Judgments: criterion.Judgments})
		}
	}
	return criteria
}

// rcIssueEvidenceBody builds the request for a report.
func rcIssueEvidenceBody(target rcIssueEvidenceTarget, report *rcIssueCriteriaReport) rcIssueEvidenceRequest {
	request := rcIssueEvidenceRequest{
		Repo:     target.Repo,
		PRNumber: target.PRNumber,
		HeadSHA:  target.HeadSHA,
		BaseSHA:  target.BaseSHA,
		Source:   rcIssueEvidenceSource,
		Criteria: rcIssueEvidenceCriteria(report),
	}
	if runs := rcIssueJudgeRunRequests(report); len(runs) > 0 {
		request.Manifest, request.JudgeRuns = report.Manifest, runs
	}
	return request
}

var rcDNSLabelRe = regexp.MustCompile(`^[a-zA-Z0-9-]+$`)

// rcIngestURLAllowed reports whether the ingest secret may be sent to
// serverURL: https anywhere, plaintext only to loopback or a cluster-local
// Service name. It is the review workflow's ingest_url_ok (kai-server
// reviewwf), which explains each case; the host is parsed out before it is
// matched, so "http://kailab-control@evil.example" is judged by "evil.example".
func rcIngestURLAllowed(serverURL string) bool {
	parsed, err := url.Parse(serverURL)
	if err != nil || parsed.Host == "" {
		return false
	}
	switch parsed.Scheme {
	case "https":
		return true
	case "http":
	default:
		return false
	}
	host := parsed.Hostname()
	switch {
	case host == "localhost" || host == "127.0.0.1":
		return true
	case strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".cluster.local"):
		return true
	case strings.Contains(host, "."):
		return false
	}
	return rcDNSLabelRe.MatchString(host)
}

// checkIssueEvidenceTarget says why evidence cannot be sent to target, nil
// when it can.
func checkIssueEvidenceTarget(target rcIssueEvidenceTarget) error {
	switch {
	case target.ServerURL == "":
		return fmt.Errorf("no control plane address (KAILAB_URL)")
	case !rcIngestURLAllowed(target.ServerURL):
		return fmt.Errorf("refusing to send the ingest secret to %s: plaintext to a host outside the cluster", target.ServerURL)
	case target.Repo == "" || target.PRNumber <= 0:
		return fmt.Errorf("the job names no repository and pull request (GITHUB_REPOSITORY, GITHUB_PR_NUMBER)")
	case target.HeadSHA == "":
		return fmt.Errorf("no reviewed commit")
	}
	return nil
}

// rcPostIssueEvidence sends the report's evidence and says what became of it.
// It returns nil when the report supports no evidence, so nothing was sent.
// Every failure is in the outcome's Error; the caller logs it and carries on.
func rcPostIssueEvidence(ctx context.Context, client *http.Client, target rcIssueEvidenceTarget, report *rcIssueCriteriaReport) *rcIssueEvidenceOutcome {
	request := rcIssueEvidenceBody(target, report)
	if len(request.Criteria) == 0 {
		return nil
	}
	outcome := &rcIssueEvidenceOutcome{Sent: len(request.Criteria)}
	if err := checkIssueEvidenceTarget(target); err != nil {
		outcome.Error = err.Error()
		return outcome
	}
	body, err := json.Marshal(request)
	if err != nil {
		outcome.Error = "building the request: " + err.Error()
		return outcome
	}
	var lastErr error
	for attempt := 1; attempt <= rcIssueEvidenceAttempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				outcome.Error = ctx.Err().Error()
				return outcome
			case <-time.After(rcIssueEvidenceRetryWait):
			}
		}
		response, retry, err := rcSendIssueEvidence(ctx, client, target, body)
		if err == nil {
			rcReadIssueEvidenceResponse(response, outcome)
			return outcome
		}
		lastErr = err
		if !retry {
			break
		}
	}
	outcome.Error = lastErr.Error()
	return outcome
}

// rcSendIssueEvidence is one attempt: the response body on a 200, else the
// error and whether another attempt could succeed (the control plane was
// unreachable or answered 5xx).
func rcSendIssueEvidence(ctx context.Context, client *http.Client, target rcIssueEvidenceTarget, body []byte) (response []byte, retry bool, err error) {
	attemptCtx, cancel := context.WithTimeout(ctx, rcIssueEvidenceTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, target.ServerURL+rcIssueEvidencePath, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Kailab-Ingest-Secret", target.Secret)
	if token, err := os.ReadFile(target.TokenFile); err == nil {
		request.Header.Set("X-Kailab-Ingest-Token", strings.TrimSpace(string(token)))
	}
	reply, err := client.Do(request)
	if err != nil {
		// The URL in the error is the control plane's address, never the secret.
		return nil, true, err
	}
	defer reply.Body.Close()
	response, readErr := io.ReadAll(io.LimitReader(reply.Body, 1<<20))
	if reply.StatusCode != http.StatusOK {
		return nil, reply.StatusCode >= 500, fmt.Errorf("the control plane answered %d: %s", reply.StatusCode, rcClip(strings.TrimSpace(string(response)), 200))
	}
	if readErr != nil {
		return nil, true, readErr
	}
	return response, false, nil
}

// rcReadIssueEvidenceResponse counts what the control plane recorded and
// keeps what it refused. A reply it cannot read is an error: nothing is known
// about any criterion.
func rcReadIssueEvidenceResponse(response []byte, outcome *rcIssueEvidenceOutcome) {
	var parsed struct {
		Results []struct {
			Issue  int    `json:"issue"`
			Key    string `json:"key"`
			Status string `json:"status"`
			Error  string `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(response, &parsed); err != nil {
		outcome.Error = "the control plane answered 200 but its reply could not be read, so what it recorded is unknown: " + err.Error()
		return
	}
	for _, result := range parsed.Results {
		if result.Status == "recorded" {
			outcome.Recorded++
			continue
		}
		outcome.Refused = append(outcome.Refused, rcIssueEvidenceRefusal{Issue: result.Issue, Key: result.Key, Error: result.Error})
	}
}

// rcLogIssueEvidence writes one line per thing a reader of the job log needs
// to know about the post.
func rcLogIssueEvidence(log io.Writer, outcome *rcIssueEvidenceOutcome) {
	if outcome == nil {
		fmt.Fprintf(log, "  issue criteria: no evidence to send\n")
		return
	}
	if outcome.Error != "" {
		fmt.Fprintf(log, "  issue criteria: evidence for %d criterion(s) was NOT recorded (%s); the review is unaffected\n", outcome.Sent, outcome.Error)
		return
	}
	fmt.Fprintf(log, "  issue criteria: evidence recorded for %d of %d criterion(s)\n", outcome.Recorded, outcome.Sent)
	for _, refusal := range outcome.Refused {
		fmt.Fprintf(log, "  issue criteria: kai#%d %s refused: %s\n", refusal.Issue, refusal.Key, refusal.Error)
	}
}

// rcSendIssueEvidenceFromJob posts the report's evidence for the review job
// this process is, records the outcome on the report and logs it. headSHA is
// the reviewed commit and baseRef the ref it was reviewed against.
func rcSendIssueEvidenceFromJob(ctx context.Context, report *rcIssueCriteriaReport, headSHA, baseRef string, log io.Writer) {
	baseSHA := ""
	if baseRef != "" {
		resolved, err := exec.Command("git", "rev-parse", "--verify", "--quiet", baseRef+"^{commit}").Output()
		if err == nil {
			baseSHA = strings.TrimSpace(string(resolved))
		}
		// Unresolved, the base is sent blank: the server takes evidence without it.
	}
	evidenceTarget := rcIssueEvidenceTargetFromEnv(headSHA, baseSHA)
	report.Evidence = rcPostIssueEvidence(ctx, http.DefaultClient, evidenceTarget, report)
	rcLogIssueEvidence(log, report.Evidence)
}
