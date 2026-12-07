package openaichat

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

// contractErrorf reports a provider response that does not match the
// documented API contract. Such errors are not retryable.
func (c *Client) contractErrorf(format string, args ...any) *model.Error {
	return &model.Error{
		Code:    model.CodeProvider,
		Op:      "openai_chat.response",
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

// httpError converts a non-2xx response into a typed provider error. The body
// is read with a small bound and sanitized before it reaches an error message.
func (c *Client) httpError(response *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(response.Body, maxErrorBodyBytes))
	code, retryable := classifyStatus(response.StatusCode)
	if response.StatusCode == http.StatusBadRequest && isContextOverflow(body) {
		code = model.CodeContextOverflow
		retryable = false
	}
	message := fmt.Sprintf("provider returned HTTP %d", response.StatusCode)
	if detail := c.sanitize(apiErrorMessage(body)); detail != "" {
		message += ": " + detail
	}
	return &model.Error{
		Code:       code,
		Op:         "openai_chat.http",
		Message:    message,
		Retryable:  retryable,
		RetryAfter: provider.RetryAfter(response.Header),
	}
}

// isContextOverflow recognizes provider-specific ways of reporting that the
// request exceeded the model context window. OpenAI-compatible endpoints use
// several different codes and messages for the same condition.
func isContextOverflow(body []byte) bool {
	var envelope struct {
		Error *struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	text := strings.ToLower(string(body))
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.Error != nil {
		text = strings.ToLower(envelope.Error.Code + " " + envelope.Error.Type + " " + envelope.Error.Message)
	}
	markers := []string{
		"context_length_exceeded",
		"maximum context length",
		"context window exceeded",
		"exceeds the context window",
		"context window is",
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
	case http.StatusTooManyRequests:
		return model.CodeRateLimited, true
	}
	if status >= 500 {
		return model.CodeProvider, true
	}
	return model.CodeProvider, false
}

// apiErrorMessage extracts a human-readable message from the common OpenAI
// error envelope, falling back to the raw body for compatible endpoints.
func apiErrorMessage(body []byte) string {
	var envelope struct {
		Error *struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.Error != nil {
		message := strings.TrimSpace(envelope.Error.Message)
		if message != "" {
			if kind := strings.TrimSpace(envelope.Error.Type); kind != "" {
				return kind + ": " + message
			}
			return message
		}
	}
	return strings.TrimSpace(string(body))
}

// classifyTransportError separates caller cancellation, timeouts, and generic
// transport failures so the agent can decide whether to retry or fall back.
func classifyTransportError(parent, request context.Context, err error) error {
	if parent.Err() == context.Canceled {
		return model.WrapError(model.CodeCanceled, "openai_chat.transport", err)
	}
	if errors.Is(err, context.DeadlineExceeded) ||
		request.Err() == context.DeadlineExceeded ||
		parent.Err() == context.DeadlineExceeded {
		return &model.Error{
			Code:      model.CodeTimeout,
			Op:        "openai_chat.transport",
			Message:   "provider request timed out",
			Retryable: true,
			Err:       err,
		}
	}
	if errors.Is(err, context.Canceled) || request.Err() == context.Canceled {
		return model.WrapError(model.CodeCanceled, "openai_chat.transport", err)
	}
	return &model.Error{
		Code:      model.CodeUnavailable,
		Op:        "openai_chat.transport",
		Message:   "provider request failed",
		Retryable: true,
		Err:       err,
	}
}

// readResponseBody reads at most limit+1 bytes so oversized bodies are detected
// without buffering them.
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
			Op:      "openai_chat.response",
			Message: err.Error(),
		}
	}
	if ctx.Err() == context.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
		return &model.Error{
			Code:      model.CodeTimeout,
			Op:        "openai_chat.transport",
			Message:   "timed out reading provider response",
			Retryable: true,
			Err:       err,
		}
	}
	if ctx.Err() == context.Canceled || errors.Is(err, context.Canceled) {
		return model.WrapError(model.CodeCanceled, "openai_chat.transport", err)
	}
	return &model.Error{
		Code:      model.CodeUnavailable,
		Op:        "openai_chat.transport",
		Message:   "failed to read provider response",
		Retryable: true,
		Err:       err,
	}
}
