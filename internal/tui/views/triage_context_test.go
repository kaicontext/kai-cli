package views

import (
	"strings"
	"testing"

	"kai/api/message"
	"kai/api/session"
	"github.com/kaicontext/kai-engine/orchestrator"
)

// TestRecentTurnsForTriage_PicksLastUserAssistantOnly verifies the
// helper drops system messages and tool-result-only turns, returning
// just the conversational thread in chronological order. This is the
// signal triage needs to resolve continuation requests like "fix it
// in the sidebar" — without it, triage was bouncing those as
// TrackClarify (the 2026-05-26 dogfood symptom).
func TestRecentTurnsForTriage_PicksLastUserAssistantOnly(t *testing.T) {
	store := openTestSessionStore(t)
	sess, err := session.New(store, "planner", "/tmp/work", "claude-sonnet-4-6")
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	// Build a small mixed history: system + user + assistant +
	// system (e.g. PRIOR PLAN FAILED) + user + assistant.
	for _, m := range []message.Message{
		{Role: message.RoleSystem, Parts: []message.ContentPart{message.TextContent{Text: "system noise"}}},
		{Role: message.RoleUser, Parts: []message.ContentPart{message.TextContent{Text: "show current directory in TitleBar"}}},
		{Role: message.RoleAssistant, Parts: []message.ContentPart{message.TextContent{Text: "Done — TitleBar.svelte updated to display cwd basename."}}},
		{Role: message.RoleSystem, Parts: []message.ContentPart{message.TextContent{Text: "more system noise"}}},
		{Role: message.RoleUser, Parts: []message.ContentPart{message.TextContent{Text: "also fix it in the sidebar"}}},
		{Role: message.RoleAssistant, Parts: []message.ContentPart{message.TextContent{Text: "Will mirror the TitleBar change in Sidebar.svelte."}}},
	} {
		if err := sess.AppendMessage(m, 0, 0); err != nil {
			t.Fatalf("append: %v", err)
		}
	}

	s := &PlannerServices{
		OrchestratorCfg: orchestrator.Config{AgentSessionStore: store},
	}
	got := recentTurnsForTriage(s, sess.ID)
	if len(got) != 4 {
		t.Fatalf("want 4 user/assistant turns, got %d:\n%v", len(got), got)
	}
	// Chronological order — oldest first.
	expectedPrefixes := []string{
		"user: show current directory",
		"assistant: Done — TitleBar",
		"user: also fix it in the sidebar",
		"assistant: Will mirror the TitleBar",
	}
	for i, want := range expectedPrefixes {
		if !strings.HasPrefix(got[i], want) {
			t.Errorf("turn[%d] = %q, want prefix %q", i, got[i], want)
		}
	}
}

// The runner saves its own notes with the user's role. They must not take
// the place of what the user and the assistant said.
func TestRecentTurnsForTriage_SkipsRunnerMessages(t *testing.T) {
	store := openTestSessionStore(t)
	sess, err := session.New(store, "chat", "/tmp/work", "model")
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	say := func(role, text string) message.Message {
		turn := message.Message{Role: message.RoleUser, Parts: []message.ContentPart{message.TextContent{Text: text}}}
		if role == "assistant" {
			turn.Role = message.RoleAssistant
		}
		return turn
	}
	for _, turn := range []message.Message{
		say("user", "add a dark mode switch"),
		say("user", "[runner: Files in scope (kai graph):\n- TitleBar.svelte — no inbound edges]"),
		say("assistant", "Added the switch to the title bar."),
		say("user", "the log says [runner: ok], is that fine?"),
		say("user", "[runner: 4 turns left]"),
		say("user", "[runner] BUDGET WARNING: 2 turns remaining."),
		say("user", "[Kai harness reminder — automatic, NOT a message from the user] Re-issue the call."),
		say("assistant", "Yes, that line is harmless."),
	} {
		if err := sess.AppendMessage(turn, 0, 0); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	services := &PlannerServices{
		OrchestratorCfg: orchestrator.Config{AgentSessionStore: store},
	}
	got := strings.Join(recentTurnsForTriage(services, sess.ID), "\n")
	want := strings.Join([]string{
		"user: add a dark mode switch",
		"assistant: Added the switch to the title bar.",
		"user: the log says [runner: ok], is that fine?",
		"assistant: Yes, that line is harmless.",
	}, "\n")
	if got != want {
		t.Errorf("recent turns:\n%s\nwant:\n%s", got, want)
	}
}

// TestRecentTurnsForTriage_NilSafe — missing session, empty id, or
// nil store all return nil so triage falls back to its prior
// stateless behavior cleanly.
func TestRecentTurnsForTriage_NilSafe(t *testing.T) {
	if got := recentTurnsForTriage(nil, "id"); got != nil {
		t.Errorf("nil services should return nil, got %v", got)
	}
	if got := recentTurnsForTriage(&PlannerServices{}, ""); got != nil {
		t.Errorf("empty sessionID should return nil, got %v", got)
	}
	s := &PlannerServices{
		OrchestratorCfg: orchestrator.Config{AgentSessionStore: nil},
	}
	if got := recentTurnsForTriage(s, "some-id"); got != nil {
		t.Errorf("nil store should return nil, got %v", got)
	}
}

// TestRecentTurnsForTriage_TruncatesLongText caps per-message text
// so a wall-of-tool-output assistant turn can't blow up the triage
// prompt budget.
func TestRecentTurnsForTriage_TruncatesLongText(t *testing.T) {
	store := openTestSessionStore(t)
	sess, err := session.New(store, "planner", "/tmp/work", "model")
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	long := strings.Repeat("A", 2000)
	if err := sess.AppendMessage(message.Message{
		Role:  message.RoleAssistant,
		Parts: []message.ContentPart{message.TextContent{Text: long}},
	}, 0, 0); err != nil {
		t.Fatalf("append: %v", err)
	}
	s := &PlannerServices{
		OrchestratorCfg: orchestrator.Config{AgentSessionStore: store},
	}
	got := recentTurnsForTriage(s, sess.ID)
	if len(got) != 1 {
		t.Fatalf("want 1 turn, got %d", len(got))
	}
	if len(got[0]) > 800 { // ~600 chars text + "assistant: " prefix + ellipsis
		t.Errorf("truncation failed; got %d chars", len(got[0]))
	}
	if !strings.HasSuffix(got[0], "…") {
		t.Errorf("expected ellipsis suffix on truncated text, got: ...%q", got[0][len(got[0])-30:])
	}
}
