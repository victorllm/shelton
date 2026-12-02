package model

import (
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
)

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
