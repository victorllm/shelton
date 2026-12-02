package gateway

import (
	"errors"
	"fmt"
	"net/http"
)

// ErrorCode is a stable gateway control-plane error code (design.md §26.18.5).
// Lower layers keep using model.ErrorCode; the gateway maps failures to these
// codes at the control-plane boundary.
type ErrorCode string

const (
	ErrorCodeInvalidEnvelope    ErrorCode = "GATEWAY_INVALID_ENVELOPE"
	ErrorCodeUnsupported        ErrorCode = "GATEWAY_UNSUPPORTED"
	ErrorCodeUnauthorized       ErrorCode = "GATEWAY_UNAUTHORIZED"
	ErrorCodeRateLimited        ErrorCode = "GATEWAY_RATE_LIMITED"
	ErrorCodeQueueFull          ErrorCode = "GATEWAY_QUEUE_FULL"
	ErrorCodeDuplicate          ErrorCode = "GATEWAY_DUPLICATE"
	ErrorCodeExpired            ErrorCode = "GATEWAY_EXPIRED"
	ErrorCodeInvalidTransition  ErrorCode = "GATEWAY_INVALID_TRANSITION"
	ErrorCodeNotFound           ErrorCode = "GATEWAY_NOT_FOUND"
	ErrorCodeChannelUnavailable ErrorCode = "GATEWAY_CHANNEL_UNAVAILABLE"
	ErrorCodeDeliveryFailed     ErrorCode = "GATEWAY_DELIVERY_FAILED"
	ErrorCodeDeliveryUnknown    ErrorCode = "GATEWAY_DELIVERY_UNKNOWN"
	ErrorCodeLeaseLost          ErrorCode = "GATEWAY_LEASE_LOST"
	ErrorCodeInternal           ErrorCode = "GATEWAY_INTERNAL"
)

// Error is one gateway control-plane failure. Message is safe for logs and
// clients: it must never contain credentials, raw attachment paths, or message
// content.
type Error struct {
	Code    ErrorCode
	Op      string
	Message string
	Cause   error
}

// Error implements error.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	text := string(e.Code)
	if e.Op != "" {
		text += ": " + e.Op
	}
	if e.Message != "" {
		text += ": " + e.Message
	}
	// The cause is available through Unwrap for classification, but is not
	// rendered: platform and provider errors can contain credentials.
	return text
}

// Unwrap returns the underlying cause, if any.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// HTTPStatus maps the code to the documented local API status.
func (e *Error) HTTPStatus() int {
	if e == nil {
		return http.StatusInternalServerError
	}
	switch e.Code {
	case ErrorCodeInvalidEnvelope:
		return http.StatusBadRequest
	case ErrorCodeUnsupported:
		return http.StatusUnprocessableEntity
	case ErrorCodeUnauthorized:
		return http.StatusForbidden
	case ErrorCodeRateLimited:
		return http.StatusTooManyRequests
	case ErrorCodeQueueFull, ErrorCodeChannelUnavailable:
		return http.StatusServiceUnavailable
	case ErrorCodeDuplicate:
		return http.StatusOK
	case ErrorCodeExpired:
		return http.StatusGone
	case ErrorCodeInvalidTransition, ErrorCodeLeaseLost:
		return http.StatusConflict
	case ErrorCodeNotFound:
		return http.StatusNotFound
	case ErrorCodeDeliveryFailed:
		return http.StatusBadGateway
	case ErrorCodeDeliveryUnknown:
		return http.StatusAccepted
	default:
		return http.StatusInternalServerError
	}
}

// NewError constructs a gateway error with a safe message.
func NewError(code ErrorCode, op, message string) error {
	return &Error{Code: code, Op: op, Message: message}
}

// WrapError constructs a gateway error and preserves the underlying cause.
func WrapError(code ErrorCode, op, message string, cause error) error {
	return &Error{Code: code, Op: op, Message: message, Cause: cause}
}

// CodeOf returns the gateway error code carried by err, or an empty string when
// err is not a gateway control-plane error.
func CodeOf(err error) ErrorCode {
	var gatewayErr *Error
	if errors.As(err, &gatewayErr) {
		return gatewayErr.Code
	}
	return ""
}

// IsCode reports whether err is a gateway error with the given code.
func IsCode(err error, code ErrorCode) bool {
	return CodeOf(err) == code
}

func invalidEnvelope(format string, args ...any) error {
	return NewError(ErrorCodeInvalidEnvelope, "gateway.envelope", fmt.Sprintf(format, args...))
}
