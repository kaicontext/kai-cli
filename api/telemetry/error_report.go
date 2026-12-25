package telemetry

import engine "github.com/kaicontext/kai-engine/telemetry"

// UnknownError is the category sent for any error that is not on the list.
const UnknownError = "internal.unknown"

// errorCategories is every error category that may leave the machine. It is a
// closed list: an error of any other kind is sent as UnknownError, so a kind
// built from an error message, a path or a prompt cannot be transmitted.
//
// Add a category here only as a fixed literal.
var errorCategories = map[string]bool{
	"api.cap_exceeded":            true,
	"api.context_overflow":        true,
	"api.empty_completion":        true,
	"api.model_not_found":         true,
	"api.rate_limit":              true,
	"api.transient":               true,
	"auth.anthropic":              true,
	"auth.expired":                true,
	"auth.openai":                 true,
	"auth.unknown":                true,
	"config.multiroot_divergence": true,
	"gate.build_regression":       true,
	UnknownError:                  true,
	"local.context_too_small":     true,
	"planner.too_vague":           true,
	"preflight.missing_blobs":     true,
	"preflight.no_kai_repo":       true,
	"preflight.no_remote":         true,
	"preflight.no_snapshots":      true,
	"sqlite.locked":               true,
	"user.cancelled":              true,
}

// errorSeverities is the same closed list for severity.
var errorSeverities = map[string]bool{"info": true, "warn": true, "block": true}

// ErrorCategory returns kind if it is on the list, and UnknownError if not.
func ErrorCategory(kind string) string {
	if errorCategories[kind] {
		return kind
	}
	return UnknownError
}

// ReportError reports that an error of a known category happened. It takes no
// message, headline or context: those can hold paths, code, prompts, URLs or
// tokens, and the raw error stays in the local errors.log.
//
// The engine's event still has headline and raw_message fields. They are sent
// empty.
func ReportError(kind, severity string, autoRepaired bool) {
	if !errorSeverities[severity] {
		severity = "unknown"
	}
	engine.ReportError(ErrorCategory(kind), "", "", autoRepaired, severity, nil)
}
