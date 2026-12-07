package model

import (
	"errors"
	"fmt"
	"time"
)

// ErrorCode classifies errors crossing subsystem boundaries.
type ErrorCode string

const (
	CodeUnknown           ErrorCode = "unknown"
	CodeInvalidInput      ErrorCode = "invalid_input"
	CodeInvalidMessage    ErrorCode = "invalid_message"
	CodeInvalidSequence   ErrorCode = "invalid_sequence"
	CodeContextOverflow   ErrorCode = "context_overflow"
	CodeNotFound          ErrorCode = "not_found"
	CodeConflict          ErrorCode = "conflict"
	CodeSessionDeleting   ErrorCode = "session_deleting"
	CodeUnauthorized      ErrorCode = "unauthorized"
	CodeForbidden         ErrorCode = "forbidden"
	CodeRateLimited       ErrorCode = "rate_limited"
	CodeQueueFull         ErrorCode = "queue_full"
	CodeInvalidTransition ErrorCode = "invalid_transition"
	CodeLeaseLost         ErrorCode = "lease_lost"
	CodeTimeout           ErrorCode = "timeout"
	CodeCanceled          ErrorCode = "canceled"
	CodeProvider          ErrorCode = "provider_error"
	CodeTool              ErrorCode = "tool_error"
	CodeStore             ErrorCode = "store_error"
	CodeSecurity          ErrorCode = "security_error"
	CodeUnavailable       ErrorCode = "unavailable"
	CodeInternal          ErrorCode = "internal"
)

// Error is a typed, wrappable error used across provider, tool, store and
// security boundaries. Err is intentionally excluded from JSON so logging and
// event serialization do not accidentally duplicate sensitive payloads.
type Error struct {
	Code      ErrorCode `json:"code"`
	Op        string    `json:"op,omitempty"`
	Message   string    `json:"message,omitempty"`
	Retryable bool      `json:"retryable,omitempty"`
	// RetryAfter is a server-provided delay hint (for example from a 429 or
	// 503 Retry-After header). Zero means no hint.
	RetryAfter time.Duration `json:"-"`
	Err        error         `json:"-"`
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	prefix := string(e.Code)
	if e.Op != "" {
		prefix = e.Op + ": " + prefix
	}
	if e.Message == "" {
		if e.Err != nil {
			return prefix + ": " + e.Err.Error()
		}
		return prefix
	}
	if e.Err != nil {
		return prefix + ": " + e.Message + ": " + e.Err.Error()
	}
	return prefix + ": " + e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// ErrorCode returns the typed code, implementing a common interface used by
// Error and SequenceError.
func (e *Error) ErrorCode() ErrorCode {
	if e == nil {
		return CodeUnknown
	}
	return e.Code
}

// NewError creates a typed error.
func NewError(code ErrorCode, op, message string) *Error {
	return &Error{Code: code, Op: op, Message: message}
}

// WrapError wraps an existing error with a code and operation.
func WrapError(code ErrorCode, op string, err error) *Error {
	if err == nil {
		return nil
	}
	return &Error{Code: code, Op: op, Err: err}
}

// WrapErrorf wraps an error with a formatted message.
func WrapErrorf(code ErrorCode, op string, err error, format string, args ...any) *Error {
	if err == nil {
		return nil
	}
	return &Error{Code: code, Op: op, Message: fmt.Sprintf(format, args...), Err: err}
}

// CodeOf returns the first typed error code in the chain. It returns an empty
// code for nil and CodeUnknown when the error has no typed code.
func CodeOf(err error) ErrorCode {
	if err == nil {
		return ""
	}
	var coded interface{ ErrorCode() ErrorCode }
	if errors.As(err, &coded) {
		if code := coded.ErrorCode(); code != "" {
			return code
		}
	}
	return CodeUnknown
}

// IsCode reports whether err contains a typed error with the given code.
func IsCode(err error, code ErrorCode) bool {
	return err != nil && CodeOf(err) == code
}

// IsRetryable reports whether the first typed error in the chain is marked
// retryable.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	var typed *Error
	return errors.As(err, &typed) && typed.Retryable
}
