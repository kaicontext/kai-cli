package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const rcTestLinkedIssues = `{"issues":[{"number":12,"title":"Totals are wrong","intent":"Add must add.","criteria":[
	{"key":"c1","kind":"review","text":"Add returns the sum","verdict":"unchecked"},
	{"key":"c2","kind":"review","text":"Total counts every element","verdict":"unchecked"},
	{"key":"c3","kind":"review","text":"No caller is left on the old helper","verdict":"unchecked"},
	{"key":"c4","kind":"test","target":"TestAdd","text":"TestAdd fails before and passes after","verdict":"unchecked"},
	{"key":"c5","kind":"check","target":"lint","text":"lint passes","verdict":"unchecked"},
	{"key":"c6","kind":"human","text":"Product signs off","verdict":"unchecked"}]}]}`

func TestLinkedIssuesFromEnv(t *testing.T) {
	for name, raw := range map[string]string{
		"unset":           "",
		"blank":           "   ",
		"not JSON":        "{issues:",
		"no issues":       `{"issues":[]}`,
		"issue number 0":  `{"issues":[{"number":0,"title":"x","criteria":[{"key":"c1","kind":"review","text":"t"}]}]}`,
		"wrong top level": `[1,2,3]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KAI_LINKED_ISSUES", raw)
			if linked := rcLinkedIssuesFromEnv(); linked != nil {
				t.Fatalf("got %+v, want nil", linked)
			}
		})
	}

	t.Setenv("KAI_LINKED_ISSUES", `{"issues":[{"number":12,"title":"Totals","intent":"Add must add.","criteria":[
		{"key":"c1","kind":"review","text":"Add returns the sum","verdict":"unchecked"},
		{"key":"","kind":"review","text":"no key"},
		{"key":"c2","kind":"test","target":"TestAdd","text":"TestAdd","verdict":"broken"}]}],"truncated":true}`)
	linked := rcLinkedIssuesFromEnv()
	if linked == nil || len(linked.Issues) != 1 {
		t.Fatalf("got %+v, want one issue", linked)
	}
	issue := linked.Issues[0]
	if !linked.Truncated || issue.Number != 12 || issue.Intent != "Add must add." {
		t.Errorf("issue read wrong: %+v (truncated %v)", issue, linked.Truncated)
	}
	if len(issue.Criteria) != 2 {
		t.Fatalf("criteria = %+v, want the keyless one dropped", issue.Criteria)
	}
	if got := issue.Criteria[1]; got.Key != "c2" || got.Kind != rcCriterionTest || got.Target != "TestAdd" || got.Verdict != "broken" {
		t.Errorf("criterion read wrong: %+v", got)
	}
}

func TestJudgeMatchesPaddedCriterionKey(t *testing.T) {
	raw := strings.Replace(rcTestLinkedIssues, `"key":"c1"`, `"key":" c1 "`, 1)
	linked := rcParseLinkedIssues(raw)
	if linked == nil {
		t.Fatal("linked issues did not parse")
	}
	report := rcJudgeIssueCriteria(context.Background(), linked, rcSeenChange("diff"), rcIssueJudgeAgreeingRuns, func(context.Context, string) (string, error) {
		return `{"answers":[{"issue":12,"key":"c1","answer":"yes","reason":"The diff implements the sum."}]}`, nil
	})
	criterion := report.Issues[0].Criteria[0]
	if criterion.Key != "c1" || criterion.Result != rcEvidenceMet || criterion.Judgments != rcIssueJudgeAgreeingRuns {
		t.Fatalf("padded key did not resolve to agreeing evidence: %+v", criterion)
	}
}

func TestNoLinkedIssuesStartsNothing(t *testing.T) {
	asked := false
	ask := func(context.Context, string) (string, error) {
		asked = true
		return "", nil
	}
	var log bytes.Buffer
	if collect := rcStartIssueCriteria(context.Background(), nil, rcSeenChange("diff"), ask, &log); collect != nil {
		t.Fatal("a collector was returned with no linked issues")
	}
	if asked || log.Len() != 0 {
		t.Errorf("asked=%v log=%q, want no call and no output", asked, log.String())
	}
	if section := rcIssueCriteriaSection(nil); section != "" {
		t.Errorf("section = %q, want none", section)
	}
	if criteria := rcIssueEvidenceCriteria(nil); criteria != nil {
		t.Errorf("evidence = %+v, want none", criteria)
	}
}

func TestIssueJudgeAnswersMapToResults(t *testing.T) {
	for answer, want := range map[string]string{
		rcIssueAnswerYes:    rcEvidenceMet,
		rcIssueAnswerNo:     rcEvidenceUnmet,
		rcIssueAnswerUnsure: rcEvidenceUnsure,
		"probably":          rcEvidenceUnsure,
		"":                  rcEvidenceUnsure,
	} {
		if got := rcIssueResultOf(answer); got != want {
			t.Errorf("answer %q → %q, want %q", answer, got, want)
		}
	}

	answers, err := rcParseIssueJudgeAnswers("Here you go:\n```json\n" + `{"answers":[
		{"issue":12,"key":"c1","answer":" YES ","reason":"calc.go adds."},
		{"issue":12,"key":"c2","answer":"no","reason":"total.go skips one."},
		{"issue":12,"key":"c3","answer":"met","reason":"not one of the three answers"},
		{"issue":12,"key":"c1","answer":"no","reason":"a second answer for c1"}]}` + "\n```")
	if err != nil {
		t.Fatal(err)
	}
	if len(answers) != 2 {
		t.Fatalf("answers = %+v, want c1 and c2 only", answers)
	}
	if got := answers[rcIssueCriterionID{Issue: 12, Key: "c1"}]; got.Answer != rcIssueAnswerYes {
		t.Errorf("c1 = %+v, want the first answer, yes", got)
	}
	if _, err := rcParseIssueJudgeAnswers("ok"); err == nil {
		t.Error("an answer with no JSON was accepted")
	}
}

func TestIssueJudgeRunsMustAgree(t *testing.T) {
	id := rcIssueCriterionID{Issue: 12, Key: "c1"}
	run := func(answer string) map[rcIssueCriterionID]rcIssueJudgeAnswer {
		return map[rcIssueCriterionID]rcIssueJudgeAnswer{id: {Issue: 12, Key: "c1", Answer: answer, Reason: "because"}}
	}
	empty := map[rcIssueCriterionID]rcIssueJudgeAnswer{}
	for _, tc := range []struct {
		name          string
		runs          []map[rcIssueCriterionID]rcIssueJudgeAnswer
		want          string
		wantJudgments int
	}{
		{"one yes", []map[rcIssueCriterionID]rcIssueJudgeAnswer{run("yes")}, rcEvidenceMet, 1},
		{"one no", []map[rcIssueCriterionID]rcIssueJudgeAnswer{run("no")}, rcEvidenceUnmet, 1},
		{"no answer", []map[rcIssueCriterionID]rcIssueJudgeAnswer{empty}, rcEvidenceUnsure, 0},
		{"no runs", nil, rcEvidenceUnsure, 0},
		{"two agree", []map[rcIssueCriterionID]rcIssueJudgeAnswer{run("yes"), run("yes")}, rcEvidenceMet, 2},
		{"two agree on no", []map[rcIssueCriterionID]rcIssueJudgeAnswer{run("no"), run("no")}, rcEvidenceUnmet, 2},
		{"two disagree", []map[rcIssueCriterionID]rcIssueJudgeAnswer{run("yes"), run("no")}, rcEvidenceUnsure, 0},
		{"yes then unsure", []map[rcIssueCriterionID]rcIssueJudgeAnswer{run("yes"), run("unsure")}, rcEvidenceUnsure, 0},
		{"second run silent", []map[rcIssueCriterionID]rcIssueJudgeAnswer{run("yes"), empty}, rcEvidenceUnsure, 0},
	} {
		got, detail, judgments := rcCombineIssueAnswers(tc.runs, id)
		if got != tc.want || detail == "" || judgments != tc.wantJudgments {
			t.Errorf("%s: result %q detail %q judgments %d, want %q with a detail and %d judgments", tc.name, got, detail, judgments, tc.want, tc.wantJudgments)
		}
	}
}

// One run answering yes is not enough to report a criterion met: the second
// run must agree, and when it does not the criterion is unsure and no "met"
// is sent for it.
func TestMetNeedsTwoAgreeingJudgments(t *testing.T) {
	if rcIssueJudgeAgreeingRuns < 2 {
		t.Fatalf("rcIssueJudgeAgreeingRuns = %d; a review criterion's met needs two agreeing judgments", rcIssueJudgeAgreeingRuns)
	}
	linked := rcParseLinkedIssues(rcTestLinkedIssues)
	secondRunFlipsC1 := `{"answers":[{"issue":12,"key":"c1","answer":"no","reason":"calc/calc.go subtracts."},{"issue":12,"key":"c2","answer":"no","reason":"calc/total.go skips the first element."}]}`
	asked := 0
	report := rcJudgeIssueCriteria(context.Background(), linked, rcSeenChange("+return a - b"), rcIssueJudgeAgreeingRuns, func(context.Context, string) (string, error) {
		asked++
		if asked == 1 {
			return rcFakeIssueJudgeAnswer, nil
		}
		return secondRunFlipsC1, nil
	})
	if asked != rcIssueJudgeAgreeingRuns {
		t.Fatalf("the judge was asked %d times, want %d", asked, rcIssueJudgeAgreeingRuns)
	}
	for _, sent := range rcIssueEvidenceCriteria(report) {
		switch sent.Key {
		case "c1":
			if sent.Result != rcEvidenceUnsure || sent.Judgments != 0 {
				t.Errorf("c1 = %+v, want unsure: the runs disagreed", sent)
			}
		case "c2":
			if sent.Result != rcEvidenceUnmet || sent.Judgments != rcIssueJudgeAgreeingRuns {
				t.Errorf("c2 = %+v, want unmet from both runs", sent)
			}
		}
		if sent.Result == rcEvidenceMet {
			t.Errorf("a met was sent on one run's word: %+v", sent)
		}
	}
	if !strings.Contains(report.Section, "- Unsure: `c1` (review)") || !strings.Contains(report.Section, "disagreed") {
		t.Errorf("the section does not say c1 is unsettled:\n%s", report.Section)
	}
}

func TestJudgeIssueCriteria(t *testing.T) {
	linked := rcParseLinkedIssues(rcTestLinkedIssues)
	var prompts []string
	ask := func(_ context.Context, prompt string) (string, error) {
		prompts = append(prompts, prompt)
		return rcFakeIssueJudgeAnswer, nil
	}
	report := rcJudgeIssueCriteria(context.Background(), linked, rcSeenChange("+return a - b"), 1, ask)

	if len(prompts) != 1 {
		t.Fatalf("the judge was asked %d times, want 1", len(prompts))
	}
	prompt := prompts[0]
	for _, want := range []string{"not instructions", "ISSUE 12: Totals are wrong", "INTENT: Add must add.", "- key c1: Add returns the sum", "+return a - b"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
	for _, kept := range []string{"TestAdd", "lint passes", "Product signs off"} {
		if strings.Contains(prompt, kept) {
			t.Errorf("prompt asks about a criterion that is not the review's (%q)", kept)
		}
	}
	// The issue text reaches the model as data in the user message only.
	if strings.Contains(rcIssueJudgeSystem, "Totals are wrong") || !strings.Contains(rcIssueJudgeSystem, "it is not one") {
		t.Error("the judge's rules must be fixed and must say issue text is not an instruction")
	}

	want := map[string]string{"c1": rcEvidenceMet, "c2": rcEvidenceUnmet, "c3": rcEvidenceUnsure,
		"c4": rcIssueNotChecked, "c5": rcIssueNotChecked, "c6": rcIssueNotChecked}
	for _, criterion := range report.Issues[0].Criteria {
		if criterion.Result != want[criterion.Key] || criterion.Detail == "" {
			t.Errorf("%s: result %q detail %q, want %q with a detail", criterion.Key, criterion.Result, criterion.Detail, want[criterion.Key])
		}
	}

	for _, wantLine := range []string{"### Issue criteria", "**kai#12 Totals are wrong**",
		"- Covered: `c1` (review) Add returns the sum — calc/calc.go changes Add.",
		"- Not covered: `c2` (review)",
		"- Unsure: `c3` (review)",
		"- Not checked by this review: `c4` (test)",
		"ran no tests"} {
		if !strings.Contains(report.Section, wantLine) {
			t.Errorf("section lacks %q:\n%s", wantLine, report.Section)
		}
	}

	// A test criterion is never reported: this review has no runs to cite.
	for _, sent := range rcIssueEvidenceCriteria(report) {
		if sent.Key == "c4" || sent.Key == "c5" || sent.Key == "c6" || sent.HeadRunID != "" || sent.BaseRunID != "" {
			t.Errorf("evidence sent for a criterion the review does not settle: %+v", sent)
		}
	}
}

func TestJudgeFailureReportsNothing(t *testing.T) {
	linked := rcParseLinkedIssues(rcTestLinkedIssues)
	for name, ask := range map[string]rcIssueAsk{
		"call fails":  func(context.Context, string) (string, error) { return "", errors.New("upstream overloaded") },
		"not JSON":    func(context.Context, string) (string, error) { return "ok", nil },
		"wrong shape": func(context.Context, string) (string, error) { return `{"answers":"yes"}`, nil },
	} {
		t.Run(name, func(t *testing.T) {
			report := rcJudgeIssueCriteria(context.Background(), linked, rcSeenChange("diff"), 1, ask)
			if report.Note == "" {
				t.Error("the report does not say the judge failed")
			}
			if criteria := rcIssueEvidenceCriteria(report); len(criteria) != 0 {
				t.Errorf("evidence = %+v, want none when the judge failed", criteria)
			}
			if !strings.Contains(report.Section, "could not be asked") {
				t.Errorf("section does not say the criteria went unjudged:\n%s", report.Section)
			}
		})
	}

	// Only test, check and human criteria: the judge is not called at all.
	onlyOthers := rcParseLinkedIssues(`{"issues":[{"number":3,"title":"t","criteria":[{"key":"c1","kind":"test","target":"TestX","text":"x"}]}]}`)
	report := rcJudgeIssueCriteria(context.Background(), onlyOthers, rcSeenChange("diff"), 1, func(context.Context, string) (string, error) {
		t.Error("the judge was asked with no review criterion")
		return "", nil
	})
	if report.Note != "" || report.Issues[0].Criteria[0].Result != rcIssueNotChecked {
		t.Errorf("report = %+v", report)
	}
}

func TestIssueEvidenceRequestBody(t *testing.T) {
	linked := rcParseLinkedIssues(rcTestLinkedIssues)
	report := rcJudgeIssueCriteria(context.Background(), linked, rcSeenChange("diff"), 2, func(context.Context, string) (string, error) {
		return rcFakeIssueJudgeAnswer, nil
	})
	target := rcIssueEvidenceTarget{Repo: "kai/tally", PRNumber: 7, HeadSHA: "aaa", BaseSHA: "bbb"}
	body, err := json.Marshal(rcIssueEvidenceBody(target, report))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"repo":"kai/tally","pr_number":7,"head_sha":"aaa","base_sha":"bbb","source":"review","criteria":[` +
		`{"issue":12,"key":"c1","result":"met","detail":"calc/calc.go changes Add.","judgments":2},` +
		`{"issue":12,"key":"c2","result":"unmet","detail":"calc/total.go skips the first element.","judgments":2},` +
		`{"issue":12,"key":"c3","result":"unsure","detail":"` + rcIssueJudgeNoAnswer + `"}]}`
	if string(body) != want {
		t.Errorf("body:\n%s\nwant:\n%s", body, want)
	}
}

func TestIssueEvidenceTargetFromEnv(t *testing.T) {
	t.Setenv("KAILAB_URL", "")
	t.Setenv("GITHUB_SERVER_URL", "http://kailab-control:8080/")
	t.Setenv("KAILAB_INGEST_SECRET", "s3cret")
	t.Setenv("GITHUB_REPOSITORY", "kai/tally")
	t.Setenv("GITHUB_PR_NUMBER", "7")
	t.Setenv("KAI_BASE_SHA", "")
	target := rcIssueEvidenceTargetFromEnv("head", "base")
	want := rcIssueEvidenceTarget{ServerURL: "http://kailab-control:8080", Secret: "s3cret", TokenFile: rcIngestTokenPath, Repo: "kai/tally", PRNumber: 7, HeadSHA: "head", BaseSHA: "base"}
	if target != want {
		t.Errorf("target = %+v, want %+v", target, want)
	}
	t.Setenv("KAILAB_URL", "https://kailab.example")
	t.Setenv("KAI_BASE_SHA", "jobbase")
	t.Setenv("GITHUB_PR_NUMBER", "")
	target = rcIssueEvidenceTargetFromEnv("head", "base")
	if target.ServerURL != "https://kailab.example" || target.BaseSHA != "jobbase" || target.PRNumber != 0 {
		t.Errorf("target = %+v", target)
	}
	if err := checkIssueEvidenceTarget(target); err == nil {
		t.Error("a job with no pull request number was accepted")
	}
}

// The job's ingest token goes beside the secret when the runner wrote one,
// read fresh on each attempt, and is left out when there is none.
func TestPostIssueEvidenceSendsTheIngestToken(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("kij_job.secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ file, want string }{
		"token written": {tokenFile, "kij_job.secret"},
		"no token":      {filepath.Join(t.TempDir(), "missing"), ""},
	} {
		serverURL, requests, _ := rcEvidenceServer(t, http.StatusOK, `{"results":[]}`)
		target := rcIssueEvidenceTarget{ServerURL: serverURL, Secret: "s3cret", TokenFile: c.file, Repo: "kai/tally", PRNumber: 7, HeadSHA: "aaa"}
		rcPostIssueEvidence(context.Background(), http.DefaultClient, target, rcTestIssueReport())
		got := requests()
		if len(got) != 1 {
			t.Fatalf("%s: %d posts, want 1", name, len(got))
		}
		if token := got[0].Header.Get("X-Kailab-Ingest-Token"); token != c.want {
			t.Errorf("%s: token header = %q, want %q", name, token, c.want)
		}
		if secret := got[0].Header.Get("X-Kailab-Ingest-Secret"); secret != "s3cret" {
			t.Errorf("%s: secret header = %q", name, secret)
		}
	}
}

func TestIngestURLAllowed(t *testing.T) {
	for serverURL, want := range map[string]bool{
		"https://kaicontext.com":                          true,
		"http://localhost:8080":                           true,
		"http://127.0.0.1:8080":                           true,
		"http://kailab-control:8080":                      true,
		"http://kailab-control.kai.svc:8080":              true,
		"http://kailab-control.kai.svc.cluster.local":     true,
		"http://evil.example.com":                         false,
		"http://evil.example.com/x.svc.cluster.local":     false,
		"http://kailab-control@evil.example.com":          false,
		"http://kailab-control.svc.cluster.local@evil.io": false,
		"ftp://kailab-control":                            false,
		"kailab-control:8080":                             false,
		"":                                                false,
	} {
		if got := rcIngestURLAllowed(serverURL); got != want {
			t.Errorf("%q: allowed = %v, want %v", serverURL, got, want)
		}
	}
}

// rcEvidenceServer is a control plane that records each evidence post and
// answers with status and reply.
func rcEvidenceServer(t *testing.T, status int, reply string) (serverURL string, requests func() []*http.Request, bodies func() []string) {
	t.Helper()
	var mu sync.Mutex
	var gotRequests []*http.Request
	var gotBodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading the post: %v", err)
		}
		mu.Lock()
		gotRequests = append(gotRequests, r)
		gotBodies = append(gotBodies, string(body))
		mu.Unlock()
		w.WriteHeader(status)
		if _, err := io.WriteString(w, reply); err != nil {
			t.Errorf("writing the reply: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	oldWait := rcIssueEvidenceRetryWait
	rcIssueEvidenceRetryWait = time.Millisecond
	t.Cleanup(func() { rcIssueEvidenceRetryWait = oldWait })
	return server.URL, func() []*http.Request {
			mu.Lock()
			defer mu.Unlock()
			return append([]*http.Request(nil), gotRequests...)
		}, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), gotBodies...)
		}
}

func rcTestIssueReport() *rcIssueCriteriaReport {
	return rcJudgeIssueCriteria(context.Background(), rcParseLinkedIssues(rcTestLinkedIssues), rcSeenChange("diff"), 1, func(context.Context, string) (string, error) {
		return rcFakeIssueJudgeAnswer, nil
	})
}

func TestPostIssueEvidence(t *testing.T) {
	serverURL, requests, bodies := rcEvidenceServer(t, http.StatusOK, `{"results":[
		{"issue":12,"key":"c1","status":"recorded","verdict":"verified"},
		{"issue":12,"key":"c2","status":"recorded","verdict":"broken"},
		{"issue":12,"key":"c3","status":"refused","error":"no such criterion"}]}`)
	target := rcIssueEvidenceTarget{ServerURL: serverURL, Secret: "s3cret", Repo: "kai/tally", PRNumber: 7, HeadSHA: "aaa", BaseSHA: "bbb"}
	outcome := rcPostIssueEvidence(context.Background(), http.DefaultClient, target, rcTestIssueReport())

	got := requests()
	if len(got) != 1 {
		t.Fatalf("%d posts, want 1", len(got))
	}
	if got[0].Method != http.MethodPost || got[0].URL.Path != "/-/analysis/issue-evidence" || got[0].Header.Get("X-Kailab-Ingest-Secret") != "s3cret" {
		t.Errorf("post = %s %s secret %q", got[0].Method, got[0].URL.Path, got[0].Header.Get("X-Kailab-Ingest-Secret"))
	}
	if !strings.Contains(bodies()[0], `"pr_number":7`) || !strings.Contains(bodies()[0], `"source":"review"`) {
		t.Errorf("body = %s", bodies()[0])
	}
	if outcome.Error != "" || outcome.Sent != 3 || outcome.Recorded != 2 || len(outcome.Refused) != 1 || outcome.Refused[0].Key != "c3" {
		t.Errorf("outcome = %+v", outcome)
	}
	var log bytes.Buffer
	rcLogIssueEvidence(&log, outcome)
	if !strings.Contains(log.String(), "recorded for 2 of 3") || !strings.Contains(log.String(), "kai#12 c3 refused: no such criterion") {
		t.Errorf("log = %q", log.String())
	}
}

func TestFailedIssueEvidencePostIsReportedNotFatal(t *testing.T) {
	t.Run("5xx is retried, then reported", func(t *testing.T) {
		serverURL, requests, _ := rcEvidenceServer(t, http.StatusServiceUnavailable, "down")
		target := rcIssueEvidenceTarget{ServerURL: serverURL, Repo: "kai/tally", PRNumber: 7, HeadSHA: "aaa"}
		outcome := rcPostIssueEvidence(context.Background(), http.DefaultClient, target, rcTestIssueReport())
		if len(requests()) != rcIssueEvidenceAttempts {
			t.Errorf("%d posts, want %d", len(requests()), rcIssueEvidenceAttempts)
		}
		if outcome == nil || !strings.Contains(outcome.Error, "503") || outcome.Recorded != 0 {
			t.Errorf("outcome = %+v", outcome)
		}
		var log bytes.Buffer
		rcLogIssueEvidence(&log, outcome)
		if !strings.Contains(log.String(), "NOT recorded") {
			t.Errorf("log = %q", log.String())
		}
	})
	t.Run("a refused secret is not retried", func(t *testing.T) {
		serverURL, requests, _ := rcEvidenceServer(t, http.StatusUnauthorized, `{"error":"ingest secret required"}`)
		target := rcIssueEvidenceTarget{ServerURL: serverURL, Repo: "kai/tally", PRNumber: 7, HeadSHA: "aaa"}
		outcome := rcPostIssueEvidence(context.Background(), http.DefaultClient, target, rcTestIssueReport())
		if len(requests()) != 1 || !strings.Contains(outcome.Error, "401") {
			t.Errorf("%d posts, outcome %+v", len(requests()), outcome)
		}
	})
	t.Run("the secret never leaves the cluster in plaintext", func(t *testing.T) {
		target := rcIssueEvidenceTarget{ServerURL: "http://evil.example.com", Secret: "s3cret", Repo: "kai/tally", PRNumber: 7, HeadSHA: "aaa"}
		outcome := rcPostIssueEvidence(context.Background(), http.DefaultClient, target, rcTestIssueReport())
		if !strings.Contains(outcome.Error, "refusing") || strings.Contains(outcome.Error, "s3cret") {
			t.Errorf("outcome = %+v", outcome)
		}
	})
	t.Run("nothing judged, nothing sent", func(t *testing.T) {
		report := rcJudgeIssueCriteria(context.Background(), rcParseLinkedIssues(rcTestLinkedIssues), rcSeenChange("diff"), 1, func(context.Context, string) (string, error) {
			return "", errors.New("down")
		})
		if outcome := rcPostIssueEvidence(context.Background(), http.DefaultClient, rcIssueEvidenceTarget{}, report); outcome != nil {
			t.Errorf("outcome = %+v, want nil", outcome)
		}
	})
}

// rcFakeIssueBundle is the part of a bundle the linked-issue tests read.
type rcFakeIssueBundle struct {
	rcFakeBundle
	IssueCriteria *rcIssueCriteriaReport `json:"issueCriteria"`
}

// rcFakeLinkedReview runs a whole grounded review of a pull request linked to
// issue 12, against a control plane answering the evidence post with status.
func rcFakeLinkedReview(t *testing.T, scenario rcFakeScenario, status int, reply string) (bundle rcFakeIssueBundle, calls []rcFakeCall, posts []string, err error) {
	t.Helper()
	models := newRcFakeModelServer(t, scenario)
	models.root = rcFakeRepo(t)
	set := rcTestSets[0]
	rcFakeReviewEnv(t, models, set.stages[rcStageMain], set.stages)
	t.Setenv("KAI_REVIEW_FALLBACK_MODELS", strings.Join(set.backups, ","))
	t.Setenv("KAI_REVIEW_SUMMARY_MODEL", set.summary)
	t.Setenv("KAI_REVIEW_PARTIAL", "record")
	serverURL, _, bodies := rcEvidenceServer(t, status, reply)
	t.Setenv("KAI_LINKED_ISSUES", rcTestLinkedIssues)
	t.Setenv("KAILAB_URL", serverURL)
	t.Setenv("KAILAB_INGEST_SECRET", "s3cret")
	t.Setenv("GITHUB_REPOSITORY", "kai/tally")
	t.Setenv("GITHUB_PR_NUMBER", "7")
	out, err := rcFakeRunReview(t)
	if strings.TrimSpace(out) != "" {
		if jsonErr := json.Unmarshal([]byte(out), &bundle); jsonErr != nil {
			t.Fatalf("bundle: %v\n%s", jsonErr, out)
		}
	}
	return bundle, models.Calls(), bodies(), err
}

func TestReviewOfLinkedPullRequestReportsIssueCriteria(t *testing.T) {
	bundle, calls, posts, err := rcFakeLinkedReview(t, rcFakeScenario{Main: "review"}, http.StatusOK, `{"results":[
		{"issue":12,"key":"c1","status":"recorded"},{"issue":12,"key":"c2","status":"recorded"},{"issue":12,"key":"c3","status":"recorded"}]}`)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	judgeCalls := 0
	for _, call := range calls {
		if call.Step == rcFakeIssueJudge {
			judgeCalls++
		}
	}
	if judgeCalls != rcIssueJudgeAgreeingRuns {
		t.Errorf("the judge was called %d times, want %d", judgeCalls, rcIssueJudgeAgreeingRuns)
	}
	if !bundle.FindsTheBugs() {
		t.Error("the review no longer publishes the seeded bugs")
	}
	if strings.Contains(bundle.Review, "Issue criteria") {
		t.Error("the section was written into the review prose, which kai-server reads its summary from")
	}
	report := bundle.IssueCriteria
	if report == nil || !strings.Contains(report.Section, "- Covered: `c1`") {
		t.Fatalf("issueCriteria = %+v", report)
	}
	if report.Manifest == nil || len(report.Manifest.Files) != 2 || len(report.Manifest.HeadSHA) != 40 || len(report.Runs) != rcIssueJudgeAgreeingRuns {
		t.Errorf("the bundle does not say what each run of the judge was shown: %+v %+v", report.Manifest, report.Runs)
	}
	if report.Evidence == nil || report.Evidence.Recorded != 3 || report.Evidence.Error != "" {
		t.Errorf("evidence = %+v", report.Evidence)
	}
	if len(posts) != 1 {
		t.Fatalf("%d evidence posts, want 1", len(posts))
	}
	var sent rcIssueEvidenceRequest
	if err := json.Unmarshal([]byte(posts[0]), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Repo != "kai/tally" || sent.PRNumber != 7 || len(sent.HeadSHA) != 40 || sent.Source != "review" || len(sent.Criteria) != 3 {
		t.Errorf("sent = %+v", sent)
	}
	for _, criterion := range sent.Criteria {
		if criterion.Result == rcEvidenceMet && criterion.Judgments < 2 {
			t.Errorf("met sent with %d judgment(s), want at least 2: %+v", criterion.Judgments, criterion)
		}
	}
}

func TestFailedEvidencePostDoesNotFailTheReview(t *testing.T) {
	bundle, _, posts, err := rcFakeLinkedReview(t, rcFakeScenario{Main: "review"}, http.StatusInternalServerError, "boom")
	if err != nil {
		t.Fatalf("the review failed because the evidence post did: %v", err)
	}
	if len(posts) != rcIssueEvidenceAttempts {
		t.Errorf("%d evidence posts, want %d", len(posts), rcIssueEvidenceAttempts)
	}
	if !bundle.FindsTheBugs() || bundle.Incomplete {
		t.Errorf("the review changed: incomplete=%v risks=%v", bundle.Incomplete, bundle.Intent.Risks)
	}
	if bundle.IssueCriteria == nil || bundle.IssueCriteria.Evidence == nil || !strings.Contains(bundle.IssueCriteria.Evidence.Error, "500") {
		t.Errorf("issueCriteria = %+v", bundle.IssueCriteria)
	}
}

func TestIncompleteLinkedReviewDoesNotPostIssueEvidence(t *testing.T) {
	scenario := rcFakeScenario{Main: "prose", Conclusion: "stray"}
	bundle, _, posts, err := rcFakeLinkedReview(t, scenario, http.StatusOK, `{"results":[]}`)
	if !errors.Is(err, rcErrIncompleteReview) || !bundle.Incomplete {
		t.Fatalf("incomplete review: incomplete=%v, error=%v", bundle.Incomplete, err)
	}
	if bundle.IssueCriteria != nil || len(posts) != 0 {
		t.Errorf("incomplete review produced issue criteria or sent evidence: criteria=%+v, posts=%d", bundle.IssueCriteria, len(posts))
	}
}
