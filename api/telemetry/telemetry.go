// Package telemetry is the TUI's re-export of kai-cli/internal/telemetry.
package telemetry

import engine "github.com/kaicontext/kai-engine/telemetry"

// The engine's ReportError is deliberately not re-exported: it sends whatever
// text it is given. ReportError in error_report.go is the way to report one.
var (
	NewEvent   = engine.NewEvent
	SetVersion = engine.SetVersion
)
