package main

import (
	"context"
	"strings"
	"testing"

	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"
)

// A task runs on its own system prompt and user turn, and its answer comes
// back as written, marked with the task's name.
func TestReviewAnswerRunsATask(t *testing.T) {
	hash := answerTestRepo(t)
	var requests []provider.Request
	prov := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		requests = append(requests, req)
		return answerText("MATCH: 2\nREAL: yes\n---\nThe guard is skipped.\n\nSTANCE: withdrawn\n"), nil
	}}
	input := rcAnswerInput{
		Task: "miss", System: "You look into your own review.", Question: "CLAIM: you missed the guard.",
		MaxTokens: 3000, Head: hash,
	}
	output, err := rcAnswerFinding(context.Background(), prov, "test-model", rcNewRepo("", hash, hash), input)
	if err != nil {
		t.Fatal(err)
	}
	if output.Stance != "task:miss" {
		t.Errorf("stance = %q", output.Stance)
	}
	// Nothing is taken off the answer: the control plane parses it.
	if !strings.HasPrefix(output.Answer, "MATCH: 2") || !strings.Contains(output.Answer, "STANCE: withdrawn") {
		t.Errorf("answer = %q", output.Answer)
	}
	request := requests[0]
	if request.System != "You look into your own review." || request.MaxTokens < 3000 || len(request.Tools) != 2 {
		t.Errorf("request system %q, max tokens %d, %d tools", request.System, request.MaxTokens, len(request.Tools))
	}
	if turn := request.Messages[0].Parts[0].(message.TextContent).Text; turn != "CLAIM: you missed the guard." {
		t.Errorf("user turn = %q", turn)
	}
}

// A task that asks for no lookups gets no tools, and a call the model makes
// anyway is refused.
func TestReviewAnswerTaskWithoutLookups(t *testing.T) {
	hash := answerTestRepo(t)
	calls := 0
	prov := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		calls++
		if len(req.Tools) != 0 {
			t.Errorf("call %d was offered %d tools", calls, len(req.Tools))
		}
		if calls == 1 {
			return provider.Response{Parts: []message.ContentPart{message.ToolCall{ID: "v1", Name: "kai_view", Input: `{"file_path":"guard.go"}`}}}, nil
		}
		refused := req.Messages[2].Parts[0].(message.ToolResult)
		if !refused.IsError {
			t.Errorf("the lookup was not refused: %+v", refused)
		}
		return answerText(`{"points": []}`), nil
	}}
	input := rcAnswerInput{Task: "summary", System: "Rewrite.", Question: "SUMMARY: {}", NoLookups: true, Head: hash}
	output, err := rcAnswerFinding(context.Background(), prov, "test-model", rcNewRepo("", hash, hash), input)
	if err != nil {
		t.Fatal(err)
	}
	if output.Answer != `{"points": []}` || output.Stance != "task:summary" || output.Lookups != 0 {
		t.Errorf("output = %+v", output)
	}
}

func TestAnswerTaskSettingsAndValidation(t *testing.T) {
	reply := rcAnswerSettingsFor(rcAnswerInput{Question: "q", Finding: "f"})
	if reply.system != rcAnswerSystem || reply.maxTokens != rcAnswerMaxTokens || !reply.lookups || reply.timeout != rcAnswerTimeout {
		t.Errorf("a reply's settings changed: %+v", reply)
	}
	for asked, want := range map[int]int{0: rcAnswerMaxTokens, 3000: 3000, 1 << 20: rcAnswerTaskMaxTokens} {
		if got := rcAnswerSettingsFor(rcAnswerInput{Task: "summary", MaxTokens: asked}).maxTokens; got != want {
			t.Errorf("max tokens for %d = %d, want %d", asked, got, want)
		}
	}
	for name, input := range map[string]rcAnswerInput{
		"a bad name":  {Task: "Summary; rm", System: "s", Question: "q"},
		"no system":   {Task: "summary", Question: "q"},
		"no question": {Task: "summary", System: "s"},
	} {
		if rcValidateAnswerTask(input) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := rcValidateAnswerTask(rcAnswerInput{Task: "miss", System: "s", Question: "q"}); err != nil {
		t.Errorf("a good task was refused: %v", err)
	}
	if _, err := rcAnswerTaskPrompt(rcAnswerInput{Task: "miss", Question: strings.Repeat("x", rcAnswerTaskInputLimit+1)}); err == nil {
		t.Error("an input over the limit was accepted")
	}
	if _, err := rcAnswerTaskPrompt(rcAnswerInput{Task: "miss", Question: strings.Repeat("x", rcAnswerTaskInputLimit)}); err != nil {
		t.Errorf("an input exactly at the limit was refused: %v", err)
	}
	// A task has its own, longer time limit, and its lookups can be off.
	task := rcAnswerSettingsFor(rcAnswerInput{Task: "summary", System: "s", NoLookups: true})
	if task.timeout != rcAnswerTaskTimeout || task.timeout <= rcAnswerTimeout || task.lookups || task.system != "s" {
		t.Errorf("a task's settings: %+v", task)
	}
	// The command accepts a task with no finding, and still refuses a reply
	// without one.
	if err := rcValidateAnswerInput(rcAnswerInput{Task: "miss", System: "s", Question: "q"}); err != nil {
		t.Errorf("a task with no finding was refused: %v", err)
	}
	if rcValidateAnswerInput(rcAnswerInput{Question: "q"}) == nil {
		t.Error("a reply with no finding was accepted")
	}
	if err := rcValidateAnswerInput(rcAnswerInput{Question: "q", Finding: "f"}); err != nil {
		t.Errorf("a reply was refused: %v", err)
	}
}
