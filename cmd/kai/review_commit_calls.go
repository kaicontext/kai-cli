package main

// Every model call a review makes, for the benchmark (KAI_REVIEW_TRACE=1).
//
// The run object (review_commit_run.go) sums each stage's calls. This keeps
// each call: its stage, the model and effort, the candidates it was about,
// its tokens (the reasoning share included), cost, time and finish reason,
// and why it was sent: first, a re-ask after an empty answer, or a backup
// model after a failure. An agent run (the main finder, the coverage gate,
// the second finder, a specialist) is one call with a line per turn. The
// fact-check's own lookups are listed on its calls.
//
// The request and the raw answer are large: a call carries the diff, the
// sources, an agent's whole transcript. They are kept only with
// KAI_REVIEW_TRACE_CALLS=1 as well.
//
// The log is passed to each call as a parameter, with what the call is about
// (rcCallSubject). A nil log records nothing. The candidates are named from
// the subject when the review is done (rcTrace.nameCallCandidates).

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kaicontext/kai-engine/agent"
	"github.com/kaicontext/kai-engine/message"
	"github.com/kaicontext/kai-engine/provider"

	"kai/internal/envflag"
)

// The kinds of call.
const (
	rcCallOneShot = "one_shot"
	rcCallAgent   = "agent"
)

// Why a one-shot call was sent (rcSendOnSet).
const (
	rcAttemptFirst  = "first"
	rcAttemptReAsk  = "re_ask" // the same model again, after an empty answer
	rcAttemptBackup = "backup" // the set's backup model, after the first failed
)

// rcMaxLookupInput bounds a lookup's input as recorded: a path and lines, a
// search pattern or a shell command.
const rcMaxLookupInput = 500

// rcAnswerTool is the fact-check's answer, a tool call that is not a lookup.
const rcAnswerTool = "submit_review"

// rcReviewTraceCallsOn reports whether KAI_REVIEW_TRACE_CALLS asks for each
// call's request and raw answer as well. It adds to KAI_REVIEW_TRACE and does
// nothing without it.
func rcReviewTraceCallsOn() bool {
	return envflag.On("KAI_REVIEW_TRACE_CALLS")
}

// rcCallSubject is what a call is about, for naming its candidates: the
// finder whose bullets it wrote (and which pass of the main finder), the
// sweep chunk it read, the bullets a fact-check was given, or the
// allegations a later step was given.
type rcCallSubject struct {
	Finder      string
	Pass        string
	Sweep       string
	Issues      []string
	Allegations []int
}

// rcModelCall is one model call in the bundle's "calls" list.
type rcModelCall struct {
	ID    int    `json:"id"`
	Stage string `json:"stage"`
	Kind  string `json:"kind"`
	Model string `json:"model"`
	// Effort is the reasoning effort asked for, "off" for none.
	Effort string `json:"effort"`
	// Attempt is why a one-shot call was sent, and FallbackFrom the model a
	// backup stood in for.
	Attempt      string `json:"attempt,omitempty"`
	FallbackFrom string `json:"fallbackFrom,omitempty"`
	// Candidates are the candidates it wrote or was given, and Allegations
	// the allegations it was given (review_commit_history.go).
	Candidates  []string `json:"candidates,omitempty"`
	Allegations []int    `json:"allegations,omitempty"`
	// StartMs is when it was sent, from the review's first call; Ms how long
	// it took.
	StartMs   int64 `json:"startMs"`
	Ms        int64 `json:"ms"`
	TokensIn  int   `json:"tokensIn"`
	TokensOut int   `json:"tokensOut"`
	// CacheRead and CacheWrite are the cached input tokens, beside TokensIn.
	CacheRead  int `json:"cacheRead,omitempty"`
	CacheWrite int `json:"cacheWrite,omitempty"`
	// ReasoningTokens is the share of TokensOut spent thinking, as the
	// provider reports it (0 when it does not). ThinkingChars is the length
	// of the thinking the answer carried, 0 when it carried none.
	ReasoningTokens int     `json:"reasoningTokens"`
	ThinkingChars   int     `json:"thinkingChars,omitempty"`
	CostUSD         float64 `json:"costUSD,omitempty"`
	FinishReason    string  `json:"finishReason,omitempty"`
	// CutOff: the answer stopped at the output-token limit.
	CutOff bool `json:"cutOff,omitempty"`
	// Upstream is the provider that served it, when the gateway says.
	Upstream string `json:"upstream,omitempty"`
	Error    string `json:"error,omitempty"`
	// For an agent run: its model requests, the engine's re-sends, the
	// models it swapped and each turn.
	Requests int          `json:"requests,omitempty"`
	Retries  int          `json:"retries,omitempty"`
	Swaps    []string     `json:"swaps,omitempty"`
	Turns    []rcCallTurn `json:"turns,omitempty"`
	// Lookups are the tools the answer called, apart from the fact-check's
	// answer itself: the files it viewed, the searches it ran.
	Lookups []rcCallLookup `json:"lookups,omitempty"`
	// With KAI_REVIEW_TRACE_CALLS=1: what was sent, and the answer as it
	// came back (an agent run's whole conversation in Transcript).
	Request    *rcCallRequest  `json:"request,omitempty"`
	Answer     []rcCallPart    `json:"answer,omitempty"`
	Transcript []rcCallMessage `json:"transcript,omitempty"`

	subject rcCallSubject
	started time.Time
}

// rcCallTurn is one turn of an agent run (agent.TurnTiming).
type rcCallTurn struct {
	Turn           int    `json:"turn"`
	Model          string `json:"model,omitempty"`
	Ms             int64  `json:"ms"`
	TokensIn       int    `json:"tokensIn"`
	TokensOut      int    `json:"tokensOut"`
	CacheRead      int    `json:"cacheRead,omitempty"`
	CacheWrite     int    `json:"cacheWrite,omitempty"`
	ThinkingTokens int    `json:"thinkingTokens,omitempty"`
	ToolCalls      int    `json:"toolCalls,omitempty"`
	FinishReason   string `json:"finishReason,omitempty"`
	Upstream       string `json:"upstream,omitempty"`
}

// rcCallLookup is one tool an answer called, with its input.
type rcCallLookup struct {
	Tool  string `json:"tool"`
	Input string `json:"input,omitempty"`
}

// rcCallRequest is what a call was sent. An agent run has a prompt and
// context instead of messages.
type rcCallRequest struct {
	System    string          `json:"system,omitempty"`
	Prompt    string          `json:"prompt,omitempty"`
	Context   string          `json:"context,omitempty"`
	Messages  []rcCallMessage `json:"messages,omitempty"`
	Tools     []string        `json:"tools,omitempty"`
	MaxTokens int             `json:"maxTokens,omitempty"`
}

// rcCallMessage is one message of a request or a transcript.
type rcCallMessage struct {
	Role  string       `json:"role"`
	Parts []rcCallPart `json:"parts"`
}

// rcCallPart is one part of a message: text, thinking, a tool call or a tool
// result.
type rcCallPart struct {
	Kind  string `json:"kind"`
	Text  string `json:"text,omitempty"`
	Tool  string `json:"tool,omitempty"`
	Input string `json:"input,omitempty"`
	Error bool   `json:"error,omitempty"`
}

// rcCallStore holds a review's calls. Calls run side by side (the sweep's
// chunks, the finders, the fact-check's batches), so it locks.
type rcCallStore struct {
	mu       sync.Mutex
	withText bool
	now      func() time.Time
	first    time.Time
	calls    []*rcModelCall
}

// rcCallLog records calls into its store, about its subject.
type rcCallLog struct {
	store   *rcCallStore
	subject rcCallSubject
}

// newRcCallLog is an empty log. withText keeps each call's request and
// answer; now is the clock.
func newRcCallLog(withText bool, now func() time.Time) *rcCallLog {
	return &rcCallLog{store: &rcCallStore{withText: withText, now: now}}
}

// about is the log for calls about subject.
func (l *rcCallLog) about(subject rcCallSubject) *rcCallLog {
	if l == nil {
		return nil
	}
	return &rcCallLog{store: l.store, subject: subject}
}

// begin opens a call.
func (l *rcCallLog) begin(stage, kind, model, effort string) *rcModelCall {
	store := l.store
	store.mu.Lock()
	defer store.mu.Unlock()
	now := store.now()
	if store.first.IsZero() {
		store.first = now
	}
	if effort == "" {
		effort = rcEffortOff
	}
	call := &rcModelCall{ID: len(store.calls) + 1, Stage: stage, Kind: kind, Model: model, Effort: effort,
		StartMs: now.Sub(store.first).Milliseconds(), subject: l.subject, started: now}
	store.calls = append(store.calls, call)
	return call
}

// send is prov.Send(ctx, req), recorded as a one-shot call of stage. attempt
// says why it was sent, and from the model a backup stands in for.
func (l *rcCallLog) send(ctx context.Context, prov provider.Provider, stage, attempt, from string, req provider.Request) (provider.Response, error) {
	if l == nil {
		return prov.Send(ctx, req)
	}
	call := l.begin(stage, rcCallOneShot, req.Model, req.ReasoningEffort)
	resp, err := prov.Send(ctx, req)

	store := l.store
	store.mu.Lock()
	defer store.mu.Unlock()
	call.Attempt, call.FallbackFrom = attempt, from
	call.Ms = store.now().Sub(call.started).Milliseconds()
	if err != nil {
		call.Error = err.Error()
	}
	call.TokensIn, call.TokensOut = resp.InputTokens, resp.OutputTokens
	call.CacheRead, call.CacheWrite = resp.CacheReadTokens, resp.CacheCreationTokens
	call.ReasoningTokens, call.CostUSD = resp.ReasoningTokens, resp.EstimatedCostUSD
	call.FinishReason, call.CutOff = string(resp.FinishReason), resp.FinishReason == message.FinishReasonMaxTokens
	call.Upstream = resp.ProviderName
	for _, part := range resp.Parts {
		switch value := part.(type) {
		case message.ReasoningContent:
			call.ThinkingChars += len(value.Thinking)
		case message.ToolCall:
			if value.Name != rcAnswerTool {
				call.Lookups = append(call.Lookups, rcCallLookup{Tool: value.Name, Input: rcClip(value.Input, rcMaxLookupInput)})
			}
		}
	}
	if store.withText {
		request := rcRequestOf(req)
		call.Request = &request
		call.Answer = rcPartsOf(resp.Parts)
	}
	return resp, err
}

// rcAgentCall is an agent run being recorded.
type rcAgentCall struct {
	store *rcCallStore
	call  *rcModelCall
}

// beginAgent opens an agent run of stage with opts.
func (l *rcCallLog) beginAgent(stage string, opts agent.Options) *rcAgentCall {
	if l == nil {
		return nil
	}
	call := l.begin(stage, rcCallAgent, opts.Model, opts.ReasoningEffort)
	if l.store.withText {
		// The engine's own tools are not on opts; the review's are.
		tools := make([]string, 0, len(opts.ExtraTools))
		for _, tool := range opts.ExtraTools {
			tools = append(tools, tool.Info().Name)
		}
		l.store.mu.Lock()
		call.Request = &rcCallRequest{System: opts.System, Prompt: opts.Prompt, Context: opts.InjectedContext, Tools: tools}
		l.store.mu.Unlock()
	}
	return &rcAgentCall{store: l.store, call: call}
}

// hooks adds the run's recording to the caller's hooks, which keep firing.
func (run *rcAgentCall) hooks(callerHooks agent.Hooks) agent.Hooks {
	if run == nil {
		return callerHooks
	}
	swap, timing, retry := callerHooks.OnModelSwap, callerHooks.OnTurnTiming, callerHooks.OnRetryWait
	callerHooks.OnModelSwap = func(from, to, reason string) {
		run.store.mu.Lock()
		run.call.Swaps = append(run.call.Swaps, from+" → "+to+" ("+reason+")")
		run.store.mu.Unlock()
		if swap != nil {
			swap(from, to, reason)
		}
	}
	callerHooks.OnTurnTiming = func(turn agent.TurnTiming) {
		run.store.mu.Lock()
		run.call.Turns = append(run.call.Turns, rcCallTurn{Turn: turn.Turn, Model: turn.Model, Ms: turn.ModelMs,
			TokensIn: turn.TokensIn, TokensOut: turn.TokensOut, CacheRead: turn.TokensCacheRead, CacheWrite: turn.TokensCacheCreate,
			ThinkingTokens: turn.ThinkingTokens, ToolCalls: turn.ToolCalls, FinishReason: turn.FinishReason, Upstream: turn.Upstream})
		run.call.ReasoningTokens += turn.ThinkingTokens
		if turn.FinishReason == string(message.FinishReasonMaxTokens) {
			run.call.CutOff = true
		}
		run.store.mu.Unlock()
		if timing != nil {
			timing(turn)
		}
	}
	callerHooks.OnRetryWait = func(attempt int, delay time.Duration, err error) {
		// As rcRunHooks: the turn forced past the token budget is not a
		// re-send.
		if err == nil || !strings.HasPrefix(err.Error(), "budget exceeded") {
			run.store.mu.Lock()
			run.call.Retries++
			run.store.mu.Unlock()
		}
		if retry != nil {
			retry(attempt, delay, err)
		}
	}
	return callerHooks
}

// finish closes the run with its result.
func (run *rcAgentCall) finish(res *agent.Result, err error) {
	if run == nil {
		return
	}
	run.store.mu.Lock()
	defer run.store.mu.Unlock()
	call := run.call
	call.Ms = run.store.now().Sub(call.started).Milliseconds()
	if err != nil {
		call.Error = err.Error()
	}
	if res == nil {
		return
	}
	call.TokensIn, call.TokensOut = res.TokensIn, res.TokensOut
	call.CacheRead, call.CacheWrite = res.TokensCacheRead, res.TokensCacheCreate
	call.CostUSD, call.Requests = res.ProviderCostUSD, res.RequestCount
	call.FinishReason = string(res.FinishReason)
	for _, msg := range res.Transcript {
		for _, part := range msg.Parts {
			if thinking, ok := part.(message.ReasoningContent); ok {
				call.ThinkingChars += len(thinking.Thinking)
			}
		}
	}
	if run.store.withText {
		call.Transcript = rcMessagesOf(res.Transcript)
	}
}

// calls is a copy of every call so far, in the order sent.
func (l *rcCallLog) calls() []rcModelCall {
	if l == nil {
		return nil
	}
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	out := make([]rcModelCall, 0, len(l.store.calls))
	for _, call := range l.store.calls {
		out = append(out, *call)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// name sets each call's candidates and allegations from its id, stage and
// subject.
func (l *rcCallLog) name(namer func(id int, stage string, subject rcCallSubject) ([]string, []int)) {
	if l == nil {
		return
	}
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	for _, call := range l.store.calls {
		call.Candidates, call.Allegations = namer(call.ID, call.Stage, call.subject)
	}
}

// rcRequestOf is a one-shot request as recorded.
func rcRequestOf(req provider.Request) rcCallRequest {
	tools := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		tools = append(tools, tool.Name)
	}
	return rcCallRequest{System: req.System, Messages: rcMessagesOf(req.Messages), Tools: tools, MaxTokens: req.MaxTokens}
}

// rcMessagesOf is messages as recorded.
func rcMessagesOf(messages []message.Message) []rcCallMessage {
	out := make([]rcCallMessage, 0, len(messages))
	for _, msg := range messages {
		out = append(out, rcCallMessage{Role: string(msg.Role), Parts: rcPartsOf(msg.Parts)})
	}
	return out
}

// rcPartsOf is a message's parts as recorded; a binary part is named by its
// path only.
func rcPartsOf(parts []message.ContentPart) []rcCallPart {
	out := make([]rcCallPart, 0, len(parts))
	for _, part := range parts {
		switch value := part.(type) {
		case message.TextContent:
			out = append(out, rcCallPart{Kind: "text", Text: value.Text})
		case message.ReasoningContent:
			out = append(out, rcCallPart{Kind: "thinking", Text: value.Thinking})
		case message.ToolCall:
			out = append(out, rcCallPart{Kind: "tool_call", Tool: value.Name, Input: value.Input})
		case message.ToolResult:
			out = append(out, rcCallPart{Kind: "tool_result", Tool: value.Name, Text: value.Content, Error: value.IsError})
		case message.BinaryContent:
			out = append(out, rcCallPart{Kind: "binary", Text: value.Path})
		}
	}
	return out
}

// rcAllegationIDs is the ids of the allegations of res at indices.
func rcAllegationIDs(res *rcChallengeResult, indices []int) []int {
	ids := make([]int, 0, len(indices))
	for _, i := range indices {
		ids = append(ids, res.Allegations[i].ID)
	}
	return ids
}
