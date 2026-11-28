package mcp

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"shelton/internal/observability"
)

// ErrorCode is a stable MCP client error code returned to the model.
type ErrorCode string

const (
	// CodeProtocol reports malformed JSON-RPC or an oversized frame.
	CodeProtocol ErrorCode = "MCP_PROTOCOL"
	// CodeUnavailable reports a missing or exited MCP server process.
	CodeUnavailable ErrorCode = "MCP_UNAVAILABLE"
	// CodeTimeout reports that one MCP request exceeded its timeout.
	CodeTimeout ErrorCode = "MCP_TIMEOUT"
	// CodeServer reports a JSON-RPC error returned by the MCP server.
	CodeServer ErrorCode = "MCP_ERROR"
	// CodeInvalidResult reports a response that does not match the protocol.
	CodeInvalidResult ErrorCode = "MCP_INVALID_RESULT"
)

const maxErrorMessageRunes = 2_000

// Error describes one MCP transport, protocol or server failure. Its message
// is bounded and redacted; raw JSON-RPC data and server stderr are never
// included.
type Error struct {
	Code      ErrorCode
	Message   string
	Retryable bool
	Err       error
}

// Error implements error.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	message := e.Message
	if message == "" {
		message = string(e.Code)
	}
	if e.Code == "" {
		return message
	}
	return string(e.Code) + ": " + message
}

// Unwrap exposes the underlying transport error.
func (e *Error) Unwrap() error { return e.Err }

func mcpError(code ErrorCode, message string, retryable bool, err error) *Error {
	return &Error{
		Code:      code,
		Message:   boundText(message, maxErrorMessageRunes),
		Retryable: retryable,
		Err:       err,
	}
}

// IsCode reports whether err is an MCP error with code.
func IsCode(err error, code ErrorCode) bool {
	var target *Error
	return errors.As(err, &target) && target.Code == code
}

func boundText(value string, limit int) string {
	value = strings.TrimSpace(observability.RedactString(value))
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	if limit <= 3 {
		return string(runes[:limit])
	}
	return string(runes[:limit-3]) + "..."
}

func serverError(method string, code int, message string) *Error {
	message = strings.TrimSpace(message)
	switch {
	case message == "":
		message = fmt.Sprintf("MCP server returned error %d for %s", code, method)
	default:
		message = fmt.Sprintf("MCP server error for %s (code %d): %s", method, code, message)
	}
	return mcpError(CodeServer, message, false, nil)
}

func protocolError(message string, err error) *Error {
	return mcpError(CodeProtocol, message, false, err)
}

func unavailableError(message string, err error) *Error {
	return mcpError(CodeUnavailable, message, true, err)
}

func timeoutError(method string) *Error {
	return mcpError(CodeTimeout, "MCP request "+method+" timed out", true, nil)
}

func invalidResultError(method, detail string) *Error {
	return mcpError(CodeInvalidResult, fmt.Sprintf("invalid MCP response for %s: %s", method, detail), false, nil)
}

func runeCount(value string) int { return utf8.RuneCountInString(value) }
