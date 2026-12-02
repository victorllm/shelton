package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/security"
)

// InboundMapping identifies the channel that produced an inbound event. The
// channel name defaults to the adapter name; account disambiguates multiple
// connections of the same platform (an empty account is the default connection).
type InboundMapping struct {
	Channel      string
	Account      string
	AuthKind     AuthKind
	Capabilities Capabilities
}

// NewInboundFromEvent maps a normalized platform message to the unverified
// evidence a Channel hands to the gateway (design.md §26.18.2 implementation
// boundary). It preserves the platform message id, thread, reply target and
// attachment references, and carries the chat type in content.metadata so
// authorization can distinguish private and group conversations. The returned
// idempotency key is derived from the origin and is stable across redelivery.
func NewInboundFromEvent(event MessageEvent, mapping InboundMapping) (Inbound, error) {
	if err := event.Validate(); err != nil {
		return Inbound{}, WrapError(ErrorCodeInvalidEnvelope, "gateway.channel.inbound",
			"message event is invalid", err)
	}
	channelName := strings.TrimSpace(mapping.Channel)
	if channelName == "" {
		channelName = string(event.Platform)
	}
	if !validChannelName(channelName) {
		return Inbound{}, NewError(ErrorCodeInvalidEnvelope, "gateway.channel.inbound",
			"channel name is invalid")
	}
	if !mapping.AuthKind.Valid() {
		return Inbound{}, NewError(ErrorCodeInvalidEnvelope, "gateway.channel.inbound",
			"auth kind is invalid")
	}
	if err := validateAuthKindForChannel(ChannelExternal, mapping.AuthKind); err != nil {
		return Inbound{}, NewError(ErrorCodeInvalidEnvelope, "gateway.channel.inbound",
			"auth kind is invalid for an external channel")
	}
	account := strings.TrimSpace(mapping.Account)
	if !validMachineText(account, 0, maxAccountBytes) {
		return Inbound{}, NewError(ErrorCodeInvalidEnvelope, "gateway.channel.inbound",
			"account is invalid")
	}
	receivedAt := event.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = time.Now()
	}
	origin := Origin{
		Channel:           channelName,
		ChannelKind:       ChannelExternal,
		Account:           account,
		Peer:              event.ChatID,
		Thread:            event.ThreadID,
		PlatformMessageID: event.MessageID,
		ReceivedAt:        receivedAt.UTC(),
	}
	metadata, err := json.Marshal(struct {
		ChatType ChatType `json:"chat_type"`
	}{ChatType: event.ChatType})
	if err != nil {
		return Inbound{}, WrapError(ErrorCodeInternal, "gateway.channel.inbound",
			"encode content metadata", err)
	}
	inbound := Inbound{
		IdempotencyKey: DeriveIdempotencyKey(origin),
		Kind:           KindMessage,
		Origin:         origin,
		Claims: PrincipalClaims{
			Channel:     channelName,
			ExternalID:  event.UserID,
			DisplayName: event.UserName,
			AuthKind:    mapping.AuthKind,
		},
		Content: Content{
			Text:        event.Text,
			Attachments: inboundAttachments(event.Attachments),
			ReplyTo:     event.ReplyTo,
			Metadata:    metadata,
		},
		Capabilities: normalizeChannelCapabilities(mapping.Capabilities),
	}
	if err := inbound.Validate(); err != nil {
		return Inbound{}, err
	}
	return inbound, nil
}

func inboundAttachments(attachments []Attachment) []ContentAttachment {
	if len(attachments) == 0 {
		return nil
	}
	converted := make([]ContentAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		kind := ContentAttachmentFile
		switch attachment.Kind {
		case AttachmentImage:
			kind = ContentAttachmentImage
		case AttachmentAudio:
			kind = ContentAttachmentAudio
		case AttachmentVideo:
			kind = ContentAttachmentVideo
		case AttachmentDocument:
			kind = ContentAttachmentFile
		}
		converted = append(converted, ContentAttachment{
			Kind:     kind,
			Ref:      attachment.FileID,
			FileName: attachment.FileName,
			MIMEType: attachment.MIMEType,
			Size:     attachment.Size,
		})
	}
	return converted
}

func normalizeChannelCapabilities(capabilities Capabilities) Capabilities {
	if capabilities.MaxTextLength <= 0 || capabilities.MaxTextLength > 1_000_000 {
		capabilities.MaxTextLength = defaultTextLimit
	}
	if capabilities.MaxAttachmentBytes < 0 {
		capabilities.MaxAttachmentBytes = 0
	}
	return capabilities
}

// PlatformChannelOptions configures a Channel that wraps a v1 PlatformAdapter.
type PlatformChannelOptions struct {
	// Adapter is the platform connection to wrap. Required.
	Adapter PlatformAdapter
	// Channel overrides the channel name. Defaults to Adapter.Name().
	Channel string
	// Account identifies this connection when one platform has several.
	Account string
	// AuthKind is the proof the gateway should verify for claims from this
	// channel. External channels accept pairing, allowlist or hmac.
	AuthKind AuthKind
	// MediaRoots resolve outbound attachment references. Envelopes carry
	// references only; the actual path is resolved here, under PathGuard
	// containment, and never written back to the outbox or logs.
	MediaRoots []*security.PathGuard
	// MediaMounts resolve prefixed references ("<prefix>/<relative path>").
	// Mounts are consulted before bare MediaRoots so a reference names the
	// exact root it came from.
	MediaMounts []MediaMount
	// Logger defaults to slog.Default.
	Logger *slog.Logger
}

// PlatformChannel adapts a v1 PlatformAdapter to the control-plane Channel
// contract. It only normalizes and forwards events: it never writes the Store,
// calls the runtime or parses business commands.
type PlatformChannel struct {
	name         string
	account      string
	authKind     AuthKind
	adapter      PlatformAdapter
	capabilities Capabilities
	mediaRoots   []*security.PathGuard
	mediaMounts  []MediaMount
	logger       *slog.Logger

	mu      sync.Mutex
	state   channelState
	lastErr error
}

type channelState int

const (
	channelStopped channelState = iota
	channelStarting
	channelRunning
	channelStopping
)

var _ Channel = (*PlatformChannel)(nil)

// NewPlatformChannel validates options and builds a PlatformChannel. It
// performs no network I/O.
func NewPlatformChannel(options PlatformChannelOptions) (*PlatformChannel, error) {
	if options.Adapter == nil {
		return nil, model.NewError(model.CodeInvalidInput, "gateway.channel", "adapter is nil")
	}
	name := strings.TrimSpace(options.Channel)
	if name == "" {
		name = strings.TrimSpace(options.Adapter.Name())
	}
	if !validChannelName(name) {
		return nil, model.NewError(model.CodeInvalidInput, "gateway.channel",
			fmt.Sprintf("channel name %q is invalid", name))
	}
	if err := validateAuthKindForChannel(ChannelExternal, options.AuthKind); err != nil {
		return nil, model.NewError(model.CodeInvalidInput, "gateway.channel",
			"auth kind must be pairing, allowlist or hmac for an external channel")
	}
	account := strings.TrimSpace(options.Account)
	if !validMachineText(account, 0, maxAccountBytes) {
		return nil, model.NewError(model.CodeInvalidInput, "gateway.channel", "account is invalid")
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	roots := make([]*security.PathGuard, 0, len(options.MediaRoots))
	for _, guard := range options.MediaRoots {
		if guard != nil {
			roots = append(roots, guard)
		}
	}
	mounts := make([]MediaMount, 0, len(options.MediaMounts))
	for _, mount := range options.MediaMounts {
		if mount.Guard != nil && validMediaMountPrefix(mount.Prefix) {
			mounts = append(mounts, mount)
		}
	}
	return &PlatformChannel{
		name:         name,
		account:      account,
		authKind:     options.AuthKind,
		adapter:      options.Adapter,
		capabilities: normalizeChannelCapabilities(options.Adapter.Capabilities()),
		mediaRoots:   roots,
		mediaMounts:  mounts,
		logger:       logger,
		state:        channelStopped,
	}, nil
}

// Name implements Channel.
func (c *PlatformChannel) Name() string { return c.name }

// Kind implements Channel.
func (c *PlatformChannel) Kind() ChannelKind { return ChannelExternal }

// Capabilities implements Channel.
func (c *PlatformChannel) Capabilities() Capabilities { return c.capabilities }

// Start implements Channel. The bridge reports sink failures through the
// adapter's optional InboundResultSink extension; adapters without it keep the
// v1 best-effort behavior.
func (c *PlatformChannel) Start(ctx context.Context, sink InboundEventSink) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "gateway.channel.start", "context is nil")
	}
	if sink == nil {
		return model.NewError(model.CodeInvalidInput, "gateway.channel.start", "inbound sink is nil")
	}
	c.mu.Lock()
	if c.state != channelStopped {
		c.mu.Unlock()
		return NewError(ErrorCodeInvalidTransition, "gateway.channel.start", "channel is already running")
	}
	c.state = channelStarting
	c.mu.Unlock()

	bridge := &platformChannelBridge{channel: c, sink: sink}
	err := c.adapter.Start(ctx, bridge)
	c.mu.Lock()
	if err != nil {
		c.state = channelStopped
		c.mu.Unlock()
		return err
	}
	if c.state == channelStopping {
		// Stop raced with Start and has already stopped the adapter.
		c.mu.Unlock()
		return nil
	}
	c.state = channelRunning
	c.lastErr = nil
	c.mu.Unlock()
	c.logger.Info("gateway channel started",
		observability.Component("gateway.channel"),
		slog.String("channel", c.name))
	return nil
}

// Stop implements Channel. It stops the adapter and is safe to call more than
// once or concurrently.
func (c *PlatformChannel) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	switch c.state {
	case channelStopped, channelStopping:
		c.mu.Unlock()
		return nil
	}
	c.state = channelStopping
	c.mu.Unlock()

	err := c.adapter.Stop(ctx)
	c.mu.Lock()
	c.state = channelStopped
	c.mu.Unlock()
	if err != nil {
		return err
	}
	c.logger.Info("gateway channel stopped",
		observability.Component("gateway.channel"),
		slog.String("channel", c.name))
	return nil
}

// Health implements Channel. A channel that is not running is unavailable; a
// running channel is degraded after an inbound event was not accepted until a
// later event succeeds.
func (c *PlatformChannel) Health() Health {
	c.mu.Lock()
	state, lastErr := c.state, c.lastErr
	c.mu.Unlock()
	checkedAt := time.Now().UTC()
	if state != channelRunning {
		return Health{Status: HealthUnavailable, Detail: "channel is not running", CheckedAt: checkedAt}
	}
	if lastErr != nil {
		return Health{Status: HealthDegraded, Detail: "last inbound event was not accepted", CheckedAt: checkedAt}
	}
	return Health{Status: HealthHealthy, CheckedAt: checkedAt}
}

// Send implements Channel. It maps an outbound envelope onto the adapter's
// normalized message and classifies failures for the outbox. Unsupported media
// is a structured GATEWAY_UNSUPPORTED failure; Markdown is disabled when the
// channel does not advertise it.
func (c *PlatformChannel) Send(ctx context.Context, envelope Envelope) (Receipt, error) {
	return c.send(ctx, envelope, true)
}

// SendPlain sends the same envelope without Markdown formatting. The outbox
// uses it as the parity-preserving fallback when a formatted message is
// rejected by the platform.
func (c *PlatformChannel) SendPlain(ctx context.Context, envelope Envelope) (Receipt, error) {
	return c.send(ctx, envelope, false)
}

func (c *PlatformChannel) send(ctx context.Context, envelope Envelope, markdown bool) (Receipt, error) {
	if ctx == nil {
		return Receipt{}, model.NewError(model.CodeInvalidInput, "gateway.channel.send", "context is nil")
	}
	if err := envelope.Validate(); err != nil {
		return Receipt{}, err
	}
	if envelope.Direction != DirectionOutbound {
		return Receipt{}, NewError(ErrorCodeInvalidEnvelope, "gateway.channel.send",
			"channel can only send outbound envelopes")
	}
	delivery := envelope.Target.Delivery
	if delivery.Channel != c.name {
		return Receipt{}, NewError(ErrorCodeInvalidEnvelope, "gateway.channel.send",
			"delivery target belongs to another channel")
	}
	text := envelope.Content.Text
	if strings.TrimSpace(text) == "" && len(envelope.Content.Attachments) == 0 {
		return Receipt{}, NewChannelError(ChannelErrorPermanent, "outbound message is empty", nil)
	}
	// Splitting is the outbound delivery layer's job; a channel that receives
	// an oversized un-split message reports the capability failure instead of
	// letting the platform truncate or reject it after partial delivery.
	if c.capabilities.MaxTextLength > 0 && len([]rune(text)) > c.capabilities.MaxTextLength {
		return Receipt{}, NewChannelError(ChannelErrorUnsupported,
			"text exceeds the channel limit; split before sending", nil)
	}
	attachments, err := c.outboundAttachments(envelope.Content.Attachments)
	if err != nil {
		return Receipt{}, err
	}
	message := OutboundMessage{
		ChatID:      delivery.Peer,
		ThreadID:    delivery.Thread,
		ReplyTo:     envelope.Content.ReplyTo,
		Text:        text,
		Markdown:    markdown && c.capabilities.Markdown,
		Attachments: attachments,
	}
	receipt, err := c.adapter.Send(ctx, message)
	if err != nil {
		return Receipt{}, classifyChannelSendError(err)
	}
	return receipt, nil
}

func (c *PlatformChannel) outboundAttachments(attachments []ContentAttachment) ([]OutboundAttachment, error) {
	if len(attachments) == 0 {
		return nil, nil
	}
	if !c.capabilities.Media {
		return nil, NewChannelError(ChannelErrorUnsupported,
			"channel does not support media attachments", nil)
	}
	converted := make([]OutboundAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		if c.capabilities.MaxAttachmentBytes > 0 && attachment.Size > c.capabilities.MaxAttachmentBytes {
			return nil, NewChannelError(ChannelErrorUnsupported,
				"attachment exceeds the channel size limit", nil)
		}
		path, err := c.resolveOutboundAttachment(attachment)
		if err != nil {
			return nil, err
		}
		converted = append(converted, OutboundAttachment{
			Path:     path,
			FileName: attachment.FileName,
			MIMEType: attachment.MIMEType,
			// Only images may use a platform's photo path; everything else is
			// sent as a document so audio/video keep their bytes intact.
			Document: attachment.Kind != ContentAttachmentImage,
		})
	}
	return converted, nil
}

// resolveOutboundAttachment maps an envelope reference to a local path under
// one of the configured media roots. Errors never include the raw reference so
// a rejected escape path cannot leak into logs or delivery receipts.
func (c *PlatformChannel) resolveOutboundAttachment(attachment ContentAttachment) (string, error) {
	ref := attachment.Ref
	for _, mount := range c.mediaMounts {
		prefix := mount.Prefix + "/"
		if !strings.HasPrefix(ref, prefix) {
			continue
		}
		relative := strings.TrimPrefix(ref, prefix)
		if relative == "" {
			continue
		}
		resolved, err := mount.Guard.Resolve(relative, security.ReadPath)
		if err != nil {
			continue
		}
		if sensitiveMediaName(filepath.Base(resolved)) {
			return "", NewChannelError(ChannelErrorPermanent,
				"attachment is sensitive and cannot be sent", nil)
		}
		return resolved, nil
	}
	for _, guard := range c.mediaRoots {
		if guard == nil {
			continue
		}
		resolved, err := guard.Resolve(attachment.Ref, security.ReadPath)
		if err != nil {
			continue
		}
		if sensitiveMediaName(filepath.Base(resolved)) {
			return "", NewChannelError(ChannelErrorPermanent,
				"attachment is sensitive and cannot be sent", nil)
		}
		return resolved, nil
	}
	return "", NewChannelError(ChannelErrorPermanent,
		"attachment reference is not resolvable", nil)
}

// classifyChannelSendError maps a v1 adapter error onto the fixed control-plane
// classification. Unclassified failures are Unknown because the message may
// already have reached the platform; retrying without reconciliation could
// duplicate it.
func classifyChannelSendError(err error) error {
	if err == nil {
		return nil
	}
	var channelErr *ChannelError
	if errors.As(err, &channelErr) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return &ChannelError{
			Kind:    ChannelErrorUnknown,
			Message: "send outcome is unknown after cancellation",
			Cause:   err,
		}
	}
	if retryAfter, retryable := IsRetryable(err); retryable {
		kind := ChannelErrorRetryable
		message := "send failed; retry may succeed"
		if retryAfter > 0 {
			kind = ChannelErrorRateLimited
			message = "send was rate limited"
		}
		return &ChannelError{
			Kind:            kind,
			Message:         message,
			RetryAfterDelay: retryAfter,
			Cause:           err,
		}
	}
	switch model.CodeOf(err) {
	case model.CodeInvalidInput, model.CodeInvalidMessage, model.CodeUnauthorized,
		model.CodeForbidden, model.CodeNotFound, model.CodeSecurity:
		return &ChannelError{
			Kind:    ChannelErrorPermanent,
			Message: "send failed permanently",
			Cause:   err,
		}
	case model.CodeRateLimited:
		return &ChannelError{
			Kind:    ChannelErrorRateLimited,
			Message: "send was rate limited",
			Cause:   err,
		}
	case model.CodeUnavailable, model.CodeProvider:
		return &ChannelError{
			Kind:    ChannelErrorRetryable,
			Message: "send failed; channel is unavailable",
			Cause:   err,
		}
	default:
		return &ChannelError{
			Kind:    ChannelErrorUnknown,
			Message: "send outcome is unknown",
			Cause:   err,
		}
	}
}

func (c *PlatformChannel) mapping() InboundMapping {
	return InboundMapping{
		Channel:      c.name,
		Account:      c.account,
		AuthKind:     c.authKind,
		Capabilities: c.capabilities,
	}
}

func (c *PlatformChannel) recordInboundResult(err error) {
	c.mu.Lock()
	c.lastErr = err
	c.mu.Unlock()
}

type platformChannelBridge struct {
	channel *PlatformChannel
	sink    InboundEventSink
}

var _ InboundSink = (*platformChannelBridge)(nil)
var _ InboundResultSink = (*platformChannelBridge)(nil)

func (b *platformChannelBridge) Deliver(ctx context.Context, event MessageEvent) {
	_ = b.DeliverResult(ctx, event)
}

func (b *platformChannelBridge) DeliverResult(ctx context.Context, event MessageEvent) error {
	inbound, err := NewInboundFromEvent(event, b.channel.mapping())
	if err != nil {
		b.fail(event, err)
		return err
	}
	if err := b.sink.Deliver(ctx, inbound); err != nil {
		b.fail(event, err)
		return err
	}
	b.channel.recordInboundResult(nil)
	return nil
}

func (b *platformChannelBridge) fail(event MessageEvent, err error) {
	b.channel.recordInboundResult(err)
	b.channel.logger.Warn("gateway channel inbound event was not accepted",
		observability.Component("gateway.channel"),
		slog.String("channel", b.channel.name),
		slog.String("platform_message_id", event.MessageID),
		observability.Err(err))
}
