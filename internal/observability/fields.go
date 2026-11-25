package observability

import (
	"log/slog"
)

// Standard field names used across Shelton logs.
const (
	FieldComponent  = "component"
	FieldSessionID  = "session_id"
	FieldTurnID     = "turn_id"
	FieldToolCallID = "tool_call_id"
	FieldToolName   = "tool_name"
	FieldError      = "error"
)

// Component identifies the subsystem emitting a log record.
func Component(name string) slog.Attr { return slog.String(FieldComponent, name) }

// SessionID identifies a conversation session.
func SessionID(id string) slog.Attr { return slog.String(FieldSessionID, id) }

// TurnID identifies one agent turn.
func TurnID(id string) slog.Attr { return slog.String(FieldTurnID, id) }

// ToolCallID identifies one tool invocation.
func ToolCallID(id string) slog.Attr { return slog.String(FieldToolCallID, id) }

// ToolName identifies the tool being invoked.
func ToolName(name string) slog.Attr { return slog.String(FieldToolName, name) }

// Err returns a redactable error attribute. It intentionally converts the
// error to a string so the log handler can sanitize it.
func Err(err error) slog.Attr {
	if err == nil {
		return slog.String(FieldError, "")
	}
	return slog.String(FieldError, RedactError(err))
}
