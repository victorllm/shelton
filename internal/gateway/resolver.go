package gateway

import (
	"context"
	"strings"
	"time"

	"shelton/internal/model"
	"shelton/internal/session"
)

// localOwnerExternalID is the canonical identity for a local owner. Payload or
// claim-supplied ids never override it: every local token on the same channel
// resolves to the same stable principal.
const localOwnerExternalID = "local_owner"

// PrincipalStore is the persistence surface the principal resolver needs. It is
// defined here, on the consumer side, so the gateway does not depend on a
// concrete store implementation.
type PrincipalStore interface {
	GatewayPrincipalByChannelExternalID(ctx context.Context, channel, externalID string) (model.GatewayPrincipal, error)
	UpsertGatewayPrincipal(ctx context.Context, principal model.GatewayPrincipal) (model.GatewayPrincipal, error)
}

// BindingStore is the persistence surface the binding resolver needs.
type BindingStore interface {
	GatewayBindingByRoute(ctx context.Context, channel, accountID, peerID, threadID string) (model.GatewayBinding, error)
	UpsertGatewayBinding(ctx context.Context, binding model.GatewayBinding, allowReassign bool) (model.GatewayBinding, error)
	ActiveUnifiedGatewayBinding(ctx context.Context, principalID string) (model.GatewayBinding, error)
}

// StorePrincipalResolver maps verified channel claims to a durable principal.
// It ignores identity supplied by message payloads; only the auth kind and the
// channel-verified claims/origin are consulted.
type StorePrincipalResolver struct {
	store PrincipalStore
	now   func() time.Time
}

// StorePrincipalResolverOptions configures a StorePrincipalResolver.
type StorePrincipalResolverOptions struct {
	Store PrincipalStore
	Now   func() time.Time
}

// NewStorePrincipalResolver validates options.
func NewStorePrincipalResolver(options StorePrincipalResolverOptions) (*StorePrincipalResolver, error) {
	if options.Store == nil {
		return nil, NewError(ErrorCodeInternal, "gateway.principal_resolver",
			"principal store is required")
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &StorePrincipalResolver{store: options.Store, now: now}, nil
}

// Resolve implements PrincipalResolver. The channel must have verified the
// credential named by claims.AuthKind (pairing/allowlist/HMAC/internal) before
// calling; this resolver maps that verified evidence and never treats payload
// identity fields as proof. Unauthorized users must be rejected before
// resolution so no active principal is minted for them.
func (r *StorePrincipalResolver) Resolve(ctx context.Context, claims PrincipalClaims, origin Origin) (Principal, error) {
	const op = "gateway.principal_resolver"
	if ctx == nil {
		return Principal{}, NewError(ErrorCodeInternal, op, "context is nil")
	}
	if err := origin.Validate(); err != nil {
		return Principal{}, err
	}
	if err := claims.Validate(); err != nil {
		return Principal{}, err
	}
	if claims.Channel != origin.Channel {
		return Principal{}, WrapError(ErrorCodeUnauthorized, op,
			"claim channel does not match origin", nil)
	}
	if err := validateAuthKindForChannel(origin.ChannelKind, claims.AuthKind); err != nil {
		return Principal{}, err
	}

	kind, trust, externalID := principalIdentity(claims)
	if externalID == "" {
		return Principal{}, NewError(ErrorCodeUnauthorized, op,
			"authenticated identity is empty")
	}
	now := r.now().UTC().Truncate(time.Second)

	existing, err := r.store.GatewayPrincipalByChannelExternalID(ctx, origin.Channel, externalID)
	switch {
	case err == nil:
		if existing.Kind != string(kind) {
			return Principal{}, NewError(ErrorCodeUnauthorized, op,
				"identity is already bound to a different principal kind")
		}
		if existing.Status != model.GatewayPrincipalActive {
			return Principal{}, NewError(ErrorCodeUnauthorized, op,
				"principal is not active")
		}
		record := model.GatewayPrincipal{
			ID:          existing.ID,
			Kind:        string(kind),
			Channel:     origin.Channel,
			ExternalID:  externalID,
			DisplayName: claims.DisplayName,
			Trust:       string(trust),
			Scopes:      existing.Scopes,
			Status:      model.GatewayPrincipalActive,
			CreatedAt:   existing.CreatedAt,
			LastSeenAt:  now,
		}
		stored, err := r.store.UpsertGatewayPrincipal(ctx, record)
		if err != nil {
			return Principal{}, mapGatewayStoreError(op, err)
		}
		return principalFromRecord(stored), nil
	case model.IsCode(err, model.CodeNotFound):
		principalID, err := NewPrincipalID()
		if err != nil {
			return Principal{}, WrapError(ErrorCodeInternal, op,
				"generate principal id", err)
		}
		record := model.GatewayPrincipal{
			ID:          principalID,
			Kind:        string(kind),
			Channel:     origin.Channel,
			ExternalID:  externalID,
			DisplayName: claims.DisplayName,
			Trust:       string(trust),
			Scopes:      []string{},
			Status:      model.GatewayPrincipalActive,
			CreatedAt:   now,
			LastSeenAt:  now,
		}
		stored, err := r.store.UpsertGatewayPrincipal(ctx, record)
		if err != nil {
			return Principal{}, mapGatewayStoreError(op, err)
		}
		return principalFromRecord(stored), nil
	default:
		return Principal{}, mapGatewayStoreError(op, err)
	}
}

// principalIdentity maps verified authentication evidence to the principal
// kind, trust and stable external identity. Local and HMAC identities are
// derived from the channel, never from self-asserted payload fields.
func principalIdentity(claims PrincipalClaims) (PrincipalKind, TrustLevel, string) {
	switch claims.AuthKind {
	case AuthLocalToken:
		return PrincipalLocalOwner, TrustTrustedLocal, localOwnerExternalID
	case AuthPairing:
		return PrincipalExternalUser, TrustPaired, claims.ExternalID
	case AuthAllowlist:
		return PrincipalExternalUser, TrustAllowlisted, claims.ExternalID
	case AuthHMAC:
		return PrincipalService, TrustService, claims.ExternalID
	case AuthInternal:
		return PrincipalSystem, TrustService, claims.ExternalID
	default:
		return "", "", ""
	}
}

// BindingPolicy is the per-route creation and reuse policy. It is supplied by
// composition code that knows the channel's chat type and can construct the
// canonical gw:<channel>:<chat_type>:<peer>[:<thread>] session key with
// session.BuildKey. An empty policy only permits exact existing matches.
type BindingPolicy struct {
	// SessionKey is the canonical session key for a new isolated binding.
	SessionKey string
	// AgentProfile defaults to "default".
	AgentProfile string
	// Workspace is an optional workspace hint; PathGuard still constrains paths.
	Workspace string
	// AllowThreadFallback permits a thread to share the parent route's binding.
	AllowThreadFallback bool
	// AllowUnified permits reuse of an existing active unified binding. It is
	// only honored for local-origin traffic.
	AllowUnified bool
	// UnifiedSessionKey explicitly joins a trusted local session. It selects
	// unified mode even when no unified binding exists yet.
	UnifiedSessionKey string
	// AllowCrossPrincipal explicitly authorizes reassigning an existing route
	// from another principal. The store records a gateway.binding.reassigned
	// event in the same transaction.
	AllowCrossPrincipal bool
}

// BindingPolicyFunc supplies the policy for one principal/origin pair.
type BindingPolicyFunc func(principal Principal, origin Origin) (BindingPolicy, error)

// StoreBindingResolver resolves route identities to stable session keys. It
// defaults to isolated bindings and never merges routes implicitly.
type StoreBindingResolver struct {
	store  BindingStore
	policy BindingPolicyFunc
	now    func() time.Time
}

// StoreBindingResolverOptions configures a StoreBindingResolver.
type StoreBindingResolverOptions struct {
	Store  BindingStore
	Policy BindingPolicyFunc
	Now    func() time.Time
}

// NewStoreBindingResolver validates options.
func NewStoreBindingResolver(options StoreBindingResolverOptions) (*StoreBindingResolver, error) {
	if options.Store == nil {
		return nil, NewError(ErrorCodeInternal, "gateway.binding_resolver",
			"binding store is required")
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &StoreBindingResolver{store: options.Store, policy: options.Policy, now: now}, nil
}

// Resolve implements BindingResolver.
func (r *StoreBindingResolver) Resolve(ctx context.Context, principal Principal, origin Origin) (Binding, error) {
	const op = "gateway.binding_resolver"
	if ctx == nil {
		return Binding{}, NewError(ErrorCodeInternal, op, "context is nil")
	}
	if err := principal.Validate(); err != nil {
		return Binding{}, err
	}
	if principal.Status != "" && principal.Status != PrincipalActive {
		return Binding{}, NewError(ErrorCodeUnauthorized, op, "principal is not active")
	}
	if err := origin.Validate(); err != nil {
		return Binding{}, err
	}
	if principal.Channel != "" && principal.Channel != origin.Channel {
		return Binding{}, NewError(ErrorCodeUnauthorized, op,
			"principal channel does not match origin")
	}
	if err := validatePrincipalForOrigin(principal, origin); err != nil {
		return Binding{}, err
	}
	policy := BindingPolicy{}
	if r.policy != nil {
		var err error
		policy, err = r.policy(principal, origin)
		if err != nil {
			return Binding{}, WrapError(ErrorCodeInternal, op,
				"binding policy failed", err)
		}
	}
	return r.resolve(ctx, principal, origin, policy, op)
}

func (r *StoreBindingResolver) resolve(ctx context.Context, principal Principal,
	origin Origin, policy BindingPolicy, op string,
) (Binding, error) {
	now := r.now().UTC().Truncate(time.Second)

	existing, err := r.store.GatewayBindingByRoute(ctx, origin.Channel, origin.Account,
		origin.Peer, origin.Thread)
	switch {
	case err == nil:
		return r.resolveExact(ctx, principal, origin, policy, existing, now, op)
	case !model.IsCode(err, model.CodeNotFound):
		return Binding{}, mapGatewayStoreError(op, err)
	}

	if origin.Thread != "" && policy.AllowThreadFallback {
		parent, err := r.store.GatewayBindingByRoute(ctx, origin.Channel, origin.Account,
			origin.Peer, "")
		switch {
		case err == nil:
			if parent.Status != model.GatewayBindingActive {
				return Binding{}, NewError(ErrorCodeUnauthorized, op,
					"parent binding is not active")
			}
			if parent.PrincipalID != principal.ID {
				// A thread fallback reuses the parent's session, so it is a
				// cross-principal reuse even though it creates no new route.
				return Binding{}, NewError(ErrorCodeUnauthorized, op,
					"parent binding belongs to another principal")
			}
			parent.LastSeenAt = now
			stored, err := r.store.UpsertGatewayBinding(ctx, parent, false)
			if err != nil {
				return Binding{}, mapGatewayStoreError(op, err)
			}
			return bindingFromRecord(stored), nil
		case !model.IsCode(err, model.CodeNotFound):
			return Binding{}, mapGatewayStoreError(op, err)
		}
	}

	sessionKey := strings.TrimSpace(policy.SessionKey)
	mode := BindingIsolated
	if policy.AllowUnified {
		if origin.ChannelKind != ChannelLocal {
			return Binding{}, NewError(ErrorCodeUnauthorized, op,
				"unified bindings are only allowed on local channels")
		}
	}
	if explicit := strings.TrimSpace(policy.UnifiedSessionKey); explicit != "" {
		sessionKey = explicit
		mode = BindingUnified
	} else if policy.AllowUnified {
		unified, err := r.store.ActiveUnifiedGatewayBinding(ctx, principal.ID)
		switch {
		case err == nil:
			sessionKey = unified.SessionKey
			mode = BindingUnified
		case !model.IsCode(err, model.CodeNotFound):
			return Binding{}, mapGatewayStoreError(op, err)
		}
	}
	if sessionKey == "" {
		return Binding{}, NewError(ErrorCodeUnauthorized, op,
			"no binding policy for this route")
	}
	if err := session.ValidateKey(sessionKey); err != nil {
		return Binding{}, WrapError(ErrorCodeInvalidEnvelope, op,
			"session key is invalid", err)
	}
	bindingID, err := NewBindingID()
	if err != nil {
		return Binding{}, WrapError(ErrorCodeInternal, op,
			"generate binding id", err)
	}
	agentProfile := strings.TrimSpace(policy.AgentProfile)
	if agentProfile == "" {
		agentProfile = "default"
	}
	record := model.GatewayBinding{
		ID:           bindingID,
		Channel:      origin.Channel,
		AccountID:    origin.Account,
		PeerID:       origin.Peer,
		ThreadID:     origin.Thread,
		PrincipalID:  principal.ID,
		SessionKey:   sessionKey,
		AgentProfile: agentProfile,
		Workspace:    strings.TrimSpace(policy.Workspace),
		Mode:         string(mode),
		Status:       model.GatewayBindingActive,
		CreatedAt:    now,
		LastSeenAt:   now,
	}
	stored, err := r.store.UpsertGatewayBinding(ctx, record, false)
	if err != nil {
		return Binding{}, mapGatewayStoreError(op, err)
	}
	return bindingFromRecord(stored), nil
}

func (r *StoreBindingResolver) resolveExact(ctx context.Context, principal Principal,
	origin Origin, policy BindingPolicy, existing model.GatewayBinding,
	now time.Time, op string,
) (Binding, error) {
	if existing.Status != model.GatewayBindingActive {
		return Binding{}, NewError(ErrorCodeUnauthorized, op,
			"binding is not active")
	}
	allowReassign := false
	candidate := existing
	if existing.PrincipalID != principal.ID {
		if !policy.AllowCrossPrincipal {
			return Binding{}, NewError(ErrorCodeUnauthorized, op,
				"binding route is owned by another principal")
		}
		allowReassign = true
		candidate.PrincipalID = principal.ID
		if key := strings.TrimSpace(policy.SessionKey); key != "" {
			if err := session.ValidateKey(key); err != nil {
				return Binding{}, WrapError(ErrorCodeInvalidEnvelope, op,
					"session key is invalid", err)
			}
			candidate.SessionKey = key
		}
	}
	if profile := strings.TrimSpace(policy.AgentProfile); profile != "" {
		candidate.AgentProfile = profile
	}
	if workspace := strings.TrimSpace(policy.Workspace); workspace != "" {
		candidate.Workspace = workspace
	}
	candidate.LastSeenAt = now
	stored, err := r.store.UpsertGatewayBinding(ctx, candidate, allowReassign)
	if err != nil {
		return Binding{}, mapGatewayStoreError(op, err)
	}
	return bindingFromRecord(stored), nil
}

func principalFromRecord(record model.GatewayPrincipal) Principal {
	return Principal{
		ID:          record.ID,
		Kind:        PrincipalKind(record.Kind),
		Channel:     record.Channel,
		ExternalID:  record.ExternalID,
		DisplayName: record.DisplayName,
		Trust:       TrustLevel(record.Trust),
		Scopes:      append([]string(nil), record.Scopes...),
		Status:      PrincipalStatus(record.Status),
		CreatedAt:   record.CreatedAt,
		LastSeenAt:  record.LastSeenAt,
	}
}

func bindingFromRecord(record model.GatewayBinding) Binding {
	return Binding{
		ID:           record.ID,
		Channel:      record.Channel,
		AccountID:    record.AccountID,
		PeerID:       record.PeerID,
		ThreadID:     record.ThreadID,
		PrincipalID:  record.PrincipalID,
		SessionKey:   record.SessionKey,
		AgentProfile: record.AgentProfile,
		Workspace:    record.Workspace,
		Mode:         BindingMode(record.Mode),
		Status:       BindingStatus(record.Status),
		CreatedAt:    record.CreatedAt,
		LastSeenAt:   record.LastSeenAt,
	}
}

// PrincipalFromRecord converts a persisted principal record into the verified
// control-plane identity. Inbox handlers reload the record at execution time
// and must check Status before acting on an item admitted earlier.
func PrincipalFromRecord(record model.GatewayPrincipal) Principal {
	return principalFromRecord(record)
}

// BindingFromRecord converts a persisted binding record into the control-plane
// binding. Callers must still verify that the route and session key match the
// Envelope they are executing.
func BindingFromRecord(record model.GatewayBinding) Binding {
	return bindingFromRecord(record)
}

// RouteSessionKey builds the documented §13.2 gateway key for a route. Callers
// that have the chat type (for example from content metadata) should use this
// instead of hand-writing keys, then pass the result as BindingPolicy.SessionKey.
func RouteSessionKey(origin Origin, chatType ChatType) (string, error) {
	if !chatType.Valid() {
		return "", invalidEnvelope("chat type is invalid")
	}
	parts := []string{"gw", origin.Channel, string(chatType), origin.Peer}
	if origin.Thread != "" {
		parts = append(parts, origin.Thread)
	}
	key, err := session.BuildKey(parts...)
	if err != nil {
		return "", WrapError(ErrorCodeInvalidEnvelope, "gateway.session_key",
			"build session key", err)
	}
	return key, nil
}

func mapGatewayStoreError(op string, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case model.IsCode(err, model.CodeNotFound):
		return WrapError(ErrorCodeNotFound, op, "gateway record not found", err)
	case model.IsCode(err, model.CodeQueueFull):
		return WrapError(ErrorCodeQueueFull, op, "gateway inbox is full", err)
	case model.IsCode(err, model.CodeInvalidTransition):
		return WrapError(ErrorCodeInvalidTransition, op,
			"gateway state transition is invalid", err)
	case model.IsCode(err, model.CodeLeaseLost):
		return WrapError(ErrorCodeLeaseLost, op, "gateway lease was lost", err)
	case model.IsCode(err, model.CodeForbidden), model.IsCode(err, model.CodeConflict),
		model.IsCode(err, model.CodeUnauthorized):
		return WrapError(ErrorCodeUnauthorized, op,
			"principal or binding is not authorized", err)
	case model.IsCode(err, model.CodeInvalidInput):
		return WrapError(ErrorCodeInvalidEnvelope, op,
			"gateway record is invalid", err)
	default:
		return WrapError(ErrorCodeInternal, op, "gateway store operation failed", err)
	}
}

var _ PrincipalResolver = (*StorePrincipalResolver)(nil)
var _ BindingResolver = (*StoreBindingResolver)(nil)
