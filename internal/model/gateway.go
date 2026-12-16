package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Gateway record enums. They mirror the gateway package's wire enums; the
// model layer owns only persistence validation and must stay dependency-free.
const (
	GatewayPrincipalLocalOwner   = "local_owner"
	GatewayPrincipalExternalUser = "external_user"
	GatewayPrincipalService      = "service"
	GatewayPrincipalSystem       = "system"

	GatewayTrustTrustedLocal = "trusted_local"
	GatewayTrustPaired       = "paired"
	GatewayTrustAllowlisted  = "allowlisted"
	GatewayTrustService      = "service"
	GatewayTrustUntrusted    = "untrusted"

	GatewayPrincipalActive  = "active"
	GatewayPrincipalPending = "pending"
	GatewayPrincipalRevoked = "revoked"
	GatewayPrincipalBlocked = "blocked"

	GatewayBindingIsolated = "isolated"
	GatewayBindingUnified  = "unified"

	GatewayBindingActive  = "active"
	GatewayBindingPaused  = "paused"
	GatewayBindingRevoked = "revoked"

	GatewayDirectionInbound  = "inbound"
	GatewayDirectionOutbound = "outbound"
	GatewayDirectionInternal = "internal"

	GatewayKindMessage          = "message"
	GatewayKindCommand          = "command"
	GatewayKindApprovalRequest  = "approval_request"
	GatewayKindApprovalDecision = "approval_decision"
	GatewayKindJobEvent         = "job_event"
	GatewayKindSubagentEvent    = "subagent_event"
	GatewayKindSystemEvent      = "system_event"

	GatewayInboxReceived   = "received"
	GatewayInboxAdmitted   = "admitted"
	GatewayInboxQueued     = "queued"
	GatewayInboxDispatched = "dispatched"
	GatewayInboxRunning    = "running"
	GatewayInboxCompleted  = "completed"
	GatewayInboxRejected   = "rejected"
	GatewayInboxExpired    = "expired"
	GatewayInboxFailed     = "failed"
	GatewayInboxCancelled  = "cancelled"
	GatewayInboxUnknown    = "unknown"

	GatewayOutboxPending   = "pending"
	GatewayOutboxSending   = "sending"
	GatewayOutboxRetryWait = "retry_wait"
	GatewayOutboxSent      = "sent"
	GatewayOutboxFailed    = "failed"
	GatewayOutboxDead      = "dead"
	GatewayOutboxCancelled = "cancelled"
	GatewayOutboxUnknown   = "unknown"
)

// Envelope JSON is bounded to 256 KiB by the gateway contract; the model layer
// enforces the same limit so corrupted or oversized rows cannot be persisted.
const (
	maxGatewayEnvelopeBytes = 256 * 1024
	maxGatewayReceiptBytes  = 64 * 1024
)

// gatewayInboxNextStates is the design.md §26.8 transition table. Terminal
// states have no outgoing edges; unknown can be reconciled into a terminal
// state but is never replayed automatically.
var gatewayInboxNextStates = map[string][]string{
	GatewayInboxReceived:   {GatewayInboxAdmitted, GatewayInboxRejected},
	GatewayInboxAdmitted:   {GatewayInboxQueued, GatewayInboxDispatched, GatewayInboxExpired},
	GatewayInboxQueued:     {GatewayInboxDispatched, GatewayInboxExpired, GatewayInboxCancelled},
	GatewayInboxDispatched: {GatewayInboxRunning, GatewayInboxFailed, GatewayInboxUnknown},
	GatewayInboxRunning: {
		GatewayInboxCompleted, GatewayInboxFailed, GatewayInboxCancelled,
		GatewayInboxUnknown,
	},
	GatewayInboxUnknown: {
		GatewayInboxCompleted, GatewayInboxFailed, GatewayInboxCancelled,
	},
}

// GatewayInboxTransitionAllowed reports whether the durable inbox state
// machine permits from -> to.
func GatewayInboxTransitionAllowed(from, to string) bool {
	if !ValidGatewayInboxStatus(from) || !ValidGatewayInboxStatus(to) {
		return false
	}
	for _, next := range gatewayInboxNextStates[from] {
		if next == to {
			return true
		}
	}
	return false
}

// GatewayInboxTerminal reports whether status is a final state.
func GatewayInboxTerminal(status string) bool {
	switch status {
	case GatewayInboxCompleted, GatewayInboxRejected, GatewayInboxExpired,
		GatewayInboxFailed, GatewayInboxCancelled:
		return true
	default:
		return false
	}
}

// ValidGatewayInboxStatus reports whether status is a known inbox state.
func ValidGatewayInboxStatus(status string) bool {
	switch status {
	case GatewayInboxReceived, GatewayInboxAdmitted, GatewayInboxQueued,
		GatewayInboxDispatched, GatewayInboxRunning, GatewayInboxCompleted,
		GatewayInboxRejected, GatewayInboxExpired, GatewayInboxFailed,
		GatewayInboxCancelled, GatewayInboxUnknown:
		return true
	default:
		return false
	}
}

func validGatewayDirection(value string) bool {
	switch value {
	case GatewayDirectionInbound, GatewayDirectionOutbound, GatewayDirectionInternal:
		return true
	default:
		return false
	}
}

func validGatewayKind(value string) bool {
	switch value {
	case GatewayKindMessage, GatewayKindCommand, GatewayKindApprovalRequest,
		GatewayKindApprovalDecision, GatewayKindJobEvent,
		GatewayKindSubagentEvent, GatewayKindSystemEvent:
		return true
	default:
		return false
	}
}

// GatewayInbox is one durable inbound event row (design.md §26.8, §26.18.6).
// Envelope holds the immutable JSON envelope; terminal rows are never rewritten
// in place except through explicit recovery semantics.
type GatewayInbox struct {
	ID             string
	EventID        string
	IdempotencyKey string
	Direction      string
	Kind           string
	Channel        string
	PrincipalID    string
	BindingID      string
	SessionKey     string
	Envelope       []byte
	Status         string
	Priority       int
	LeaseOwner     string
	LeaseUntil     time.Time
	Attempts       int
	MaxAttempts    int
	ErrorCode      string
	ErrorSummary   string
	ReceivedAt     time.Time
	UpdatedAt      time.Time
	CompletedAt    time.Time
}

// Validate checks persisted inbox fields. Times must be UTC.
func (i GatewayInbox) Validate() error {
	if !validGatewayRecordID(i.ID, "gwi_") {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "inbox id is invalid")
	}
	if !validGatewayRecordID(i.EventID, "gwe_") {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "event id is invalid")
	}
	if !validGatewayMachineText(i.IdempotencyKey, 1, 256) {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "idempotency key is invalid")
	}
	if !validGatewayDirection(i.Direction) {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", fmt.Sprintf("invalid direction %q", i.Direction))
	}
	if !validGatewayKind(i.Kind) {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", fmt.Sprintf("invalid kind %q", i.Kind))
	}
	if !validGatewayChannel(i.Channel) {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "channel is invalid")
	}
	if i.PrincipalID != "" && !validGatewayRecordID(i.PrincipalID, "gwp_") {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "principal id is invalid")
	}
	if i.BindingID != "" && !validGatewayRecordID(i.BindingID, "gwb_") {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "binding id is invalid")
	}
	if !validGatewayMachineText(i.SessionKey, 1, 256) {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "session key is invalid")
	}
	if len(i.Envelope) == 0 || len(i.Envelope) > maxGatewayEnvelopeBytes ||
		!json.Valid(i.Envelope) {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "envelope is invalid or too large")
	}
	if !ValidGatewayInboxStatus(i.Status) {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", fmt.Sprintf("invalid status %q", i.Status))
	}
	if !validGatewayMachineText(i.LeaseOwner, 0, 128) {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "lease owner is invalid")
	}
	if i.Attempts < 0 || i.MaxAttempts < 1 || i.MaxAttempts > 1000 {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "attempt counters are invalid")
	}
	if !validGatewayMachineText(i.ErrorCode, 0, 64) ||
		!validGatewayMachineText(i.ErrorSummary, 0, 1024) {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "error fields are invalid")
	}
	if !validGatewayTimestamp(i.ReceivedAt, true) || !validGatewayTimestamp(i.UpdatedAt, true) {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "timestamps must be UTC and non-zero")
	}
	if !validGatewayTimestamp(i.LeaseUntil, false) || !validGatewayTimestamp(i.CompletedAt, false) {
		return NewError(CodeInvalidInput, "gateway_inbox.validate", "lease/completion times must be UTC")
	}
	return nil
}

// GatewayInboxTransition describes one guarded inbox state change. LeaseOwner
// is checked when the row is leased so a stale worker cannot write after its
// lease was reassigned; empty means "no owner check".
type GatewayInboxTransition struct {
	From         string
	To           string
	LeaseOwner   string
	LeaseUntil   time.Time
	ErrorCode    string
	ErrorSummary string
}

// GatewayInboxRecovery reports how many rows startup recovery reclassified.
type GatewayInboxRecovery struct {
	Unknown int64
	Expired int64
}

// gatewayOutboxNextStates is the design.md §26.9 transition table. Unknown is
// the reconciliation state for an interrupted or timed-out send: it can only
// move to a terminal state chosen by an explicit reconciliation, never straight
// back into the send loop, because the message may already be visible.
var gatewayOutboxNextStates = map[string][]string{
	GatewayOutboxPending:   {GatewayOutboxSending, GatewayOutboxCancelled},
	GatewayOutboxSending:   {GatewayOutboxSent, GatewayOutboxRetryWait, GatewayOutboxFailed, GatewayOutboxUnknown},
	GatewayOutboxRetryWait: {GatewayOutboxPending, GatewayOutboxCancelled},
	GatewayOutboxUnknown:   {GatewayOutboxSent, GatewayOutboxFailed, GatewayOutboxDead},
}

// GatewayOutboxTransitionAllowed reports whether the durable outbox state
// machine permits from -> to.
func GatewayOutboxTransitionAllowed(from, to string) bool {
	if !ValidGatewayOutboxStatus(from) || !ValidGatewayOutboxStatus(to) {
		return false
	}
	for _, next := range gatewayOutboxNextStates[from] {
		if next == to {
			return true
		}
	}
	return false
}

// GatewayOutboxTerminal reports whether status is a final outbox state.
func GatewayOutboxTerminal(status string) bool {
	switch status {
	case GatewayOutboxSent, GatewayOutboxFailed, GatewayOutboxDead, GatewayOutboxCancelled:
		return true
	default:
		return false
	}
}

// ValidGatewayOutboxStatus reports whether status is a known outbox state.
func ValidGatewayOutboxStatus(status string) bool {
	switch status {
	case GatewayOutboxPending, GatewayOutboxSending, GatewayOutboxRetryWait,
		GatewayOutboxSent, GatewayOutboxFailed, GatewayOutboxDead,
		GatewayOutboxCancelled, GatewayOutboxUnknown:
		return true
	default:
		return false
	}
}

// GatewayOutbox is one durable outbound delivery row (design.md §26.9,
// §26.18.6). Payload holds the complete outbound envelope JSON; Receipt holds
// the platform message ids observed after a successful send. Neither may carry
// credentials or absolute attachment paths beyond what the envelope already
// allows.
type GatewayOutbox struct {
	ID             string
	IdempotencyKey string
	DeliveryID     string
	EventID        string
	Channel        string
	AccountID      string
	PeerID         string
	ThreadID       string
	BindingID      string
	SessionKey     string
	Payload        []byte
	Status         string
	Priority       int
	LeaseOwner     string
	LeaseUntil     time.Time
	Attempts       int
	MaxAttempts    int
	NextAttemptAt  time.Time
	Receipt        []byte
	ErrorCode      string
	ErrorSummary   string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	SentAt         time.Time
}

// Validate checks persisted outbox fields. Times must be UTC.
func (o GatewayOutbox) Validate() error {
	const op = "gateway_outbox.validate"
	if !validGatewayRecordID(o.ID, "gwo_") {
		return NewError(CodeInvalidInput, op, "outbox id is invalid")
	}
	if !validGatewayRecordID(o.EventID, "gwe_") {
		return NewError(CodeInvalidInput, op, "event id is invalid")
	}
	if !validGatewayMachineText(o.IdempotencyKey, 1, 256) {
		return NewError(CodeInvalidInput, op, "idempotency key is invalid")
	}
	if !validGatewayChannel(o.Channel) {
		return NewError(CodeInvalidInput, op, "channel is invalid")
	}
	if !validGatewayMachineText(o.AccountID, 0, 256) {
		return NewError(CodeInvalidInput, op, "account id is invalid")
	}
	if !validGatewayMachineText(o.PeerID, 1, 256) {
		return NewError(CodeInvalidInput, op, "peer id is invalid")
	}
	if !validGatewayMachineText(o.ThreadID, 0, 256) {
		return NewError(CodeInvalidInput, op, "thread id is invalid")
	}
	if !validGatewayRecordID(o.BindingID, "gwb_") {
		return NewError(CodeInvalidInput, op, "binding id is invalid")
	}
	if !validGatewayMachineText(o.SessionKey, 1, 256) {
		return NewError(CodeInvalidInput, op, "session key is invalid")
	}
	if len(o.Payload) == 0 || len(o.Payload) > maxGatewayEnvelopeBytes ||
		!json.Valid(o.Payload) {
		return NewError(CodeInvalidInput, op, "payload is invalid or too large")
	}
	if !ValidGatewayOutboxStatus(o.Status) {
		return NewError(CodeInvalidInput, op, fmt.Sprintf("invalid status %q", o.Status))
	}
	if !validGatewayMachineText(o.LeaseOwner, 0, 128) {
		return NewError(CodeInvalidInput, op, "lease owner is invalid")
	}
	if o.Attempts < 0 || o.MaxAttempts < 1 || o.MaxAttempts > 1000 {
		return NewError(CodeInvalidInput, op, "attempt counters are invalid")
	}
	if len(o.Receipt) > maxGatewayReceiptBytes || (len(o.Receipt) > 0 && !json.Valid(o.Receipt)) {
		return NewError(CodeInvalidInput, op, "receipt is invalid or too large")
	}
	if !validGatewayMachineText(o.ErrorCode, 0, 64) ||
		!validGatewayMachineText(o.ErrorSummary, 0, 1024) {
		return NewError(CodeInvalidInput, op, "error fields are invalid")
	}
	if !validGatewayTimestamp(o.CreatedAt, true) || !validGatewayTimestamp(o.UpdatedAt, true) {
		return NewError(CodeInvalidInput, op, "timestamps must be UTC and non-zero")
	}
	if !validGatewayTimestamp(o.LeaseUntil, false) ||
		!validGatewayTimestamp(o.NextAttemptAt, false) ||
		!validGatewayTimestamp(o.SentAt, false) {
		return NewError(CodeInvalidInput, op, "lease/attempt/sent times must be UTC")
	}
	return nil
}

// GatewayOutboxTransition describes one guarded outbox state change. LeaseOwner
// is checked when the row is leased; NextAttemptAt is always written, so a
// transition into sending/sent clears any older retry schedule.
type GatewayOutboxTransition struct {
	From          string
	To            string
	LeaseOwner    string
	LeaseUntil    time.Time
	NextAttemptAt time.Time
	Receipt       []byte
	ErrorCode     string
	ErrorSummary  string
}

// GatewayOutboxRecovery reports how many rows startup recovery reclassified.
type GatewayOutboxRecovery struct {
	Unknown int64
}

// GatewayQueueStats is the observable state of one durable gateway queue. Counts
// always include every known status with zeroes so dead letters and ambiguous
// rows are visible; Depth excludes terminal rows; OldestPending is the oldest
// row that can still be dispatched without reconciliation (unknown rows are
// excluded because they wait for an explicit decision, not for a worker).
type GatewayQueueStats struct {
	Counts        map[string]int64
	Depth         int64
	OldestPending *time.Time
}

// GatewayPrincipal is the persisted projection of an authenticated gateway
// principal (design.md §26.5, §26.18.6). Pairing codes and credentials are
// never stored in this record.
type GatewayPrincipal struct {
	ID          string
	Kind        string
	Channel     string
	ExternalID  string
	DisplayName string
	Trust       string
	Scopes      []string
	Status      string
	CreatedAt   time.Time
	LastSeenAt  time.Time
}

// Validate checks the persisted principal fields. Times must be UTC.
func (p GatewayPrincipal) Validate() error {
	if !validGatewayRecordID(p.ID, "gwp_") {
		return NewError(CodeInvalidInput, "gateway_principal.validate", "principal id is invalid")
	}
	if !validGatewayPrincipalKind(p.Kind) {
		return NewError(CodeInvalidInput, "gateway_principal.validate", fmt.Sprintf("invalid principal kind %q", p.Kind))
	}
	if !validGatewayChannel(p.Channel) {
		return NewError(CodeInvalidInput, "gateway_principal.validate", "channel is invalid")
	}
	if !validGatewayMachineText(p.ExternalID, 1, 256) {
		return NewError(CodeInvalidInput, "gateway_principal.validate", "external id is invalid")
	}
	if !validGatewayMachineText(p.DisplayName, 0, 256) {
		return NewError(CodeInvalidInput, "gateway_principal.validate", "display name is invalid")
	}
	if !validGatewayTrust(p.Trust) {
		return NewError(CodeInvalidInput, "gateway_principal.validate", fmt.Sprintf("invalid trust %q", p.Trust))
	}
	if !validGatewayPrincipalStatus(p.Status) {
		return NewError(CodeInvalidInput, "gateway_principal.validate", fmt.Sprintf("invalid principal status %q", p.Status))
	}
	if len(p.Scopes) > 32 {
		return NewError(CodeInvalidInput, "gateway_principal.validate", "too many scopes")
	}
	for _, scope := range p.Scopes {
		if !validGatewayScope(scope) {
			return NewError(CodeInvalidInput, "gateway_principal.validate", "scope is invalid")
		}
	}
	if !validGatewayTimestamp(p.CreatedAt, true) || !validGatewayTimestamp(p.LastSeenAt, true) {
		return NewError(CodeInvalidInput, "gateway_principal.validate", "timestamps must be UTC and non-zero")
	}
	return nil
}

// GatewayBinding is the persisted route-to-session-key mapping (design.md
// §26.6, §26.18.6). It does not replace session_bindings, which remains the
// canonical session_key -> active_session_id mapping.
type GatewayBinding struct {
	ID           string
	Channel      string
	AccountID    string
	PeerID       string
	ThreadID     string
	PrincipalID  string
	SessionKey   string
	AgentProfile string
	Workspace    string
	Mode         string
	Status       string
	CreatedAt    time.Time
	LastSeenAt   time.Time
}

// Validate checks the persisted binding fields. Times must be UTC.
func (b GatewayBinding) Validate() error {
	if !validGatewayRecordID(b.ID, "gwb_") {
		return NewError(CodeInvalidInput, "gateway_binding.validate", "binding id is invalid")
	}
	if !validGatewayChannel(b.Channel) {
		return NewError(CodeInvalidInput, "gateway_binding.validate", "channel is invalid")
	}
	if !validGatewayMachineText(b.AccountID, 0, 256) {
		return NewError(CodeInvalidInput, "gateway_binding.validate", "account id is invalid")
	}
	if !validGatewayMachineText(b.PeerID, 1, 256) {
		return NewError(CodeInvalidInput, "gateway_binding.validate", "peer id is invalid")
	}
	if !validGatewayMachineText(b.ThreadID, 0, 256) {
		return NewError(CodeInvalidInput, "gateway_binding.validate", "thread id is invalid")
	}
	if !validGatewayRecordID(b.PrincipalID, "gwp_") {
		return NewError(CodeInvalidInput, "gateway_binding.validate", "principal id is invalid")
	}
	if !validGatewayMachineText(b.SessionKey, 1, 256) {
		return NewError(CodeInvalidInput, "gateway_binding.validate", "session key is invalid")
	}
	if !validGatewayMachineText(b.AgentProfile, 1, 128) {
		return NewError(CodeInvalidInput, "gateway_binding.validate", "agent profile is invalid")
	}
	if !validGatewayMachineText(b.Workspace, 0, 1024) {
		return NewError(CodeInvalidInput, "gateway_binding.validate", "workspace is invalid")
	}
	if b.Mode != GatewayBindingIsolated && b.Mode != GatewayBindingUnified {
		return NewError(CodeInvalidInput, "gateway_binding.validate", fmt.Sprintf("invalid binding mode %q", b.Mode))
	}
	if b.Status != GatewayBindingActive && b.Status != GatewayBindingPaused && b.Status != GatewayBindingRevoked {
		return NewError(CodeInvalidInput, "gateway_binding.validate", fmt.Sprintf("invalid binding status %q", b.Status))
	}
	if !validGatewayTimestamp(b.CreatedAt, true) || !validGatewayTimestamp(b.LastSeenAt, true) {
		return NewError(CodeInvalidInput, "gateway_binding.validate", "timestamps must be UTC and non-zero")
	}
	return nil
}

func validGatewayRecordID(id, prefix string) bool {
	if len(id) != len(prefix)+32 || !strings.HasPrefix(id, prefix) {
		return false
	}
	for _, r := range id[len(prefix):] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func validGatewayChannel(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for i, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func validGatewayMachineText(value string, min, max int) bool {
	if len(value) < min || len(value) > max || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validGatewayPrincipalKind(value string) bool {
	switch value {
	case GatewayPrincipalLocalOwner, GatewayPrincipalExternalUser,
		GatewayPrincipalService, GatewayPrincipalSystem:
		return true
	default:
		return false
	}
}

func validGatewayTrust(value string) bool {
	switch value {
	case GatewayTrustTrustedLocal, GatewayTrustPaired, GatewayTrustAllowlisted,
		GatewayTrustService, GatewayTrustUntrusted:
		return true
	default:
		return false
	}
}

func validGatewayPrincipalStatus(value string) bool {
	switch value {
	case GatewayPrincipalActive, GatewayPrincipalPending,
		GatewayPrincipalRevoked, GatewayPrincipalBlocked:
		return true
	default:
		return false
	}
}

func validGatewayScope(value string) bool {
	if !validGatewayMachineText(value, 1, 128) {
		return false
	}
	for _, prefix := range []string{"session:", "toolset:", "approval:", "delivery:"} {
		if strings.HasPrefix(value, prefix) && len(value) > len(prefix) {
			return true
		}
	}
	return false
}

func validGatewayTimestamp(value time.Time, required bool) bool {
	if value.IsZero() {
		return !required
	}
	_, offset := value.Zone()
	return offset == 0
}

// GatewayEvent is one row of the bounded gateway observability projection
// (design.md §26.18.6). Rows are not canonical and may be pruned.
type GatewayEvent struct {
	Seq         int64
	EventID     string
	Type        string
	Channel     string
	PrincipalID string
	SessionKey  string
	InboxID     string
	OutboxID    string
	Summary     string
	CreatedAt   time.Time
}
