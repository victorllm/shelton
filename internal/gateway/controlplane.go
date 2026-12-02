package gateway

import (
	"context"
	"time"
)

// PrincipalKind classifies the authenticated actor behind an event.
type PrincipalKind string

const (
	PrincipalLocalOwner   PrincipalKind = "local_owner"
	PrincipalExternalUser PrincipalKind = "external_user"
	PrincipalService      PrincipalKind = "service"
	PrincipalSystem       PrincipalKind = "system"
)

// Valid reports whether the principal kind is known.
func (k PrincipalKind) Valid() bool {
	switch k {
	case PrincipalLocalOwner, PrincipalExternalUser, PrincipalService, PrincipalSystem:
		return true
	default:
		return false
	}
}

// TrustLevel records how a principal was authenticated.
type TrustLevel string

const (
	TrustTrustedLocal TrustLevel = "trusted_local"
	TrustPaired       TrustLevel = "paired"
	TrustAllowlisted  TrustLevel = "allowlisted"
	TrustService      TrustLevel = "service"
	TrustUntrusted    TrustLevel = "untrusted"
)

// Valid reports whether the trust level is known.
func (t TrustLevel) Valid() bool {
	switch t {
	case TrustTrustedLocal, TrustPaired, TrustAllowlisted, TrustService, TrustUntrusted:
		return true
	default:
		return false
	}
}

// PrincipalStatus is the lifecycle state of a principal record.
type PrincipalStatus string

const (
	PrincipalActive  PrincipalStatus = "active"
	PrincipalPending PrincipalStatus = "pending"
	PrincipalRevoked PrincipalStatus = "revoked"
	PrincipalBlocked PrincipalStatus = "blocked"
)

// Valid reports whether the status is known.
func (s PrincipalStatus) Valid() bool {
	switch s {
	case PrincipalActive, PrincipalPending, PrincipalRevoked, PrincipalBlocked:
		return true
	default:
		return false
	}
}

// Principal is a verified actor. It is constructed by a PrincipalResolver from
// authenticated channel material, never directly from payload identity fields.
type Principal struct {
	ID          string          `json:"principal_id"`
	Kind        PrincipalKind   `json:"kind"`
	Channel     string          `json:"channel,omitempty"`
	ExternalID  string          `json:"external_id,omitempty"`
	DisplayName string          `json:"display_name,omitempty"`
	Trust       TrustLevel      `json:"trust"`
	Scopes      []string        `json:"scopes"`
	Status      PrincipalStatus `json:"status,omitempty"`
	CreatedAt   time.Time       `json:"created_at,omitempty"`
	LastSeenAt  time.Time       `json:"last_seen_at,omitempty"`
}

// Validate checks identity, trust and scope bounds. An empty status means
// active; persisted records should set it explicitly.
func (p Principal) Validate() error {
	if !validGatewayID(p.ID, "gwp_") {
		return invalidEnvelope("principal.principal_id is invalid")
	}
	if !p.Kind.Valid() {
		return invalidEnvelope("principal.kind is invalid")
	}
	if !p.Trust.Valid() {
		return invalidEnvelope("principal.trust is invalid")
	}
	if p.Status != "" && !p.Status.Valid() {
		return invalidEnvelope("principal.status is invalid")
	}
	if p.Channel != "" && !validChannelName(p.Channel) {
		return invalidEnvelope("principal.channel is invalid")
	}
	if !validMachineText(p.ExternalID, 0, maxPeerBytes) {
		return invalidEnvelope("principal.external_id is invalid")
	}
	if !validMachineText(p.DisplayName, 0, maxPeerBytes) {
		return invalidEnvelope("principal.display_name is invalid")
	}
	if len(p.Scopes) > maxScopes {
		return invalidEnvelope("principal has too many scopes")
	}
	for _, scope := range p.Scopes {
		if !validScope(scope) {
			return invalidEnvelope("principal scope is invalid")
		}
	}
	if err := validateTrustForKind(p.Kind, p.Trust); err != nil {
		return err
	}
	if err := validateOptionalUTC("principal.created_at", p.CreatedAt); err != nil {
		return err
	}
	return validateOptionalUTC("principal.last_seen_at", p.LastSeenAt)
}

// validatePrincipalForOrigin rejects a principal resolved for one transport
// being attached to an event from another. It is defense in depth: the resolver
// is trusted, but a mixed-up binding must not silently authorize cross-channel
// access.
func validatePrincipalForOrigin(principal Principal, origin Origin) error {
	if principal.Channel != "" && principal.Channel != origin.Channel {
		return NewError(ErrorCodeUnauthorized, "gateway.envelope",
			"principal channel does not match origin")
	}
	switch principal.Kind {
	case PrincipalLocalOwner:
		if origin.ChannelKind != ChannelLocal {
			return NewError(ErrorCodeUnauthorized, "gateway.envelope",
				"local_owner requires a local origin")
		}
	case PrincipalExternalUser:
		if origin.ChannelKind != ChannelExternal {
			return NewError(ErrorCodeUnauthorized, "gateway.envelope",
				"external_user requires an external origin")
		}
	case PrincipalSystem:
		if origin.ChannelKind != ChannelInternal {
			return NewError(ErrorCodeUnauthorized, "gateway.envelope",
				"system principal requires an internal origin")
		}
	}
	return nil
}

func validateTrustForKind(kind PrincipalKind, trust TrustLevel) error {
	switch kind {
	case PrincipalLocalOwner:
		if trust != TrustTrustedLocal {
			return invalidEnvelope("local_owner must use trusted_local trust")
		}
	case PrincipalExternalUser:
		switch trust {
		case TrustPaired, TrustAllowlisted, TrustUntrusted:
		default:
			return invalidEnvelope("external_user trust is invalid")
		}
	case PrincipalService, PrincipalSystem:
		if trust != TrustService {
			return invalidEnvelope("service and system principals must use service trust")
		}
	}
	return nil
}

// AuthKind is the proof a channel supplies to the principal resolver. It is a
// hint about which verifier ran, not self-asserted authorization.
type AuthKind string

const (
	AuthLocalToken AuthKind = "local_token"
	AuthPairing    AuthKind = "pairing"
	AuthAllowlist  AuthKind = "allowlist"
	AuthHMAC       AuthKind = "hmac"
	AuthInternal   AuthKind = "internal"
)

// Valid reports whether the authentication kind is known.
func (a AuthKind) Valid() bool {
	switch a {
	case AuthLocalToken, AuthPairing, AuthAllowlist, AuthHMAC, AuthInternal:
		return true
	default:
		return false
	}
}

// PrincipalClaims is what a Channel observed after verifying its platform
// credential. The gateway resolves it to a Principal; channels cannot supply an
// already-authorized Principal.
type PrincipalClaims struct {
	Channel     string   `json:"channel"`
	ExternalID  string   `json:"external_id"`
	DisplayName string   `json:"display_name,omitempty"`
	AuthKind    AuthKind `json:"auth_kind"`
}

// validateAuthKindForChannel keeps the transport classification consistent
// with the proof the channel claims to have checked.
func validateAuthKindForChannel(channelKind ChannelKind, auth AuthKind) error {
	switch channelKind {
	case ChannelExternal:
		switch auth {
		case AuthPairing, AuthAllowlist, AuthHMAC:
			return nil
		}
	case ChannelLocal:
		if auth == AuthLocalToken {
			return nil
		}
	case ChannelInternal:
		if auth == AuthInternal {
			return nil
		}
	}
	return invalidEnvelope("claims.auth_kind is invalid for origin.channel_kind")
}

// Validate checks the claim bounds and enums.
func (c PrincipalClaims) Validate() error {
	if !validChannelName(c.Channel) {
		return invalidEnvelope("claims.channel is invalid")
	}
	if !validMachineText(c.ExternalID, 1, maxPeerBytes) {
		return invalidEnvelope("claims.external_id is invalid")
	}
	if !validMachineText(c.DisplayName, 0, maxPeerBytes) {
		return invalidEnvelope("claims.display_name is invalid")
	}
	if !c.AuthKind.Valid() {
		return invalidEnvelope("claims.auth_kind is invalid")
	}
	return nil
}

// PrincipalResolver turns authenticated claims into a Principal. Implementations
// own pairing/allowlist/HMAC policy and must ignore identity fields supplied by
// the payload.
type PrincipalResolver interface {
	Resolve(ctx context.Context, claims PrincipalClaims, origin Origin) (Principal, error)
}

// BindingMode controls whether a route gets its own session or joins another.
type BindingMode string

const (
	BindingIsolated BindingMode = "isolated"
	BindingUnified  BindingMode = "unified"
)

// Valid reports whether the binding mode is known.
func (m BindingMode) Valid() bool {
	return m == BindingIsolated || m == BindingUnified
}

// BindingStatus is the lifecycle state of a binding record.
type BindingStatus string

const (
	BindingActive  BindingStatus = "active"
	BindingPaused  BindingStatus = "paused"
	BindingRevoked BindingStatus = "revoked"
)

// Valid reports whether the binding status is known.
func (s BindingStatus) Valid() bool {
	return s == BindingActive || s == BindingPaused || s == BindingRevoked
}

// Binding maps one external route to a stable session key.
type Binding struct {
	ID           string        `json:"binding_id"`
	Channel      string        `json:"channel"`
	AccountID    string        `json:"account_id"`
	PeerID       string        `json:"peer_id"`
	ThreadID     string        `json:"thread_id"`
	PrincipalID  string        `json:"principal_id"`
	SessionKey   string        `json:"session_key"`
	AgentProfile string        `json:"agent_profile"`
	Workspace    string        `json:"workspace,omitempty"`
	Mode         BindingMode   `json:"binding_mode"`
	Status       BindingStatus `json:"status"`
	CreatedAt    time.Time     `json:"created_at,omitempty"`
	LastSeenAt   time.Time     `json:"last_seen_at,omitempty"`
}

// Validate checks binding identity and route bounds.
func (b Binding) Validate() error {
	if !validGatewayID(b.ID, "gwb_") {
		return invalidEnvelope("binding.binding_id is invalid")
	}
	if !validChannelName(b.Channel) {
		return invalidEnvelope("binding.channel is invalid")
	}
	if !validMachineText(b.AccountID, 0, maxAccountBytes) {
		return invalidEnvelope("binding.account_id is invalid")
	}
	if !validMachineText(b.PeerID, 1, maxPeerBytes) {
		return invalidEnvelope("binding.peer_id is invalid")
	}
	if !validMachineText(b.ThreadID, 0, maxThreadBytes) {
		return invalidEnvelope("binding.thread_id is invalid")
	}
	if !validGatewayID(b.PrincipalID, "gwp_") {
		return invalidEnvelope("binding.principal_id is invalid")
	}
	if !validMachineText(b.SessionKey, 1, maxSessionKeyBytes) {
		return invalidEnvelope("binding.session_key is invalid")
	}
	if !validMachineText(b.AgentProfile, 1, maxAgentProfileBytes) {
		return invalidEnvelope("binding.agent_profile is invalid")
	}
	if !validMachineText(b.Workspace, 0, maxWorkspaceBytes) {
		return invalidEnvelope("binding.workspace is invalid")
	}
	if !b.Mode.Valid() {
		return invalidEnvelope("binding.binding_mode is invalid")
	}
	if !b.Status.Valid() {
		return invalidEnvelope("binding.status is invalid")
	}
	if err := validateOptionalUTC("binding.created_at", b.CreatedAt); err != nil {
		return err
	}
	return validateOptionalUTC("binding.last_seen_at", b.LastSeenAt)
}

// BindingResolver resolves the binding for a verified principal and origin.
// Implementations default to isolated and must audit cross-principal reuse.
type BindingResolver interface {
	Resolve(ctx context.Context, principal Principal, origin Origin) (Binding, error)
}

// AdmissionMode tells the runtime how an admitted event enters a session.
type AdmissionMode string

const (
	AdmissionInterrupt AdmissionMode = "interrupt"
	AdmissionQueue     AdmissionMode = "queue"
	AdmissionReject    AdmissionMode = "reject"
)

// Valid reports whether the admission mode is known.
func (m AdmissionMode) Valid() bool {
	switch m {
	case AdmissionInterrupt, AdmissionQueue, AdmissionReject:
		return true
	default:
		return false
	}
}

// AdmissionDecision is the outcome of admission.
type AdmissionDecision struct {
	Mode   AdmissionMode `json:"mode"`
	Reason string        `json:"reason,omitempty"`
}

// Validate checks the decision shape.
func (d AdmissionDecision) Validate() error {
	if !d.Mode.Valid() {
		return NewError(ErrorCodeInternal, "gateway.admission", "invalid admission mode")
	}
	if !validMachineText(d.Reason, 0, maxPeerBytes) {
		return NewError(ErrorCodeInternal, "gateway.admission", "invalid admission reason")
	}
	return nil
}

// Admission decides whether an already-validated envelope is dispatched,
// queued or rejected. It must not mutate the envelope.
type Admission interface {
	Admit(ctx context.Context, envelope Envelope) (AdmissionDecision, error)
}

// Route is the router's resolved binding, session and delivery decision.
type Route Target

// Validate checks the routed target.
func (r Route) Validate() error {
	return Target(r).Validate(DirectionInbound)
}

// EnvelopeRouter resolves the session route for an admitted envelope. The
// concrete legacy Router in router.go is a separate pre-control-plane path.
type EnvelopeRouter interface {
	Route(ctx context.Context, envelope Envelope) (Route, error)
}

// OutboundDelivery persists an outbound envelope before any send attempt. It
// returns the durable outbox row id.
type OutboundDelivery interface {
	Enqueue(ctx context.Context, envelope Envelope) (string, error)
}
