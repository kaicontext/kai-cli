package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kaicontext/kai-engine/agent"
	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"
)

// rcStepClock is a clock that moves a second each time it is read.
func rcStepClock() func() time.Time {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	return func() time.Time {
		now = now.Add(time.Second)
		return now
	}
}

// A one-shot call keeps its numbers, its thinking's length and its lookups,
// not the fact-check's answer; its request and answer only when asked.
func TestCallLogRecordsAOneShotCall(t *testing.T) {
	answer := provider.Response{
		Parts: []message.ContentPart{
			message.ReasoningContent{Thinking: "twelve chars"},
			message.ToolCall{ID: "1", Name: "kai_grep", Input: `{"pattern":"Add("}`},
			message.ToolCall{ID: "2", Name: rcAnswerTool, Input: `{"checks":[]}`},
		},
		FinishReason: message.FinishReasonMaxTokens, InputTokens: 120, OutputTokens: 40, CacheReadTokens: 7,
		ReasoningTokens: 30, EstimatedCostUSD: 0.002, ProviderName: "upstream-a",
	}
	prov := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) { return answer, nil }}
	req := provider.Request{Model: "m", System: "sys", ReasoningEffort: "",
		Messages: []message.Message{{Role: message.RoleUser, Parts: []message.ContentPart{message.TextContent{Text: "check this"}}}}}

	for _, withText := range []bool{false, true} {
		callLog := newRcCallLog(withText, rcStepClock())
		if _, err := callLog.about(rcCallSubject{Issues: []string{"a.go:1 — x"}}).send(context.Background(), prov, rcStageFactcheck, rcAttemptFirst, "", req); err != nil {
			t.Fatal(err)
		}
		calls := callLog.calls()
		if len(calls) != 1 {
			t.Fatalf("calls = %+v", calls)
		}
		call := calls[0]
		want := rcModelCall{ID: 1, Stage: rcStageFactcheck, Kind: rcCallOneShot, Model: "m", Effort: rcEffortOff, Attempt: rcAttemptFirst,
			Ms: 1000, TokensIn: 120, TokensOut: 40, CacheRead: 7, ReasoningTokens: 30, ThinkingChars: 12, CostUSD: 0.002,
			FinishReason: string(message.FinishReasonMaxTokens), CutOff: true, Upstream: "upstream-a",
			Lookups: []rcCallLookup{{Tool: "kai_grep", Input: `{"pattern":"Add("}`}}}
		got := call
		got.Request, got.Answer, got.subject, got.started = nil, nil, rcCallSubject{}, time.Time{}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("with text %v the call is\n%+v\nwant\n%+v", withText, got, want)
		}
		if withText != (call.Request != nil && call.Answer != nil) {
			t.Fatalf("with text %v: request %v, answer %v", withText, call.Request, call.Answer)
		}
		if withText && (call.Request.System != "sys" || call.Request.Messages[0].Parts[0].Text != "check this" || len(call.Answer) != 3 || call.Answer[2].Input != `{"checks":[]}`) {
			t.Errorf("request %+v, answer %+v", call.Request, call.Answer)
		}
	}
	// A nil log is a plain send.
	var none *rcCallLog
	if _, err := none.send(context.Background(), prov, rcStageFactcheck, rcAttemptFirst, "", req); err != nil || none.calls() != nil {
		t.Errorf("a nil log: %v, %v", err, none.calls())
	}
}

// With the set's backups sent, every model asked is its own call: the first,
// its re-ask after an empty answer, and the backup that stood in for it.
func TestCallLogRecordsEachAttemptOnTheSet(t *testing.T) {
	t.Setenv("KAI_REVIEW_FALLBACK_MODELS", "backup/model")
	prov := rcChallengeProvider{send: func(_ context.Context, req provider.Request) (provider.Response, error) {
		if req.Model == "first/model" {
			return provider.Response{FinishReason: message.FinishReasonEndTurn}, nil
		}
		return rcTextReply("answer"), nil
	}}
	callLog := newRcCallLog(false, rcStepClock())
	ctx := rcCostStage(context.Background(), rcStageRank)
	if _, err := rcSend(ctx, prov, provider.Request{Model: "first/model", ReasoningEffort: "low"}, callLog); err != nil {
		t.Fatal(err)
	}
	var attempts []string
	for _, call := range callLog.calls() {
		attempts = append(attempts, call.Model+" "+call.Attempt+" "+call.FallbackFrom)
		if call.Stage != rcStageRank || call.Effort != "low" {
			t.Errorf("call %d: stage %q effort %q", call.ID, call.Stage, call.Effort)
		}
	}
	want := []string{"first/model first ", "first/model re_ask ", "backup/model backup first/model"}
	if !reflect.DeepEqual(attempts, want) {
		t.Errorf("attempts = %q, want %q", attempts, want)
	}
}

// An agent run is one call with a line per turn, its totals, and with text
// on, its prompt and whole conversation.
func TestCallLogRecordsAnAgentRun(t *testing.T) {
	rcRunStart(rcRisk{Level: "L"}, rcProfileStandard, map[string]string{rcStageMain: "m"})
	models := &fakeModels{reply: func(_ provider.Request, count int) (provider.Response, error) {
		if count == 1 {
			return provider.Response{
				Parts:        []message.ContentPart{message.ToolCall{ID: "c1", Name: "kai_files", Input: `{}`, Type: "function", Finished: true}},
				FinishReason: message.FinishReasonToolUse, InputTokens: 100, OutputTokens: 10,
			}, nil
		}
		reply := rcTextReply("done")
		reply.InputTokens, reply.OutputTokens = 50, 5
		return reply, nil
	}}
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, withText := range []bool{false, true} {
		models.n = 0
		callLog := newRcCallLog(withText, rcStepClock())
		_, err := rcRunAgent(context.Background(), rcStageMain, agent.Options{
			Workspace: workspace, Prompt: "review", System: "s", Model: "m", Provider: models, InjectedContext: "the diff",
		}, callLog.about(rcCallSubject{Finder: rcFinderMain, Pass: rcPassFirst}))
		if err != nil {
			t.Fatal(err)
		}
		calls := callLog.calls()
		if len(calls) != 1 {
			t.Fatalf("calls = %+v", calls)
		}
		call := calls[0]
		if call.Kind != rcCallAgent || call.Stage != rcStageMain || len(call.Turns) != 2 || call.TokensIn != 150 || call.TokensOut != 15 || call.FinishReason != string(message.FinishReasonEndTurn) {
			t.Errorf("with text %v the run is %+v", withText, call)
		}
		if call.Turns[0].ToolCalls != 1 || call.Turns[0].TokensIn != 100 || call.Turns[1].TokensOut != 5 {
			t.Errorf("turns = %+v", call.Turns)
		}
		if !withText {
			if call.Request != nil || call.Transcript != nil {
				t.Errorf("text kept without KAI_REVIEW_TRACE_CALLS: %+v %+v", call.Request, call.Transcript)
			}
			continue
		}
		if call.Request == nil || call.Request.Prompt != "review" || call.Request.System != "s" || call.Request.Context != "the diff" || len(call.Transcript) == 0 {
			t.Fatalf("request %+v, transcript %+v", call.Request, call.Transcript)
		}
		last := call.Transcript[len(call.Transcript)-1]
		if last.Role != string(message.RoleAssistant) || last.Parts[len(last.Parts)-1].Text != "done" {
			t.Errorf("the transcript ends %+v", last)
		}
	}
}

// An agent run's swaps and re-sends are recorded through the engine's hooks,
// beside the caller's own.
func TestCallLogAgentHooksKeepTheCallersOwn(t *testing.T) {
	callLog := newRcCallLog(false, rcStepClock())
	agentCall := callLog.beginAgent(rcStageMain, agent.Options{Model: "m"})
	var swapped, retried, timed bool
	hooks := agentCall.hooks(agent.Hooks{
		OnModelSwap:  func(string, string, string) { swapped = true },
		OnRetryWait:  func(int, time.Duration, error) { retried = true },
		OnTurnTiming: func(agent.TurnTiming) { timed = true },
	})
	hooks.OnModelSwap("m", "rescuer", "reasoning_empty")
	hooks.OnRetryWait(1, time.Second, errors.New("transient"))
	hooks.OnRetryWait(2, time.Second, errors.New("budget exceeded: forcing a final turn"))
	hooks.OnTurnTiming(agent.TurnTiming{Turn: 1, Model: "rescuer", ThinkingTokens: 9, FinishReason: string(message.FinishReasonMaxTokens)})
	agentCall.finish(nil, errors.New("stopped"))
	if !swapped || !retried || !timed {
		t.Errorf("the caller's hooks: swap %v retry %v timing %v", swapped, retried, timed)
	}
	call := callLog.calls()[0]
	if !reflect.DeepEqual(call.Swaps, []string{"m → rescuer (reasoning_empty)"}) || call.Retries != 1 || call.ReasoningTokens != 9 || !call.CutOff || call.Error != "stopped" {
		t.Errorf("call = %+v", call)
	}
	// A nil run adds nothing and keeps the hooks.
	var none *rcAgentCall
	if got := none.hooks(agent.Hooks{}); got.OnTurnTiming != nil {
		t.Error("a nil run added a hook")
	}
	none.finish(nil, nil)
}

// Each call is named by its subject once the review is done: the finder's
// candidates, the sweep chunk's, and for a call given bullets or
// allegations, theirs; the fact-check calls are listed on the allegations
// they checked.
func TestTraceNamesEachCallsCandidates(t *testing.T) {
	trace := newRcTrace(rcTraceFiles(nil))
	trace.coverageGate(rcCoverageGateRecord{Unopened: []string{"b.go"}, Ran: true, Adopted: true}, []string{"a.go:1 — first pass"})
	trace.proposeDraft(rcFinderMain, "m", []string{"a.go:1 — first pass", "b.go:2 — the gate's"}, false)
	trace.sweepProposals(rcSweepResult{Proposals: []rcSweepProposal{
		{ID: "sweep-c1-1", Finder: rcFinderSweep, Chunk: 1, rcSweepBullet: rcSweepBullet{Text: "c.go:3 — swept", Item: "c.go:3 — swept"}},
		{ID: "sweep-c2-1", Finder: rcFinderSweep, Chunk: 2, rcSweepBullet: rcSweepBullet{Text: "d.go:4 — other", Item: "d.go:4 — other"}},
	}})
	draft := "Review.\n\n" + rcReviewDataMarker + "\nISSUES:\n- a.go:1 — first pass\n- b.go:2 — the gate's\n"
	trace.draftMerge(rcMergeStepSweep, draft, []string{"c.go:3 — swept", "d.go:4 — other"}, nil, []string{"", ""}, nil, rcFinderSweep)
	res := &rcChallengeResult{Allegations: []rcAllegationResult{
		{ID: 1, Issue: "a.go:1 — first pass", Status: rcStatusSupported},
		{ID: 2, Issue: "b.go:2 — the gate's", Status: rcStatusSupported},
		{ID: 3, Issue: "c.go:3 — swept", Status: rcStatusRefuted},
		{ID: 4, Issue: "d.go:4 — other", Status: rcStatusRefuted},
	}}
	trace.annotate(res, newRcFinderLedger())

	callLog := newRcCallLog(false, rcStepClock())
	record := func(stage string, subject rcCallSubject) {
		prov := rcChallengeProvider{send: func(context.Context, provider.Request) (provider.Response, error) { return rcTextReply("x"), nil }}
		if _, err := callLog.about(subject).send(context.Background(), prov, stage, rcAttemptFirst, "", provider.Request{Model: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	record(rcStageMain, rcCallSubject{Finder: rcFinderMain, Pass: rcPassFirst})
	record(rcCostStageCoverageGate, rcCallSubject{Finder: rcFinderMain, Pass: rcPassCoverageGate})
	record(rcStageSweep, rcCallSubject{Sweep: "sweep-c2"})
	record(rcStageFactcheck, rcCallSubject{Issues: []string{"a.go:1 — first pass", "c.go:3 — swept"}})
	record(rcStageFactcheck, rcCallSubject{Issues: []string{"b.go:2 — the gate's", "d.go:4 — other"}})
	record(rcStageRank, rcCallSubject{Allegations: []int{1, 2}})
	record(rcCostStageDescription, rcCallSubject{})
	trace.finish(res)
	trace.nameCalls(callLog, res)

	var named []string
	for _, call := range callLog.calls() {
		named = append(named, strings.Join(call.Candidates, ","))
	}
	want := []string{"main-1", "main-2", "sweep-c2-1", "main-1,sweep-c1-1", "main-2,sweep-c2-1", "main-1,main-2", ""}
	if !reflect.DeepEqual(named, want) {
		t.Errorf("candidates per call = %q, want %q", named, want)
	}
	for _, allegation := range res.Allegations {
		wantCalls := []int{4}
		if allegation.ID == 2 || allegation.ID == 4 {
			wantCalls = []int{5}
		}
		if !reflect.DeepEqual(allegation.CheckCalls, wantCalls) {
			t.Errorf("allegation %d checked by %v, want %v", allegation.ID, allegation.CheckCalls, wantCalls)
		}
	}
	if gate := res.CoverageGate; gate == nil || gate.Added != 1 {
		t.Errorf("coverage gate = %+v, want 1 bullet added", gate)
	}
	for _, candidate := range res.Trace {
		if candidate.ID == "main-2" && candidate.Pass != rcPassCoverageGate || candidate.ID == "main-1" && candidate.Pass != rcPassFirst {
			t.Errorf("%s pass %q", candidate.ID, candidate.Pass)
		}
	}
}

// The traced fake review lists every model call it made, each named by its
// candidates, and records what its stages were given and answered. The
// requests and answers are kept only with KAI_REVIEW_TRACE_CALLS=1 as well,
// and that flag alone changes nothing.
func TestReviewTraceListsEveryCall(t *testing.T) {
	var offCalls, onlyCallsFlagCalls, tracedCalls, textCalls []rcFakeCall
	var off, onlyCallsFlag, traced, withText map[string]any
	t.Run("off", func(t *testing.T) { offCalls, off = rcFakeReviewWith(t, nil) })
	t.Run("calls flag alone", func(t *testing.T) {
		onlyCallsFlagCalls, onlyCallsFlag = rcFakeReviewWith(t, map[string]string{"KAI_REVIEW_TRACE_CALLS": "1"})
	})
	t.Run("traced", func(t *testing.T) {
		tracedCalls, traced = rcFakeReviewWith(t, map[string]string{"KAI_REVIEW_TRACE": "1"})
	})
	t.Run("traced with text", func(t *testing.T) {
		textCalls, withText = rcFakeReviewWith(t, map[string]string{"KAI_REVIEW_TRACE": "1", "KAI_REVIEW_TRACE_CALLS": "1"})
	})
	if off == nil || onlyCallsFlag == nil || traced == nil || withText == nil {
		t.FailNow()
	}
	for name, calls := range map[string][]rcFakeCall{"calls flag alone": onlyCallsFlagCalls, "traced": tracedCalls, "traced with text": textCalls} {
		if !reflect.DeepEqual(calls, offCalls) {
			t.Errorf("%s changed the model calls", name)
		}
	}
	offJSON, _ := json.Marshal(off)
	if onlyJSON, _ := json.Marshal(onlyCallsFlag); string(onlyJSON) != string(offJSON) {
		t.Errorf("KAI_REVIEW_TRACE_CALLS alone changed the bundle:\noff:  %s\nflag: %s", offJSON, onlyJSON)
	}

	var calls []rcModelCall
	if err := rcRemarshal(traced["calls"], &calls); err != nil || len(calls) == 0 {
		t.Fatalf("calls: %v, %+v", err, traced["calls"])
	}
	byStage := map[string]rcModelCall{}
	agentRequests, oneShots := 0, 0
	for _, call := range calls {
		byStage[call.Stage] = call
		if call.Request != nil || call.Answer != nil || call.Transcript != nil {
			t.Errorf("call %d kept its text without KAI_REVIEW_TRACE_CALLS", call.ID)
		}
		if call.Kind == rcCallAgent {
			agentRequests += call.Requests
		} else {
			oneShots++
		}
	}
	// Every request the fake server answered is one call, or a turn of one.
	if agentRequests+oneShots != len(tracedCalls) {
		t.Errorf("%d one-shot calls and %d agent requests, the server answered %d", oneShots, agentRequests, len(tracedCalls))
	}
	wantCandidates := map[string]string{
		rcStageMain:      "main-1,main-2",
		rcStageFinder2:   "finder2-1,finder2-2",
		rcStageSweep:     "sweep-c1-1,sweep-c1-2",
		rcStageFactcheck: "main-1,finder2-1,sweep-c1-1,main-2,finder2-2,sweep-c1-2",
		rcStageRank:      "main-1,finder2-1,sweep-c1-1,main-2,finder2-2,sweep-c1-2",
	}
	for stage, want := range wantCandidates {
		call, ok := byStage[stage]
		if !ok {
			t.Errorf("no %s call in %+v", stage, calls)
			continue
		}
		if got := strings.Join(call.Candidates, ","); got != want {
			t.Errorf("%s call candidates = %q, want %q", stage, got, want)
		}
	}
	if main := byStage[rcStageMain]; main.Kind != rcCallAgent || len(main.Turns) == 0 || main.Requests != len(main.Turns) {
		t.Errorf("main call = %+v", main)
	}

	challenge := traced["challenge"].(map[string]any)
	factcheck := byStage[rcStageFactcheck].ID
	for _, allegation := range challenge["allegations"].([]any) {
		fields := allegation.(map[string]any)
		if checked, _ := fields["checkCalls"].([]any); len(checked) != 1 || checked[0] != float64(factcheck) {
			t.Errorf("allegation %v checked by %v, want call %d", fields["id"], fields["checkCalls"], factcheck)
		}
	}
	if challenge["authorContext"] != "Simplify Add" {
		t.Errorf("authorContext = %v, want the commit message verbatim", challenge["authorContext"])
	}
	if cuts, _ := challenge["diffCuts"].([]any); len(cuts) != 2 {
		t.Errorf("diff cuts = %v, want the review's and the selection's", challenge["diffCuts"])
	}
	if gate, _ := challenge["coverageGate"].(map[string]any); gate["skipped"] != "every changed file was opened" {
		t.Errorf("coverage gate = %v", challenge["coverageGate"])
	}
	if selection, _ := challenge["selection"].(map[string]any); !strings.Contains(fmt.Sprint(selection["answer"]), `"publish"`) {
		t.Errorf("selection = %v", challenge["selection"])
	}
	if grouping, _ := challenge["grouping"].(map[string]any); grouping["answer"] == "" || grouping["answer"] == nil {
		t.Errorf("grouping = %v", challenge["grouping"])
	}

	var textLog []rcModelCall
	if err := rcRemarshal(withText["calls"], &textLog); err != nil {
		t.Fatal(err)
	}
	for _, call := range textLog {
		switch {
		case call.Kind == rcCallAgent && (call.Request == nil || call.Request.System == "" || len(call.Transcript) == 0):
			t.Errorf("agent call %d (%s) kept no prompt or transcript", call.ID, call.Stage)
		case call.Kind == rcCallOneShot && (call.Request == nil || len(call.Request.Messages) == 0 || len(call.Answer) == 0):
			t.Errorf("call %d (%s) kept no request or answer", call.ID, call.Stage)
		}
	}
}

// rcRemarshal decodes a value read as generic JSON into out.
func rcRemarshal(value any, out any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
