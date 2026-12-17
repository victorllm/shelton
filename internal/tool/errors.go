package tool

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"shelton/internal/model"
	"shelton/internal/observability"
)

// Tool error codes returned to the model as structured JSON. They are stable
// strings so the model can correct itself without parsing prose.
type ErrorCode string

const (
	CodeUnknownTool       ErrorCode = "UNKNOWN_TOOL"
	CodeInvalidArguments  ErrorCode = "INVALID_ARGUMENTS"
	CodeArgumentsTooLarge ErrorCode = "ARGUMENTS_TOO_LARGE"
	CodeToolError         ErrorCode = "TOOL_ERROR"
	CodeToolPanic         ErrorCode = "TOOL_PANIC"
	CodeSecurityViolation ErrorCode = "SECURITY_VIOLATION"
	CodeCommandBlocked    ErrorCode = "COMMAND_BLOCKED"
	CodeApprovalRequired  ErrorCode = "APPROVAL_REQUIRED"
	CodeApprovalDenied    ErrorCode = "APPROVAL_DENIED"
	CodeApprovalTimeout   ErrorCode = "APPROVAL_TIMEOUT"
)

const (
	// DefaultMaxArgumentBytes bounds one tool call's JSON arguments.
	DefaultMaxArgumentBytes = 64 << 10
	// DefaultMaxResultRunes bounds tool output returned inline to the model.
	// Larger output is written to artifacts when the registry has an artifact
	// directory, otherwise it is head/tail truncated.
	DefaultMaxResultRunes = 50_000
	// DefaultMaxSchemaBytes bounds one tool's JSON Schema.
	DefaultMaxSchemaBytes = 256 << 10

	maxDescriptionRunes = 8_192
	maxErrorRunes       = 2_000
	truncationMarker    = "\n...[truncated]...\n"
)

// Error is a structured tool error whose code and message are safe to return
// to the model.
type Error struct {
	Code      ErrorCode `json:"code"`
	Message   string    `json:"message"`
	Retryable bool      `json:"retryable,omitempty"`
}

// Error implements error.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message == "" {
		return string(e.Code)
	}
	return string(e.Code) + ": " + e.Message
}

// NewError creates a structured tool error.
func NewError(code ErrorCode, message string) *Error {
	return &Error{Code: code, Message: message}
}

// Errorf creates a structured tool error with a formatted message.
func Errorf(code ErrorCode, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// errToolPanic is the internal sentinel for a recovered tool panic. The panic
// value is never returned to the model; it is only logged with its stack.
var errToolPanic = &Error{Code: CodeToolPanic, Message: "tool panicked"}

type errorPayload struct {
	Error     string    `json:"error"`
	Code      ErrorCode `json:"code"`
	Retryable bool      `json:"retryable,omitempty"`
}

func newErrorResult(call Call, code ErrorCode, message string, retryable bool) Result {
	return Result{
		CallID:  call.ID,
		Name:    call.Name,
		Content: errorContent(code, message, retryable),
		IsError: true,
	}
}

func errorContent(code ErrorCode, message string, retryable bool) string {
	payload := errorPayload{
		Error:     boundMessage(message),
		Code:      code,
		Retryable: retryable,
	}
	encoded, err := model.MarshalStable(payload)
	if err != nil {
		return `{"error":"tool failed","code":"TOOL_ERROR"}`
	}
	return string(encoded)
}

// boundMessage redacts secrets and bounds an error message before it reaches
// the model.
func boundMessage(message string) string {
	message = strings.TrimSpace(observability.RedactString(message))
	return truncateRunes(message, maxErrorRunes)
}

// toolErrorDetails maps an arbitrary tool error onto the structured payload.
// The wrapped error chain is never rendered: only the curated message survives.
func toolErrorDetails(err error) (ErrorCode, string, bool) {
	var toolErr *Error
	if errors.As(err, &toolErr) {
		return toolErr.Code, toolErr.Message, toolErr.Retryable
	}
	var modelErr *model.Error
	if errors.As(err, &modelErr) {
		message := modelErr.Message
		if message == "" && modelErr.Err != nil {
			message = modelErr.Err.Error()
		}
		if message == "" {
			message = string(modelErr.Code)
		}
		return ErrorCode(strings.ToUpper(string(modelErr.Code))), message, modelErr.Retryable
	}
	if err == nil {
		return CodeToolError, "tool failed", false
	}
	return CodeToolError, err.Error(), false
}

// truncateRunes keeps both the head and tail of an over-long string. The
// marker is counted within limit so the returned string never exceeds it.
func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	markerRunes := utf8.RuneCountInString(truncationMarker)
	keep := limit - markerRunes
	if keep < 2 {
		return string(runes[:limit])
	}
	head := keep * 2 / 3
	tail := keep - head
	return string(runes[:head]) + truncationMarker + string(runes[len(runes)-tail:])
}
