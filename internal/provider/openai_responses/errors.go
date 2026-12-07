package openairesponses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/provider"
)

const (
	maxErrorBodyBytes int64 = 8 << 10
	maxErrorTextRunes       = 400
)

var errResponseTooLarge = errors.New("provider response exceeds the size limit")

type wireError struct {
	Code    string `json:"code"`
	Type    string `json:"type"`
	Message string `json:"message"`
	Param   string `json:"param"`
}

// contractErrorf reports a provider response that does not match the
// documented API contract. Such errors are not retryable.
func (c *Client) contractErrorf(format string, args ...any) *model.Error {
	return &model.Error{
		Code:    model.CodeProvider,
		Op:      "openai_responses.response",
		Message: c.sanitize(fmt.Sprintf(format, args...)),
	}
}

// sanitize redacts secrets from provider-controlled text and bounds its size.
// The client's actual API key is removed explicitly so even non-standard key
// formats cannot leak through an error echo.
func (c *Client) sanitize(text string) string {
	if c.apiKey != "" && len(c.apiKey) >= 4 {
		text = strings.ReplaceAll(text, c.apiKey, observability.Redacted)
	}
	text = observability.RedactString(text)
	text = strings.Join(strings.Fields(text), " ")
	return truncateRunes(text, maxErrorTextRunes)
}

func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "..."
}

// responseError converts an error object carried inside a failed response or
// SSE event into a typed error.
func (c *Client) responseError(wireErr *wireError) error {
	code := ""
	detail := ""
	if wireErr != nil {
		code = strings.TrimSpace(wireErr.Code)
		if code == "" {
			code = strings.TrimSpace(wireErr.Type)
		}
		detail = strings.TrimSpace(wireErr.Message)
		if detail == "" {
			detail = strings.TrimSpace(wireErr.Type)
		}
	}
	if detail == "" {
		detail = "provider returned an error object"
	}
	if code != "" {
		detail = strings.TrimSpace(code + ": " + detail)
	}
	mapped, retryable := classifyProviderError(code, detail)
	return &model.Error{
		Code:      mapped,
		Op:        "openai_responses.response",
		Message:   c.sanitize(detail),
		Retryable: retryable,
	}
}

func classifyProviderError(code, detail string) (model.ErrorCode, bool) {
	normalized := strings.ToLower(strings.TrimSpace(code))
	text := strings.ToLower(detail)
	switch normalized {
	case "invalid_api_key", "authentication_error":
		return model.CodeUnauthorized, false
	case "insufficient_quota", "billing_hard_limit_reached":
		return model.CodeForbidden, false
	case "rate_limit_exceeded", "rate_limit_error":
		return model.CodeRateLimited, true
	case "context_length_exceeded", "request_too_large":
		return model.CodeContextOverflow, false
	case "server_error", "internal_error":
		return model.CodeProvider, true
	case "invalid_request_error":
		if isContextOverflowText(text) {
			return model.CodeContextOverflow, false
		}
		return model.CodeProvider, false
	}
	if isContextOverflowText(text) {
		return model.CodeContextOverflow, false
	}
	return model.CodeProvider, false
}

// httpError converts a non-2xx response into a typed provider error. The body
// is read with a small bound and sanitized before it reaches an error message.
func (c *Client) httpError(response *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(response.Body, maxErrorBodyBytes))
	code, retryable := classifyStatus(response.StatusCode)
	if isContextOverflow(body) {
		code = model.CodeContextOverflow
		retryable = false
	}
	message := fmt.Sprintf("provider returned HTTP %d", response.StatusCode)
	if detail := c.sanitize(apiErrorMessage(body)); detail != "" {
		message += ": " + detail
	}
	return &model.Error{
		Code:       code,
		Op:         "openai_responses.http",
		Message:    message,
		Retryable:  retryable,
		RetryAfter: provider.RetryAfter(response.Header),
	}
}

func classifyStatus(status int) (code model.ErrorCode, retryable bool) {
	switch status {
	case http.StatusUnauthorized:
		return model.CodeUnauthorized, false
	case http.StatusForbidden:
		return model.CodeForbidden, false
	case http.StatusNotFound:
		return model.CodeNotFound, false
	case http.StatusRequestTimeout:
		return model.CodeTimeout, true
	case http.StatusConflict:
		return model.CodeConflict, false
	case http.StatusRequestEntityTooLarge:
		return model.CodeContextOverflow, false
	case http.StatusTooManyRequests:
		return model.CodeRateLimited, true
	}
	if status >= 500 {
		return model.CodeProvider, true
	}
	return model.CodeProvider, false
}

func apiErrorMessage(body []byte) string {
	var envelope struct {
		Error *wireError `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.Error != nil {
		message := strings.TrimSpace(envelope.Error.Message)
		if message != "" {
			code := strings.TrimSpace(envelope.Error.Code)
			if code == "" {
				code = strings.TrimSpace(envelope.Error.Type)
			}
			if code != "" {
				return code + ": " + message
			}
			return message
		}
	}
	return strings.TrimSpace(string(body))
}

func isContextOverflow(body []byte) bool {
	text := strings.ToLower(string(body))
	var envelope struct {
		Error *wireError `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.Error != nil {
		text = strings.ToLower(envelope.Error.Code + " " + envelope.Error.Type + " " + envelope.Error.Message)
	}
	return isContextOverflowText(text)
}

func isContextOverflowText(text string) bool {
	markers := []string{
		"context_length_exceeded",
		"maximum context length",
		"context window exceeded",
		"exceeds the context window",
		"too many tokens",
		"prompt is too long",
		"input is too long",
		"reduce the length of the messages",
	}
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// classifyTransportError separates caller cancellation, timeouts, and generic
// transport failures so the agent can decide whether to retry or fall back.
func classifyTransportError(parent, request context.Context, err error) error {
	if parent.Err() == context.Canceled {
		return model.WrapError(model.CodeCanceled, "openai_responses.transport", err)
	}
	if errors.Is(err, context.DeadlineExceeded) ||
		request.Err() == context.DeadlineExceeded ||
		parent.Err() == context.DeadlineExceeded {
		return &model.Error{
			Code:      model.CodeTimeout,
			Op:        "openai_responses.transport",
			Message:   "provider request timed out",
			Retryable: true,
			Err:       err,
		}
	}
	if errors.Is(err, context.Canceled) || request.Err() == context.Canceled {
		return model.WrapError(model.CodeCanceled, "openai_responses.transport", err)
	}
	return &model.Error{
		Code:      model.CodeUnavailable,
		Op:        "openai_responses.transport",
		Message:   "provider request failed",
		Retryable: true,
		Err:       err,
	}
}

func readResponseBody(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w (%d byte limit)", errResponseTooLarge, limit)
	}
	return data, nil
}

func classifyReadError(ctx context.Context, err error) error {
	if errors.Is(err, errResponseTooLarge) {
		return &model.Error{
			Code:    model.CodeProvider,
			Op:      "openai_responses.response",
			Message: err.Error(),
		}
	}
	if ctx.Err() == context.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
		return &model.Error{
			Code:      model.CodeTimeout,
			Op:        "openai_responses.transport",
			Message:   "timed out reading provider response",
			Retryable: true,
			Err:       err,
		}
	}
	if ctx.Err() == context.Canceled || errors.Is(err, context.Canceled) {
		return model.WrapError(model.CodeCanceled, "openai_responses.transport", err)
	}
	return &model.Error{
		Code:      model.CodeUnavailable,
		Op:        "openai_responses.transport",
		Message:   "failed to read provider response",
		Retryable: true,
		Err:       err,
	}
}
