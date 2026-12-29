// Package message is the TUI's re-export of kai-cli/internal/agent/message.
package message

import engine "github.com/kaicontext/kai-engine/message"

type Message = engine.Message
type ContentPart = engine.ContentPart
type TextContent = engine.TextContent
type ToolCall = engine.ToolCall
type FinishReason = engine.FinishReason

const (
	RoleSystem          = engine.RoleSystem
	RoleUser            = engine.RoleUser
	RoleAssistant       = engine.RoleAssistant
	FinishReasonEndTurn = engine.FinishReasonEndTurn
)

// IsHarnessTurn reports whether text is a user-role message the agent runner
// wrote itself (a hint, a reminder) rather than the user.
func IsHarnessTurn(text string) bool { return engine.IsHarnessTurn(text) }
