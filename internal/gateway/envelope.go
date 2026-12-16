package gateway

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"time"
)

// Direction distinguishes inbound, outbound and internal control-plane events.
type Direction string

const (
	DirectionInbound  Direction = "inbound"
	DirectionOutbound Direction = "outbound"
	DirectionInternal Direction = "internal"
)

// Valid reports whether the direction is known.
func (d Direction) Valid() bool {
	switch d {
	case DirectionInbound, DirectionOutbound, DirectionInternal:
		return true
	default:
		return false
	}
}

// EnvelopeKind classifies the payload carried by an Envelope.
type EnvelopeKind string

const (
	KindMessage          EnvelopeKind = "message"
	KindCommand          EnvelopeKind = "command"
	KindApprovalRequest  EnvelopeKind = "approval_request"
	KindApprovalDecision EnvelopeKind = "approval_decision"
	KindJobEvent         EnvelopeKind = "job_event"
	KindSubagentEvent    EnvelopeKind = "subagent_event"
	KindSystemEvent      EnvelopeKind = "system_event"
)

// Valid reports whether the kind is known.
func (k EnvelopeKind) Valid() bool {
	switch k {
	case KindMessage, KindCommand, KindApprovalRequest, KindApprovalDecision,
		KindJobEvent, KindSubagentEvent, KindSystemEvent:
		return true
	default:
		return false
	}
}

// Origin identifies the channel-side source of an event.
type Origin struct {
	Channel           string      `json:"channel"`
	ChannelKind       ChannelKind `json:"channel_kind"`
	Account           string      `json:"account"`
	Peer              string      `json:"peer"`
	Thread            string      `json:"thread"`
	PlatformMessageID string      `json:"platform_message_id"`
	ReceivedAt        time.Time   `json:"received_at"`
}

// Validate checks the origin fields and bounds.
func (o Origin) Validate() error {
	if !validChannelName(o.Channel) {
		return invalidEnvelope("origin.channel is invalid")
	}
	if !o.ChannelKind.Valid() {
		return invalidEnvelope("origin.channel_kind is invalid")
	}
	if !validMachineText(o.Account, 0, maxAccountBytes) {
		return invalidEnvelope("origin.account is invalid")
	}
	if !validMachineText(o.Peer, 1, maxPeerBytes) {
		return invalidEnvelope("origin.peer is invalid")
	}
	if !validMachineText(o.Thread, 0, maxThreadBytes) {
		return invalidEnvelope("origin.thread is invalid")
	}
	if !validMachineText(o.PlatformMessageID, 1, maxPlatformMessageBytes) {
		return invalidEnvelope("origin.platform_message_id is invalid")
	}
	return validateUTC("origin.received_at", o.ReceivedAt)
}

// ContentAttachmentKind classifies an attachment reference in an Envelope.
type ContentAttachmentKind string

const (
	ContentAttachmentImage ContentAttachmentKind = "image"
	ContentAttachmentFile  ContentAttachmentKind = "file"
	ContentAttachmentAudio ContentAttachmentKind = "audio"
	ContentAttachmentVideo ContentAttachmentKind = "video"
)

// Valid reports whether the attachment kind is known.
func (k ContentAttachmentKind) Valid() bool {
	switch k {
	case ContentAttachmentImage, ContentAttachmentFile, ContentAttachmentAudio,
		ContentAttachmentVideo:
		return true
	default:
		return false
	}
}

// ContentAttachment is a reference to an attachment. The bytes never travel
// inline in an Envelope.
type ContentAttachment struct {
	Kind     ContentAttachmentKind `json:"kind"`
	Ref      string                `json:"ref"`
	FileName string                `json:"file_name,omitempty"`
	MIMEType string                `json:"mime_type,omitempty"`
	Size     int64                 `json:"size,omitempty"`
}

// Content is the user-visible payload of an Envelope.
type Content struct {
	Text        string              `json:"text"`
	Attachments []ContentAttachment `json:"attachments"`
	ReplyTo     string              `json:"reply_to,omitempty"`
	Metadata    json.RawMessage     `json:"metadata,omitempty"`
}

// Validate checks text, attachment and metadata bounds.
func (c Content) Validate() error {
	if !validText(c.Text, 0, maxTextBytes) {
		return invalidEnvelope("content.text is invalid or exceeds %d bytes", maxTextBytes)
	}
	if len(c.Attachments) > maxAttachments {
		return invalidEnvelope("content has too many attachments")
	}
	for _, attachment := range c.Attachments {
		if !attachment.Kind.Valid() {
			return invalidEnvelope("content attachment kind is invalid")
		}
		if !validMachineText(attachment.Ref, 1, maxAttachmentRefBytes) {
			return invalidEnvelope("content attachment ref is invalid")
		}
		if err := validateAttachmentRef(attachment.Ref); err != nil {
			return err
		}
		if !validMachineText(attachment.FileName, 0, maxAttachmentNameBytes) {
			return invalidEnvelope("content attachment file name is invalid")
		}
		if !validMachineText(attachment.MIMEType, 0, maxMIMETypeBytes) {
			return invalidEnvelope("content attachment MIME type is invalid")
		}
		if attachment.Size < 0 {
			return invalidEnvelope("content attachment size is negative")
		}
	}
	if !validMachineText(c.ReplyTo, 0, maxThreadBytes) {
		return invalidEnvelope("content.reply_to is invalid")
	}
	return validateMetadata(c.Metadata)
}

// DeliveryTarget is where an outbound envelope must be sent.
type DeliveryTarget struct {
	Channel string `json:"channel"`
	Peer    string `json:"peer"`
	Thread  string `json:"thread"`
}

// Validate checks the delivery target bounds.
func (t DeliveryTarget) Validate() error {
	if !validChannelName(t.Channel) {
		return invalidEnvelope("target.delivery.channel is invalid")
	}
	if !validMachineText(t.Peer, 1, maxPeerBytes) {
		return invalidEnvelope("target.delivery.peer is invalid")
	}
	if !validMachineText(t.Thread, 0, maxThreadBytes) {
		return invalidEnvelope("target.delivery.thread is invalid")
	}
	return nil
}

// Target records the routed session and outbound destination.
type Target struct {
	BindingID    string         `json:"binding_id"`
	SessionKey   string         `json:"session_key"`
	AgentProfile string         `json:"agent_profile"`
	Delivery     DeliveryTarget `json:"delivery"`
}

// Validate checks the target. Non-internal envelopes require a binding id.
func (t Target) Validate(direction Direction) error {
	if t.BindingID == "" {
		if direction != DirectionInternal {
			return invalidEnvelope("target.binding_id is required")
		}
	} else if !validGatewayID(t.BindingID, "gwb_") {
		return invalidEnvelope("target.binding_id is invalid")
	}
	if !validMachineText(t.SessionKey, 1, maxSessionKeyBytes) {
		return invalidEnvelope("target.session_key is invalid")
	}
	if !validMachineText(t.AgentProfile, 1, maxAgentProfileBytes) {
		return invalidEnvelope("target.agent_profile is invalid")
	}
	return t.Delivery.Validate()
}

// Trace carries correlation identifiers across gateway/runtime boundaries.
type Trace struct {
	TraceID    string `json:"trace_id,omitempty"`
	TurnID     string `json:"turn_id,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
}

// Validate checks trace identifier bounds.
func (t Trace) Validate() error {
	values := []struct {
		field string
		value string
	}{
		{"trace.trace_id", t.TraceID},
		{"trace.turn_id", t.TurnID},
		{"trace.tool_call_id", t.ToolCallID},
		{"trace.approval_id", t.ApprovalID},
	}
	for _, item := range values {
		if !validMachineText(item.value, 0, maxTraceFieldBytes) {
			return invalidEnvelope("%s is invalid", item.field)
		}
	}
	return nil
}

// Envelope is the immutable control-plane event after principal verification
// and binding resolution (design.md §26.4 / §26.18.2). Call Validate before
// persisting or routing; NewInboundEnvelope is the normal construction path for
// inbound events.
type Envelope struct {
	EventID        string       `json:"event_id"`
	IdempotencyKey string       `json:"idempotency_key"`
	DeliveryID     string       `json:"delivery_id,omitempty"`
	Direction      Direction    `json:"direction"`
	Kind           EnvelopeKind `json:"kind"`
	Origin         Origin       `json:"origin"`
	Principal      Principal    `json:"principal"`
	Target         Target       `json:"target"`
	Content        Content      `json:"content"`
	Capabilities   Capabilities `json:"capabilities"`
	Trace          Trace        `json:"trace,omitempty"`
	RawRef         string       `json:"raw_ref,omitempty"`
}

// UnmarshalJSON decodes strictly so unknown or misspelled security-relevant
// fields cannot be silently ignored.
func (e *Envelope) UnmarshalJSON(data []byte) error {
	type alias Envelope
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var value alias
	if err := decoder.Decode(&value); err != nil {
		return WrapError(ErrorCodeInvalidEnvelope, "gateway.envelope", "decode envelope", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return invalidEnvelope("envelope contains trailing JSON")
	}
	*e = Envelope(value)
	return nil
}

// Validate checks required fields, enums, bounds and encoding. Errors always
// carry GATEWAY_INVALID_ENVELOPE.
func (e Envelope) Validate() error {
	if !validGatewayID(e.EventID, "gwe_") {
		return invalidEnvelope("event_id is invalid")
	}
	if !validMachineText(e.IdempotencyKey, 1, maxIdempotencyKeyBytes) {
		return invalidEnvelope("idempotency_key is invalid")
	}
	if !e.Direction.Valid() {
		return invalidEnvelope("direction is invalid")
	}
	if !e.Kind.Valid() {
		return invalidEnvelope("kind is invalid")
	}
	if err := e.Origin.Validate(); err != nil {
		return err
	}
	if err := e.Principal.Validate(); err != nil {
		return err
	}
	if err := e.Target.Validate(e.Direction); err != nil {
		return err
	}
	if err := e.Content.Validate(); err != nil {
		return err
	}
	if e.Capabilities.MaxTextLength < 1 || e.Capabilities.MaxTextLength > 1_000_000 {
		return invalidEnvelope("capabilities.max_text_length is invalid")
	}
	if e.Capabilities.MaxAttachmentBytes < 0 {
		return invalidEnvelope("capabilities.max_attachment_bytes is invalid")
	}
	if err := e.Trace.Validate(); err != nil {
		return err
	}
	if err := validateRawRef(e.RawRef); err != nil {
		return err
	}
	serialized, err := json.Marshal(e)
	if err != nil {
		return WrapError(ErrorCodeInvalidEnvelope, "gateway.envelope", "serialize envelope", err)
	}
	if len(serialized) > maxEnvelopeBytes {
		return invalidEnvelope("envelope exceeds %d bytes", maxEnvelopeBytes)
	}
	return nil
}

// Validate checks an inbound event before principal verification and binding.
// It is intentionally independent of Principal, which a channel must not set.
func (i Inbound) Validate() error {
	if !i.Kind.Valid() {
		return invalidEnvelope("kind is invalid")
	}
	if err := i.Origin.Validate(); err != nil {
		return err
	}
	if err := i.Claims.Validate(); err != nil {
		return err
	}
	if i.Claims.Channel != i.Origin.Channel {
		return invalidEnvelope("claims.channel does not match origin.channel")
	}
	if err := validateAuthKindForChannel(i.Origin.ChannelKind, i.Claims.AuthKind); err != nil {
		return err
	}
	if i.IdempotencyKey != "" && !validMachineText(i.IdempotencyKey, 1, maxIdempotencyKeyBytes) {
		return invalidEnvelope("idempotency_key is invalid")
	}
	if err := i.Content.Validate(); err != nil {
		return err
	}
	if i.Capabilities.MaxTextLength < 1 || i.Capabilities.MaxTextLength > 1_000_000 {
		return invalidEnvelope("capabilities.max_text_length is invalid")
	}
	if i.Capabilities.MaxAttachmentBytes < 0 {
		return invalidEnvelope("capabilities.max_attachment_bytes is invalid")
	}
	if err := i.Trace.Validate(); err != nil {
		return err
	}
	if err := validateRawRef(i.RawRef); err != nil {
		return err
	}
	serialized, err := json.Marshal(i)
	if err != nil {
		return WrapError(ErrorCodeInvalidEnvelope, "gateway.envelope", "serialize inbound", err)
	}
	if len(serialized) > maxEnvelopeBytes {
		return invalidEnvelope("inbound event exceeds %d bytes", maxEnvelopeBytes)
	}
	return nil
}

// NewInboundEnvelope verifies an Inbound, binds it to a verified Principal and
// Binding, and returns the immutable inbound Envelope. The principal and
// binding must come from authenticated resolution, never from payload claims.
func NewInboundEnvelope(inbound Inbound, principal Principal, binding Binding) (Envelope, error) {
	if err := inbound.Validate(); err != nil {
		return Envelope{}, err
	}
	if err := principal.Validate(); err != nil {
		return Envelope{}, err
	}
	if principal.Status != "" && principal.Status != PrincipalActive {
		return Envelope{}, NewError(ErrorCodeUnauthorized, "gateway.envelope",
			"principal is not active")
	}
	if err := validatePrincipalForOrigin(principal, inbound.Origin); err != nil {
		return Envelope{}, err
	}
	if err := binding.Validate(); err != nil {
		return Envelope{}, err
	}
	if binding.Status != BindingActive {
		return Envelope{}, NewError(ErrorCodeUnauthorized, "gateway.envelope",
			"binding is not active")
	}
	// Isolated bindings belong to one principal. Unified bindings may be
	// shared only after the resolver has explicitly authorized and audited the
	// cross-principal reuse.
	if binding.Mode == BindingIsolated && principal.ID != binding.PrincipalID {
		return Envelope{}, NewError(ErrorCodeUnauthorized, "gateway.envelope",
			"binding principal does not match verified principal")
	}
	if inbound.Origin.ChannelKind != ChannelInternal {
		if binding.Channel != inbound.Origin.Channel ||
			binding.AccountID != inbound.Origin.Account ||
			binding.PeerID != inbound.Origin.Peer {
			return Envelope{}, invalidEnvelope("binding route does not match origin")
		}
		// An empty binding thread is the explicit parent-session fallback for
		// a thread reply; anything else must match the origin exactly.
		if binding.ThreadID != inbound.Origin.Thread && binding.ThreadID != "" {
			return Envelope{}, invalidEnvelope("binding route does not match origin")
		}
	}
	eventID, err := NewEventID()
	if err != nil {
		return Envelope{}, err
	}
	idempotencyKey := inbound.IdempotencyKey
	if idempotencyKey == "" {
		idempotencyKey = DeriveIdempotencyKey(inbound.Origin)
	}
	// The channel cannot choose a delivery target; it is derived from the
	// verified origin. Internal origins get their target from the job record
	// when the gateway constructs their event.
	delivery := DeliveryTarget{
		Channel: inbound.Origin.Channel,
		Peer:    inbound.Origin.Peer,
		Thread:  inbound.Origin.Thread,
	}
	content := inbound.Content
	if len(content.Metadata) == 0 {
		content.Metadata = json.RawMessage("{}")
	}
	envelope := Envelope{
		EventID:        eventID,
		IdempotencyKey: idempotencyKey,
		Direction:      DirectionInbound,
		Kind:           inbound.Kind,
		Origin:         inbound.Origin,
		Principal:      principal,
		Target: Target{
			BindingID:    binding.ID,
			SessionKey:   binding.SessionKey,
			AgentProfile: binding.AgentProfile,
			Delivery:     delivery,
		},
		Content:      content,
		Capabilities: inbound.Capabilities,
		Trace:        inbound.Trace,
		RawRef:       inbound.RawRef,
	}
	if err := envelope.Validate(); err != nil {
		return Envelope{}, err
	}
	return envelope, nil
}

// DeriveIdempotencyKey builds a stable key from the platform route and message
// id. Oversized or separator-ambiguous routes are hashed to a fixed-width key.
func DeriveIdempotencyKey(origin Origin) string {
	parts := []string{origin.Channel}
	if origin.Account != "" {
		parts = append(parts, origin.Account)
	}
	parts = append(parts, origin.Peer)
	if origin.Thread != "" {
		parts = append(parts, origin.Thread)
	}
	parts = append(parts, origin.PlatformMessageID)
	plain := strings.Join(parts, ":")
	ambiguous := len(plain) > maxIdempotencyKeyBytes
	for _, part := range parts {
		if strings.Contains(part, ":") {
			ambiguous = true
			break
		}
	}
	if !ambiguous {
		return plain
	}
	hash := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "gwk_" + hex.EncodeToString(hash[:])
}

// NewEventID returns a fresh gwe_ identifier.
func NewEventID() (string, error) { return newGatewayID("gwe_") }

// NewPrincipalID returns a fresh gwp_ identifier.
func NewPrincipalID() (string, error) { return newGatewayID("gwp_") }

// NewBindingID returns a fresh gwb_ identifier.
func NewBindingID() (string, error) { return newGatewayID("gwb_") }

// NewInboxID returns a fresh gwi_ inbox row identifier.
func NewInboxID() (string, error) { return newGatewayID("gwi_") }

// NewOutboxID returns a fresh gwo_ outbox row identifier.
func NewOutboxID() (string, error) { return newGatewayID("gwo_") }

func newGatewayID(prefix string) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", WrapError(ErrorCodeInternal, "gateway.id", "generate id", err)
	}
	return prefix + hex.EncodeToString(raw[:]), nil
}

// validateAttachmentRef enforces the design rule that attachments travel by
// reference only. An absolute or escaping reference would let a channel place a
// host path into the durable inbox/outbox, so it is rejected before routing.
func validateAttachmentRef(ref string) error {
	normalized := strings.ReplaceAll(ref, "\\", "/")
	if strings.HasPrefix(normalized, "/") || strings.HasPrefix(normalized, "~") {
		return invalidEnvelope("content attachment ref must be a reference, not an absolute path")
	}
	if len(normalized) >= 2 && normalized[1] == ':' {
		first := normalized[0]
		if (first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z') {
			return invalidEnvelope("content attachment ref must be a reference, not an absolute path")
		}
	}
	for _, part := range strings.Split(normalized, "/") {
		if part == ".." {
			return invalidEnvelope("content attachment ref must not escape its root")
		}
	}
	return nil
}

func validateRawRef(rawRef string) error {
	if rawRef == "" {
		return nil
	}
	if !validMachineText(rawRef, 1, maxRawRefBytes) {
		return invalidEnvelope("raw_ref is invalid")
	}
	if strings.HasPrefix(rawRef, "/") || strings.HasPrefix(rawRef, "\\") ||
		strings.HasPrefix(rawRef, "~") {
		return invalidEnvelope("raw_ref must be a relative artifact reference")
	}
	for _, part := range strings.Split(strings.ReplaceAll(rawRef, "\\", "/"), "/") {
		if part == ".." {
			return invalidEnvelope("raw_ref must not escape its artifact root")
		}
	}
	return nil
}
