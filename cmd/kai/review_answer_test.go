package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"
)

// answerTestRepo makes a one-commit repository holding guard.go and returns
// the commit's hash, with the process inside it for the test's duration.
func answerTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "guard.go"), []byte("package guard\n\nfunc Validate(n int) bool { return n < 65536 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "."},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "guard"},
	} {
		gitCmd := exec.Command("git", args...)
		gitCmd.Dir = dir
		if out, err := gitCmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Chdir(dir)
	hashOut, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(hashOut))
}

func answerText(text string) provider.Response {
	return provider.Response{Parts: []message.ContentPart{message.TextContent{Text: text}}}
}

func TestReviewAnswerReadsTheCommitThenAnswers(t *testing.T) {
	hash := answerTestRepo(t)
	var requests []provider.Request
	prov := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		requests = append(requests, req)
		if len(requests) == 1 {
			return provider.Response{Parts: []message.ContentPart{message.ToolCall{ID: "v1", Name: "kai_view", Input: `{"file_path":"guard.go"}`}}}, nil
		}
		return answerText("You're right: `Validate` in `guard.go:3` already bounds it.\n\nSTANCE: withdrawn\n"), nil
	}}
	input := rcAnswerInput{
		Question: "False positive: Validate already rejects values over 16 bits.",
		Author:   "mattia",
		Finding:  "n can overflow a u16 downstream.",
		File:     "use.go", Line: 12,
		Thread: []rcAnswerMessage{{Author: "kai", Body: "n can overflow a u16 downstream."}},
		Head:   hash,
	}
	output, err := rcAnswerFinding(context.Background(), prov, "test-model", rcNewRepo("", hash, hash), input)
	if err != nil {
		t.Fatal(err)
	}
	if output.Stance != rcAnswerWithdrawn || output.Lookups != 1 || output.Model != "test-model" {
		t.Fatalf("output = %+v", output)
	}
	if strings.Contains(output.Answer, "STANCE") || !strings.Contains(output.Answer, "guard.go:3") {
		t.Fatalf("answer = %q", output.Answer)
	}
	if len(requests) != 2 {
		t.Fatalf("%d model calls, want 2", len(requests))
	}
	first := requests[0].Messages[0].Parts[0].(message.TextContent).Text
	for _, want := range []string{"use.go:12", "n can overflow", "from mattia", "False positive"} {
		if !strings.Contains(first, want) {
			t.Errorf("prompt lacks %q:\n%s", want, first)
		}
	}
	// The second call carries what the lookup read from the commit.
	result := requests[1].Messages[2].Parts[0].(message.ToolResult)
	if result.IsError || !strings.Contains(result.Content, "func Validate") {
		t.Fatalf("lookup result = %+v", result)
	}
}

func TestReviewAnswerUsesConfiguredEffortAndReportsTheFallbackModel(t *testing.T) {
	hash := answerTestRepo(t)
	t.Setenv("KAI_REVIEW_REASONING_EFFORT", "low")
	t.Setenv("KAI_REVIEW_FALLBACK_MODELS", "backup-model")
	var requests []provider.Request
	prov := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		requests = append(requests, req)
		if req.Model == "primary-model" {
			return provider.Response{}, nil // empty twice, then use the set backup
		}
		return answerText("It holds.\nSTANCE: stands"), nil
	}}
	output, err := rcAnswerFinding(context.Background(), prov, "primary-model", rcNewRepo("", hash, hash), rcAnswerInput{
		Question: "why?", Finding: "f", Head: hash,
	})
	if err != nil {
		t.Fatal(err)
	}
	if output.Model != "backup-model" {
		t.Fatalf("model = %q, want the model that answered", output.Model)
	}
	if len(requests) != 3 {
		t.Fatalf("requests = %d, want two primary attempts and one backup", len(requests))
	}
	for _, req := range requests {
		if req.ReasoningEffort != "low" || req.MaxTokens != rcReasoningMinTokens {
			t.Errorf("request effort/limit = %q/%d, want low/%d", req.ReasoningEffort, req.MaxTokens, rcReasoningMinTokens)
		}
	}
}

func TestReviewAnswerBaseMustBeACommit(t *testing.T) {
	hash := answerTestRepo(t)
	got, err := rcAnswerBaseCommit(hash)
	if err != nil || got != hash {
		t.Fatalf("valid base = %q, %v; want %q", got, err, hash)
	}
	if _, err := rcAnswerBaseCommit("--output=/tmp/kai-review-answer-test"); err == nil {
		t.Fatal("option-like base was accepted")
	}
}

func TestReviewAnswerStopsLookupsAtTheLimit(t *testing.T) {
	hash := answerTestRepo(t)
	calls := 0
	prov := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		calls++
		if calls > rcAnswerMaxLookups && len(req.Tools) != 0 {
			t.Errorf("call %d still offers tools", calls)
		}
		if calls <= rcAnswerMaxLookups+1 {
			return provider.Response{Parts: []message.ContentPart{message.ToolCall{ID: "g", Name: "kai_grep", Input: `{"query":"Validate"}`}}}, nil
		}
		return answerText("It holds.\nSTANCE: stands"), nil
	}}
	output, err := rcAnswerFinding(context.Background(), prov, "m", rcNewRepo("", hash, hash), rcAnswerInput{Question: "why?", Finding: "f", Head: hash})
	if err != nil {
		t.Fatal(err)
	}
	if output.Lookups != rcAnswerMaxLookups || output.Stance != rcAnswerStands {
		t.Fatalf("output = %+v", output)
	}
}

func TestReviewAnswerRefusesWhatItCannotPost(t *testing.T) {
	hash := answerTestRepo(t)
	repo := rcNewRepo("", hash, hash)
	input := rcAnswerInput{Question: "why?", Finding: "f", Head: hash}

	cutOff := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		return provider.Response{FinishReason: message.FinishReasonMaxTokens, Parts: []message.ContentPart{message.TextContent{Text: "It holds beca"}}}, nil
	}}
	if _, err := rcAnswerFinding(context.Background(), cutOff, "m", repo, input); err == nil || !strings.Contains(err.Error(), "cut off") {
		t.Errorf("a cut-off answer: err = %v", err)
	}

	empty := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		return answerText("STANCE: stands"), nil
	}}
	if _, err := rcAnswerFinding(context.Background(), empty, "m", repo, input); err == nil {
		t.Error("an answer that is only a stance line was accepted")
	}

	tooLong := input
	tooLong.Question = strings.Repeat("x", rcAnswerInputLimit)
	never := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) {
		t.Error("the model was called with an input over the limit")
		return provider.Response{}, nil
	}}
	if _, err := rcAnswerFinding(context.Background(), never, "m", repo, tooLong); err == nil {
		t.Error("an input over the limit was accepted")
	}
}

func TestSplitStance(t *testing.T) {
	cases := []struct{ reply, answer, stance string }{
		{"It holds.\n\nSTANCE: stands", "It holds.", rcAnswerStands},
		{"You're right.\nstance: Withdrawn  \n", "You're right.", rcAnswerWithdrawn},
		{"No stance line here.", "No stance line here.", rcAnswerUnsure},
		// Only the last line counts: text quoting the format is not a verdict.
		{"STANCE: stands\nOn reflection, no.\nSTANCE: withdrawn", "STANCE: stands\nOn reflection, no.", rcAnswerWithdrawn},
		{"The STANCE: stands text inline is not a line.", "The STANCE: stands text inline is not a line.", rcAnswerUnsure},
	}
	for _, tc := range cases {
		answer, stance := rcSplitStance(tc.reply)
		if answer != tc.answer || stance != tc.stance {
			t.Errorf("rcSplitStance(%q) = %q, %q; want %q, %q", tc.reply, answer, stance, tc.answer, tc.stance)
		}
	}
}
