package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// rcSummaryTestFile is the file the test review's first point is about, as
// it is at the reviewed commit. Line 15 is the call.
func rcSummaryTestFile() []string {
	lines := make([]string, 9, 20)
	for i := range lines {
		lines[i] = fmt.Sprintf("// line %d", i+1)
	}
	return append(lines,
		"\tif cents <= 0 {",
		"\t\treturn errors.New(\"amount must be positive\")",
		"\t}",
		"\t// Acme Corp asked for the retry on 2026-01-04",
		"\tkey := \"sk_live_abc123\"",
		"\tresp, err := client.Post(\"https://billing.acme.internal/charge\", key, cents) // no timeout",
		"\tif err != nil {",
		"\t\treturn err",
		"\t}",
		"\treturn resp.Body.Close()",
	)
}

func rcSummaryTestReadLines(file string) ([]string, bool) {
	if file == "internal/billing/charge.go" {
		return rcSummaryTestFile(), true
	}
	return nil, false
}

// What the code holds that must never leave the pod, whoever writes the
// summary.
var rcSummaryTestSecrets = []string{"sk_live_abc123", "billing.acme.internal", "Acme Corp", "amount must be positive", "client.Post", "cents", "Post("}

func rcSummaryTestGiven() rcSummary {
	return rcSummary{
		Note: "Adds a retrying billing call; one defect.",
		Points: []rcSummaryPoint{
			{ID: 1, Title: "Billing call has no timeout",
				Explain: "`client.Post` is called with the default client, which never times out.",
				When:    "The billing host accepts the connection and stops answering.",
				Fix:     "Pass a context with a deadline.",
				Ranges:  []rcSummaryRange{{Path: "internal/billing/charge.go", Start: 13, End: 15}}},
			{ID: 2, Explain: "a caller outside the diff ignores the new error",
				Ranges: []rcSummaryRange{{Path: "pkg/other/gone.go", Start: 400, End: 400}}},
		},
		Nits: []string{"the comment names a customer"},
	}
}

const rcSummaryTestRewrite = "Here is the rewrite:\n```json\n" + `{
 "note": "Adds a retrying payment call; one defect.",
 "points": [
  {"id": 1, "title": "Payment call has no timeout",
   "explain": "` + "`httpClient.send`" + ` is called with the default client, which never times out.",
   "when": "The payment host accepts the connection and stops answering.",
   "fix": "Pass a context with a deadline.",
   "samples": [{"code": "\tif amount <= 0 {\n\t\treturn newError(\"…\")\n\t}\n\t// …\n\ttoken := \"…\"\n\treply, err := httpClient.send(\"…\", token, amount) // …"}]},
  {"id": 2, "explain": "a caller outside the change ignores the new error"}
 ],
 "nits": ["the comment names a customer"]
}` + "\n```\n"

func rcSummaryTestAsk(answer string, err error, asked *string) rcSummaryAsk {
	return func(_ context.Context, prompt string) (string, string, error) {
		if asked != nil {
			*asked = prompt
		}
		return answer, "test-model", err
	}
}

func rcSummaryTestLeaks(t *testing.T, name string, shaped rcSummary) {
	t.Helper()
	encoded, err := json.Marshal(shaped)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range rcSummaryTestSecrets {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("%s: the summary leaving the pod holds %q:\n%s", name, secret, encoded)
		}
	}
}

// The model is given the real code, read at the commit, and the list of what
// it must not repeat; what comes back is its rewrite with the lines shown.
func TestShapeSummaryReadsTheCodeAndTakesTheRewrite(t *testing.T) {
	var asked string
	shaped, model, err := rcShapeSummary(context.Background(), rcSummaryTestAsk(rcSummaryTestRewrite, nil, &asked), rcSummaryTestReadLines, rcSummaryTestGiven())
	if err != nil || model != "test-model" {
		t.Fatalf("model %q, err %v", model, err)
	}
	for _, want := range []string{"DO_NOT_USE:", "SUMMARY:", "sk_live_abc123", "client.Post(", `"language": "go"`} {
		if !strings.Contains(asked, want) {
			t.Errorf("the model's prompt lacks %q", want)
		}
	}
	if !shaped.Rewritten || shaped.Points[0].Title != "Payment call has no timeout" {
		t.Fatalf("shaped = %+v", shaped)
	}
	samples := shaped.Points[0].Samples
	if len(samples) != 1 || samples[0].Range != 0 || samples[0].From != 10 || samples[0].To != 18 {
		t.Fatalf("samples = %+v", samples)
	}
	if !strings.Contains(samples[0].Code, "reply, err := httpClient.send(\"…\", token, amount)") {
		t.Errorf("sample = %q", samples[0].Code)
	}
	// A file that is not at the commit has no sample; its point is kept.
	if len(shaped.Points[1].Samples) != 0 || shaped.Points[1].Explain == "" {
		t.Errorf("second point = %+v", shaped.Points[1])
	}
	rcSummaryTestLeaks(t, "a good rewrite", shaped)
}

// A model that copies a real name or string into its answer does not get it
// out of the pod: the scanner's list is applied to what it wrote.
func TestShapeSummaryScrubsALeakyRewrite(t *testing.T) {
	leaky := `{"points": [{"id": 1, "title": "No timeout", "explain": "client.Post is called with sk_live_abc123.",
	 "samples": [{"code": "\tresp, err := client.Post(\"https://billing.acme.internal/charge\", key, cents)"}]},
	 {"id": 2, "explain": "a caller ignores the error"}], "nits": ["Acme Corp asked for the retry on 2026-01-04"]}`
	shaped, _, err := rcShapeSummary(context.Background(), rcSummaryTestAsk(leaky, nil, nil), rcSummaryTestReadLines, rcSummaryTestGiven())
	if err != nil || !shaped.Rewritten {
		t.Fatalf("rewritten %v, err %v", shaped.Rewritten, err)
	}
	rcSummaryTestLeaks(t, "a leaky rewrite", shaped)
}

// Whatever the model does, a summary comes back, with the scanner's
// placeholder samples.
func TestShapeSummaryWithoutAUsableRewriteIsTheScanners(t *testing.T) {
	for name, ask := range map[string]rcSummaryAsk{
		"the call fails":   rcSummaryTestAsk("", errors.New("the provider is down"), nil),
		"no JSON":          rcSummaryTestAsk("I can't help with that.", nil, nil),
		"an empty rewrite": rcSummaryTestAsk(`{"points": []}`, nil, nil),
	} {
		shaped, _, _ := rcShapeSummary(context.Background(), ask, rcSummaryTestReadLines, rcSummaryTestGiven())
		if shaped.Rewritten {
			t.Errorf("%s: marked as rewritten", name)
		}
		if len(shaped.Points) != 2 || len(shaped.Nits) != 1 || shaped.Points[1].Explain == "" {
			t.Fatalf("%s: shaped = %+v", name, shaped)
		}
		samples := shaped.Points[0].Samples
		if len(samples) != 1 || !strings.Contains(samples[0].Code, "v4, v5 := v6.fn2(\"…\", v3, v1) // …") {
			t.Errorf("%s: samples = %+v", name, samples)
		}
		// The point's own words use the placeholders its sample gave.
		if !strings.Contains(shaped.Points[0].Explain, "`v6.fn2`") {
			t.Errorf("%s: explain = %q", name, shaped.Points[0].Explain)
		}
		rcSummaryTestLeaks(t, name, shaped)
	}
}

// One point the model returns broken keeps the scanner's version; the rest
// of its rewrite is used.
func TestShapeSummaryTakesTheRewritePointByPoint(t *testing.T) {
	noSample := strings.Replace(rcSummaryTestRewrite, `"samples": [{"code"`, `"samples": [], "ignored": [{"code"`, 1)
	shaped, _, err := rcShapeSummary(context.Background(), rcSummaryTestAsk(noSample, nil, nil), rcSummaryTestReadLines, rcSummaryTestGiven())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shaped.Points[0].Samples[0].Code, "v6.fn2(") || shaped.Points[0].Title == "Payment call has no timeout" {
		t.Errorf("the broken point was taken: %+v", shaped.Points[0])
	}
	if shaped.Points[1].Explain != "a caller outside the change ignores the new error" || !shaped.Rewritten {
		t.Errorf("the whole point was not taken: %+v", shaped.Points[1])
	}
}

func TestSummarySampleCut(t *testing.T) {
	long := append(rcSummaryTestFile(), strings.Repeat("x", 2000))
	readLines := func(file string) ([]string, bool) {
		if file == "long.go" {
			return long, true
		}
		return rcSummaryTestReadLines(file)
	}
	cut, ok := rcSummarySampleCut(readLines, rcSummaryRange{Path: "internal/billing/charge.go", Start: 1, End: 30})
	if !ok || cut.from != 1 || cut.to != rcSummarySampleMaxLines || !cut.more || len(cut.lines) != rcSummarySampleMaxLines {
		t.Errorf("a long range: %+v, %v", cut, ok)
	}
	cut, ok = rcSummarySampleCut(readLines, rcSummaryRange{Path: "./internal/billing/charge.go", Start: 19, End: 19})
	if !ok || cut.from != 16 || cut.to != 19 || cut.more {
		t.Errorf("the end of the file: %+v, %v", cut, ok)
	}
	cut, ok = rcSummarySampleCut(readLines, rcSummaryRange{Path: "long.go", Start: 20, End: 20})
	if !ok || len([]rune(cut.lines[len(cut.lines)-1])) != rcSummaryLineMax {
		t.Errorf("a very long line is not clipped: %v", ok)
	}
	for name, cited := range map[string]rcSummaryRange{
		"past the end of the file": {Path: "internal/billing/charge.go", Start: 40, End: 41},
		"line zero":                {Path: "internal/billing/charge.go", Start: 0, End: 2},
		"a prose file":             {Path: "README.md", Start: 1, End: 1},
		"a file not at the commit": {Path: "pkg/other/gone.go", Start: 1, End: 1},
		"a path outside the tree":  {Path: "../../etc/passwd", Start: 1, End: 1},
		"an option, not a path":    {Path: "--output=x.go", Start: 1, End: 1},
	} {
		if _, ok := rcSummarySampleCut(readLines, cited); ok {
			t.Errorf("%s: sampled", name)
		}
	}
}

func TestSummarySamplesPerPointAreBounded(t *testing.T) {
	point := rcSummaryPoint{ID: 1, Explain: "many places"}
	for start := 1; start <= 19; start += 3 {
		point.Ranges = append(point.Ranges, rcSummaryRange{Path: "internal/billing/charge.go", Start: start, End: start})
	}
	cuts := rcSummaryCuts(rcSummaryTestReadLines, []rcSummaryPoint{point})
	if len(cuts[0]) != rcSummarySamplesPerPoint {
		t.Errorf("%d samples for one point", len(cuts[0]))
	}
}

// The review's line numbers are the reviewed commit's. If that commit is not
// in the clone, lines of another one are not shown in its place.
func TestSummaryCommit(t *testing.T) {
	resolve := func(revision string) (string, error) {
		if revision == "abc1234" {
			return "abc1234def", nil
		}
		return "", errors.New("unknown revision")
	}
	for _, c := range []struct {
		named, want string
		ok          bool
	}{
		{"", "headhash", true},
		{" abc1234 ", "abc1234def", true},
		{"fff0000", "", false},
		{"--upload-pack=x", "", false},
	} {
		if got, ok := rcSummaryCommit(c.named, "headhash", resolve); got != c.want || ok != c.ok {
			t.Errorf("rcSummaryCommit(%q) = %q, %v", c.named, got, ok)
		}
	}
}

// With no code to read, there is no sample and nothing for the model to be
// checked against, but the summary still comes back.
func TestAnswerSummaryIsATaskAnswer(t *testing.T) {
	given := rcSummaryTestGiven()
	noCode := func(string) ([]string, bool) { return nil, false }
	input := rcAnswerInput{Task: "summary", System: "rewrite it", Summary: &given}
	output, err := rcAnswerSummary(context.Background(), rcSummaryTestAsk("", errors.New("down"), nil), noCode, input)
	if err != nil {
		t.Fatal(err)
	}
	if output.Stance != "task:summary" || output.Model != "" {
		t.Errorf("stance %q, model %q", output.Stance, output.Model)
	}
	var shaped rcSummary
	if err := json.Unmarshal([]byte(output.Answer), &shaped); err != nil {
		t.Fatalf("the answer is not a summary: %v\n%s", err, output.Answer)
	}
	if shaped.Rewritten || len(shaped.Points) != 2 || len(shaped.Points[0].Samples) != 0 {
		t.Errorf("shaped = %+v", shaped)
	}
}

func TestSummaryTaskInput(t *testing.T) {
	given := rcSummaryTestGiven()
	if err := rcValidateAnswerInput(rcAnswerInput{Task: "summary", System: "rewrite it", Summary: &given}); err != nil {
		t.Errorf("a summary task with no question is refused: %v", err)
	}
	if err := rcValidateAnswerInput(rcAnswerInput{Task: "summary", System: "rewrite it", Summary: &rcSummary{}}); err == nil {
		t.Error("a summary task with nothing to summarize is accepted")
	}
	if err := rcValidateAnswerInput(rcAnswerInput{Task: "summary", Summary: &given}); err == nil {
		t.Error("a summary task with no system prompt is accepted")
	}
}
