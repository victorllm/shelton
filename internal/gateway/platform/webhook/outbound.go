package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
)

const (
	// EventHeader labels outbound callback requests.
	EventHeader = "X-Shelton-Event"
	// MessageEventName is the outbound event value.
	MessageEventName = "message"
	maxCallbackBody  = 4 << 10
)

// APIError is a sanitized outbound callback failure. It never includes the
// callback URL, which may contain a private query token.
type APIError struct {
	Method      string
	Code        int
	Description string
	retryable   bool
	retryAfter  time.Duration
}

// Error implements error.
func (e *APIError) Error() string {
	if e == nil {
		return "webhook: <nil>"
	}
	if e.Code > 0 {
		return fmt.Sprintf("webhook %s: %s (code %d)", e.Method, e.Description, e.Code)
	}
	return fmt.Sprintf("webhook %s: %s", e.Method, e.Description)
}

// Retryable reports whether Delivery may retry the callback.
func (e *APIError) Retryable() bool { return e != nil && e.retryable }

// RetryAfter reports a server-requested delay.
func (e *APIError) RetryAfter() time.Duration {
	if e == nil {
		return 0
	}
	return e.retryAfter
}

type outboundPayload struct {
	ChatID   string `json:"chat_id"`
	ThreadID string `json:"thread_id,omitempty"`
	ReplyTo  string `json:"reply_to,omitempty"`
	Text     string `json:"text"`
	Markdown bool   `json:"markdown,omitempty"`
}

type callbackResponse struct {
	MessageID string `json:"message_id,omitempty"`
}

// Send POSTs one outbound message to the route's callback URL. Delivery owns
// retry budgeting; this method only classifies failures as retryable.
func (a *Adapter) Send(ctx context.Context, message gateway.OutboundMessage) (gateway.Receipt, error) {
	if ctx == nil {
		return gateway.Receipt{}, model.NewError(model.CodeInvalidInput, "webhook.send", "context is nil")
	}
	if len(message.Attachments) > 0 {
		return gateway.Receipt{}, model.NewError(model.CodeUnavailable, "webhook.send",
			"webhook callbacks do not support attachments")
	}
	if strings.TrimSpace(message.Text) == "" {
		return gateway.Receipt{}, model.NewError(model.CodeInvalidInput, "webhook.send", "message text is empty")
	}
	chatID := strings.TrimSpace(message.ChatID)
	if chatID == "" {
		return gateway.Receipt{}, model.NewError(model.CodeInvalidInput, "webhook.send", "chat id is empty")
	}
	threadID := strings.TrimSpace(message.ThreadID)
	route, ok := a.byChat[routeKey(chatID, threadID)]
	if !ok {
		return gateway.Receipt{}, model.NewError(model.CodeInvalidInput, "webhook.send",
			fmt.Sprintf("no webhook route for chat %q", chatID))
	}
	if route.callback == nil {
		return gateway.Receipt{}, model.NewError(model.CodeUnavailable, "webhook.send",
			fmt.Sprintf("webhook route %q has no callback_url", route.Path))
	}

	body, err := json.Marshal(outboundPayload{
		ChatID:   chatID,
		ThreadID: threadID,
		ReplyTo:  message.ReplyTo,
		Text:     message.Text,
		Markdown: message.Markdown,
	})
	if err != nil {
		return gateway.Receipt{}, model.WrapError(model.CodeInternal, "webhook.send", err)
	}
	timestamp := strconv.FormatInt(a.now().Unix(), 10)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, route.callback.String(), bytes.NewReader(body))
	if err != nil {
		return gateway.Receipt{}, model.NewError(model.CodeInvalidInput, "webhook.send",
			"callback url is invalid")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set(EventHeader, MessageEventName)
	request.Header.Set(TimestampHeader, timestamp)
	request.Header.Set(SignatureHeader,
		encodeSignature(signature(a.secret, timestamp, route.callback.RequestURI(), body)))

	response, err := a.client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return gateway.Receipt{}, model.WrapError(model.CodeCanceled, "webhook.send", ctx.Err())
		}
		return gateway.Receipt{}, &APIError{
			Method:      "callback",
			Description: "request failed",
			retryable:   true,
		}
	}
	defer func() { _ = response.Body.Close() }()
	responseBody, _ := io.ReadAll(io.LimitReader(response.Body, maxCallbackBody))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		code := response.StatusCode
		return gateway.Receipt{}, &APIError{
			Method:      "callback",
			Code:        code,
			Description: "callback returned a non-success status",
			retryable:   code == http.StatusTooManyRequests || code == http.StatusRequestTimeout || code >= 500,
			retryAfter:  retryAfter(response, a.now()),
		}
	}
	var result callbackResponse
	if len(responseBody) > 0 {
		_ = json.Unmarshal(responseBody, &result)
	}
	receipt := gateway.Receipt{}
	if id := strings.TrimSpace(result.MessageID); id != "" && len(id) <= maxMessageID {
		receipt.MessageIDs = []string{id}
	}
	return receipt, nil
}

func retryAfter(response *http.Response, now time.Time) time.Duration {
	raw := strings.TrimSpace(response.Header.Get("Retry-After"))
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(raw); err == nil {
		if seconds > 0 {
			return time.Duration(seconds) * time.Second
		}
		return 0
	}
	if when, err := http.ParseTime(raw); err == nil {
		if delay := when.Sub(now); delay > 0 {
			return delay
		}
	}
	return 0
}

var _ gateway.PlatformAdapter = (*Adapter)(nil)
var _ gateway.RetryableError = (*APIError)(nil)
