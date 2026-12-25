package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kaicontext/kai-engine/agent"
	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"
)

// rcOfferedTools is the set of tool names a request offers the model.
func rcOfferedTools(req provider.Request) map[string]bool {
	out := map[string]bool{}
	for _, tl := range req.Tools {
		out[tl.Name] = true
	}
	return out
}

func rcToolCall(id, name, input string) message.ContentPart {
	return message.ToolCall{ID: id, Name: name, Input: input, Type: "function", Finished: true}
}

// A deep local review, end to end on a stand-in for the API. The model asks
// for every browser tool by name: none is offered, none runs, and nothing
// reaches the debugger or the Chrome they would use. The tools a review reads
// code with are offered and answer.
func TestLocalDeepReviewHasNoBrowserTools(t *testing.T) {
	t.Setenv("KAI_TELEMETRY", "0")
	rcFakeRepo(t)

	// What a browser tool would touch if one ran.
	var debuggerHits atomic.Int32
	debugger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		debuggerHits.Add(1)
		fmt.Fprint(w, "[]")
	}))
	defer debugger.Close()
	port := debugger.URL[strings.LastIndex(debugger.URL, ":")+1:]
	launched := filepath.Join(t.TempDir(), "launched")
	chrome := filepath.Join(t.TempDir(), "chrome")
	if err := os.WriteFile(chrome, []byte("#!/bin/sh\necho x >> '"+launched+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KAI_CHROME_BIN", chrome)

	browserCalls := []message.ContentPart{
		rcToolCall("b1", "kai_browse", `{"action":"navigate","url":"http://127.0.0.1:`+port+`/","port":`+port+`}`),
		rcToolCall("b2", "kai_browse", `{"action":"click","x":1,"y":1,"port":`+port+`}`),
		rcToolCall("b3", "kai_browse", `{"action":"type","text":"x","port":`+port+`}`),
		rcToolCall("b4", "kai_read_page", `{"port":`+port+`}`),
		rcToolCall("b5", "kai_console", `{"port":`+port+`,"duration_ms":1}`),
		rcToolCall("b6", "kai_screenshot", `{"attach":true,"attach_port":`+port+`}`),
	}
	codeCalls := []message.ContentPart{
		rcToolCall("c1", "kai_view", `{"file_path":"calc/calc.go"}`),
		rcToolCall("c2", "kai_view", `{"file_path":"calc/total.go"}`),
		rcToolCall("c3", "kai_grep", `{"query":"Total"}`),
		rcToolCall("c4", "kai_callers", `{"symbol":"Add"}`),
	}
	turns := 0
	results := map[string]message.ToolResult{}
	fake := &fakeModels{}
	fake.reply = func(req provider.Request, _ int) (provider.Response, error) {
		offered := rcOfferedTools(req)
		for _, name := range rcLocalBrowserTools {
			if offered[name] {
				t.Errorf("the review offers the model %s", name)
			}
		}
		if !offered["kai_view"] {
			return rcTextReply(rcTestReview()), nil // a stage with no agent
		}
		for _, name := range []string{"kai_grep", "kai_files", "kai_tree", "kai_symbols", "kai_callers", "kai_dependents", "kai_context", "kai_impact", "kai_diff"} {
			if !offered[name] {
				t.Errorf("the review no longer offers %s", name)
			}
		}
		for _, m := range req.Messages {
			for _, p := range m.Parts {
				if r, ok := p.(message.ToolResult); ok {
					results[r.ToolCallID] = r
				}
			}
		}
		turns++
		switch turns {
		case 1:
			return provider.Response{Parts: browserCalls, FinishReason: message.FinishReasonToolUse}, nil
		case 2:
			return provider.Response{Parts: codeCalls, FinishReason: message.FinishReasonToolUse}, nil
		}
		return rcTextReply(rcTestReview()), nil
	}

	oldNew, oldActive := rcLocalNewProvider, rcLocalActive
	rcLocalNewProvider = func(string) (provider.Provider, error) { return fake, nil }
	for _, k := range []string{"OPENAI_API_KEY", "OPENROUTER_API_KEY", "KAI_REVIEW_SUMMARY_MODEL"} {
		t.Setenv(k, "")
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-test")
	// A name somebody already left out stays out.
	t.Setenv("KAI_ABLATE_TOOLS", "kai_blame")
	oldKaiDir, oldFormat, oldBase, oldProfile := kaiDir, reviewCommitFormat, reviewCommitBase, rcActiveProfile
	reviewCommitFormat, reviewCommitLocal, reviewCommitDeep, reviewCommitYes = "json", true, true, true
	var stdout bytes.Buffer
	reviewCommitCmd.SetOut(&stdout)
	t.Cleanup(func() {
		rcLocalNewProvider, rcLocalActive = oldNew, oldActive
		kaiDir, reviewCommitFormat, reviewCommitBase, rcActiveProfile = oldKaiDir, oldFormat, oldBase, oldProfile
		reviewCommitLocal, reviewCommitDeep, reviewCommitYes, rcLocalRun = false, false, false, nil
		reviewCommitCmd.SetOut(nil)
	})
	if err := runReviewCommit(reviewCommitCmd, []string{"HEAD"}); err != nil {
		t.Fatalf("deep local review: %v", err)
	}

	for _, c := range browserCalls {
		call := c.(message.ToolCall)
		r, ok := results[call.ID]
		if !ok || !r.IsError || !strings.Contains(r.Content, "isn't registered") {
			t.Errorf("%s %s = %+v (answered %v), want an unknown-tool error", call.Name, call.Input, r, ok)
		}
	}
	if n := debuggerHits.Load(); n != 0 {
		t.Errorf("the browser's debugger was contacted %d time(s)", n)
	}
	if _, err := os.Stat(launched); !os.IsNotExist(err) {
		t.Errorf("a browser was started (%v)", err)
	}
	for id, want := range map[string]string{"c1": "return a - b", "c2": "xs[1:]", "c3": "calc/total.go", "c4": "calc/total.go"} {
		if r := results[id]; r.IsError || !strings.Contains(r.Content, want) {
			t.Errorf("%s: %s = %q (error %v), want it to contain %q", id, r.Name, r.Content, r.IsError, want)
		}
	}
	if got := os.Getenv("KAI_ABLATE_TOOLS"); !strings.HasPrefix(got, "kai_blame,") {
		t.Errorf("KAI_ABLATE_TOOLS = %q, want the name already there kept", got)
	}
}

// Outside a local review the engine still offers the browser tools, to a
// review and to the coding agent. This is also what makes the test above mean
// something: the names it looks for are the engine's.
func TestBrowserToolsStayOutsideLocalReview(t *testing.T) {
	t.Setenv("KAI_ABLATE_TOOLS", "")
	for _, mode := range []agent.Mode{agent.ModeReview, agent.ModeCoding} {
		var offered map[string]bool
		f := &fakeModels{reply: func(req provider.Request, _ int) (provider.Response, error) {
			if len(req.Tools) > 0 && offered == nil {
				offered = rcOfferedTools(req)
			}
			return rcTextReply("done"), nil
		}}
		if _, err := agent.Run(context.Background(), agent.Options{
			Workspace: t.TempDir(), Prompt: "look", System: "s", Model: "claude-sonnet-5-5",
			Mode: mode, ReadOnly: true, MaxTurns: 5, Provider: f,
		}); err != nil {
			t.Fatalf("%v: %v", mode, err)
		}
		for _, name := range rcLocalBrowserTools {
			if !offered[name] {
				t.Errorf("%v: the engine does not offer %s", mode, name)
			}
		}
	}
}
