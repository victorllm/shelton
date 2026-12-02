// Package gateway defines the platform-neutral contract between messaging
// adapters and the Shelton agent runtime (design.md §13).
//
// Adapters translate one platform's wire protocol into MessageEvent values and
// implement Send for outbound delivery. Authorization, command routing, session
// keys, queueing and retry policy live above the adapter so every platform
// shares the same behavior.
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"shelton/internal/model"
)

// Platform is the normalized platform name used in session keys.
type Platform string

const (
	// PlatformTelegram is the Telegram messaging platform.
	PlatformTelegram Platform = "telegram"
	// PlatformWebhook is the generic HMAC-authenticated HTTP webhook platform.
	PlatformWebhook Platform = "webhook"
)

// ChatType is the normalized conversation kind.
type ChatType string

const (
	ChatPrivate ChatType = "private"
	ChatGroup   ChatType = "group"
	ChatChannel ChatType = "channel"
)

// Valid reports whether the chat type is one the gateway understands.
func (c ChatType) Valid() bool {
	switch c {
	case ChatPrivate, ChatGroup, ChatChannel:
		return true
	default:
		return false
	}
}

// AttachmentKind classifies inbound media.
type AttachmentKind string

const (
	AttachmentImage    AttachmentKind = "image"
	AttachmentDocument AttachmentKind = "document"
	AttachmentAudio    AttachmentKind = "audio"
	AttachmentVideo    AttachmentKind = "video"
)

// Attachment is one normalized inbound media item. FileID is platform
// specific and is only passed back to the same adapter.
type Attachment struct {
	Kind     AttachmentKind `json:"kind"`
	FileID   string         `json:"file_id"`
	FileName string         `json:"file_name,omitempty"`
	MIMEType string         `json:"mime_type,omitempty"`
	Size     int64          `json:"size,omitempty"`
}

// MessageEvent is the normalized inbound message from design.md §13.1. Text
// is plain user content; adapters strip bot mentions and command suffixes
// before delivering it.
type MessageEvent struct {
	Platform    Platform     `json:"platform"`
	ChatType    ChatType     `json:"chat_type"`
	ChatID      string       `json:"chat_id"`
	ThreadID    string       `json:"thread_id,omitempty"`
	UserID      string       `json:"user_id"`
	UserName    string       `json:"user_name,omitempty"`
	MessageID   string       `json:"message_id"`
	Text        string       `json:"text,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	ReplyTo     string       `json:"reply_to,omitempty"`
	ReceivedAt  time.Time    `json:"received_at"`
	// Raw is bounded adapter-specific data for diagnostics only. It must not
	// be logged or inserted into prompts.
	Raw json.RawMessage `json:"raw,omitempty"`
}

// Validate checks the fields the gateway needs to route an event.
func (e MessageEvent) Validate() error {
	if e.Platform == "" {
		return model.NewError(model.CodeInvalidInput, "gateway.event", "platform is empty")
	}
	if !e.ChatType.Valid() {
		return model.NewError(model.CodeInvalidInput, "gateway.event",
			fmt.Sprintf("unsupported chat type %q", e.ChatType))
	}
	if e.ChatID == "" {
		return model.NewError(model.CodeInvalidInput, "gateway.event", "chat id is empty")
	}
	if e.UserID == "" {
		return model.NewError(model.CodeInvalidInput, "gateway.event", "user id is empty")
	}
	if e.MessageID == "" {
		return model.NewError(model.CodeInvalidInput, "gateway.event", "message id is empty")
	}
	return nil
}

// InboundSink receives normalized events. Deliver is called synchronously by
// the adapter; implementations should return promptly.
type InboundSink interface {
	Deliver(ctx context.Context, event MessageEvent)
}

// InboundSinkFunc adapts a function to InboundSink.
type InboundSinkFunc func(ctx context.Context, event MessageEvent)

// Deliver implements InboundSink.
func (f InboundSinkFunc) Deliver(ctx context.Context, event MessageEvent) { f(ctx, event) }

// InboundResultSink is the optional error-reporting variant of InboundSink. An
// adapter that can withhold its platform acknowledgement (for example an HTTP
// webhook returning 5xx) uses it when the configured sink implements it. Plain
// InboundSink implementations keep the v1 best-effort behavior.
type InboundResultSink interface {
	DeliverResult(ctx context.Context, event MessageEvent) error
}

// InboundResultSinkFunc adapts a function to InboundResultSink. The returned
// value also implements InboundSink so it can be passed to adapter.Start.
type InboundResultSinkFunc func(ctx context.Context, event MessageEvent) error

// Deliver implements InboundSink.
func (f InboundResultSinkFunc) Deliver(ctx context.Context, event MessageEvent) {
	_ = f(ctx, event)
}

// DeliverResult implements InboundResultSink.
func (f InboundResultSinkFunc) DeliverResult(ctx context.Context, event MessageEvent) error {
	return f(ctx, event)
}

// OutboundAttachment is one local file to send. Document forces document
// delivery even when the file is an image.
type OutboundAttachment struct {
	Path     string `json:"path"`
	FileName string `json:"file_name,omitempty"`
	MIMEType string `json:"mime_type,omitempty"`
	Document bool   `json:"document,omitempty"`
}

// OutboundMessage is one normalized outbound message. The adapter applies its
// own size limit; Delivery splits text before calling Send.
type OutboundMessage struct {
	ChatID      string               `json:"chat_id"`
	ThreadID    string               `json:"thread_id,omitempty"`
	ReplyTo     string               `json:"reply_to,omitempty"`
	Text        string               `json:"text,omitempty"`
	Markdown    bool                 `json:"markdown,omitempty"`
	Attachments []OutboundAttachment `json:"attachments,omitempty"`
}

// Receipt reports the platform message ids created by Send.
type Receipt struct {
	MessageIDs []string `json:"message_ids,omitempty"`
}

// Validate checks that a channel receipt is bounded machine text. A Channel's
// return value is untrusted for persistence: a compromised adapter must not be
// able to put unbounded or control-character data into an outbox receipt.
func (r Receipt) Validate() error {
	if len(r.MessageIDs) > maxReceiptMessageIDs {
		return NewError(ErrorCodeInternal, "gateway.receipt", "receipt has too many message ids")
	}
	for _, id := range r.MessageIDs {
		if !validMachineText(id, 1, maxReceiptMessageIDBytes) {
			return NewError(ErrorCodeInternal, "gateway.receipt", "receipt message id is invalid")
		}
	}
	return nil
}

// Capabilities describes a platform's message limits and features. The
// control-plane fields extend the v1 adapter surface (design.md §26.18.3).
type Capabilities struct {
	MaxTextLength int  `json:"max_text_length"`
	Markdown      bool `json:"markdown"`
	Media         bool `json:"media"`
	Threads       bool `json:"threads"`
	Edit          bool `json:"edit"`
	Typing        bool `json:"typing"`

	Approval           bool  `json:"approval"`
	Streaming          bool  `json:"streaming"`
	Commands           bool  `json:"commands"`
	MaxAttachmentBytes int64 `json:"max_attachment_bytes,omitempty"`
	IdempotentSend     bool  `json:"idempotent_send"`
}

// PlatformAdapter is the v1 adapter interface from design.md §13.1.
//
// Start validates credentials and starts the adapter's receive loop, returning
// once it is running. Stop cancels the loop and waits for it to exit. Both are
// idempotent enough for shutdown paths to call Stop unconditionally.
type PlatformAdapter interface {
	Name() string
	Start(ctx context.Context, sink InboundSink) error
	Stop(ctx context.Context) error
	Send(ctx context.Context, message OutboundMessage) (Receipt, error)
	Capabilities() Capabilities
}

// AttachmentFetcher is implemented by adapters that can download inbound
// media. The adapter must write at most limit bytes and return the count.
type AttachmentFetcher interface {
	FetchAttachment(ctx context.Context, attachment Attachment, w io.Writer, limit int64) (int64, error)
}

// TypingNotifier is implemented by adapters that expose a typing indicator.
// Failures are best-effort and never block message handling.
type TypingNotifier interface {
	Typing(ctx context.Context, chatID, threadID string) error
}

// RetryableError lets an adapter classify a Send failure without exposing
// platform-specific error types to Delivery.
type RetryableError interface {
	error
	Retryable() bool
	RetryAfter() time.Duration
}

// IsRetryable reports whether err asks Delivery to retry and how long to wait.
func IsRetryable(err error) (time.Duration, bool) {
	var retryable RetryableError
	if errors.As(err, &retryable) && retryable.Retryable() {
		return retryable.RetryAfter(), true
	}
	return 0, false
}
