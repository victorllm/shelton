package gateway

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

type fakeBindingAudit struct {
	Type                string
	BindingID           string
	PrincipalID         string
	PreviousPrincipalID string
}

type fakeGatewayStore struct {
	mu         sync.Mutex
	principals map[string]model.GatewayPrincipal
	bindings   map[string]model.GatewayBinding
	events     []fakeBindingAudit
}

func newFakeGatewayStore() *fakeGatewayStore {
	return &fakeGatewayStore{
		principals: make(map[string]model.GatewayPrincipal),
		bindings:   make(map[string]model.GatewayBinding),
	}
}

func fakePrincipalKey(channel, externalID string) string {
	return channel + "\x00" + externalID
}

func fakeBindingKey(channel, accountID, peerID, threadID string) string {
	return channel + "\x00" + accountID + "\x00" + peerID + "\x00" + threadID
}

func (f *fakeGatewayStore) seedPrincipal(principal model.GatewayPrincipal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.principals[fakePrincipalKey(principal.Channel, principal.ExternalID)] = principal
}

func (f *fakeGatewayStore) GatewayPrincipalByChannelExternalID(_ context.Context, channel, externalID string) (model.GatewayPrincipal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	principal, ok := f.principals[fakePrincipalKey(channel, externalID)]
	if !ok {
		return model.GatewayPrincipal{}, model.NewError(model.CodeNotFound,
			"fake.gateway_principal", "principal not found")
	}
	return principal, nil
}

func (f *fakeGatewayStore) UpsertGatewayPrincipal(_ context.Context, principal model.GatewayPrincipal) (model.GatewayPrincipal, error) {
	if err := principal.Validate(); err != nil {
		return model.GatewayPrincipal{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fakePrincipalKey(principal.Channel, principal.ExternalID)
	if existing, ok := f.principals[key]; ok {
		if existing.Kind != principal.Kind {
			return model.GatewayPrincipal{}, model.NewError(model.CodeConflict,
				"fake.gateway_principal", "kind conflict")
		}
		if principal.Status == model.GatewayPrincipalActive &&
			existing.Status != model.GatewayPrincipalActive {
			return model.GatewayPrincipal{}, model.NewError(model.CodeForbidden,
				"fake.gateway_principal", "inactive principal")
		}
		principal.ID = existing.ID
		principal.CreatedAt = existing.CreatedAt
	}
	f.principals[key] = principal
	return principal, nil
}

func (f *fakeGatewayStore) GatewayBindingByRoute(_ context.Context, channel, accountID, peerID, threadID string) (model.GatewayBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	binding, ok := f.bindings[fakeBindingKey(channel, accountID, peerID, threadID)]
	if !ok {
		return model.GatewayBinding{}, model.NewError(model.CodeNotFound,
			"fake.gateway_binding", "binding not found")
	}
	return binding, nil
}

func (f *fakeGatewayStore) UpsertGatewayBinding(_ context.Context, binding model.GatewayBinding, allowReassign bool) (model.GatewayBinding, error) {
	if err := binding.Validate(); err != nil {
		return model.GatewayBinding{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fakeBindingKey(binding.Channel, binding.AccountID, binding.PeerID, binding.ThreadID)
	existing, ok := f.bindings[key]
	if !ok {
		f.bindings[key] = binding
		f.events = append(f.events, fakeBindingAudit{
			Type: "gateway.binding.created", BindingID: binding.ID,
			PrincipalID: binding.PrincipalID,
		})
		return binding, nil
	}
	if (existing.PrincipalID != binding.PrincipalID ||
		existing.Status == model.GatewayBindingRevoked) && !allowReassign {
		return model.GatewayBinding{}, model.NewError(model.CodeForbidden,
			"fake.gateway_binding", "binding is not reassignable")
	}
	event := fakeBindingAudit{
		BindingID:   existing.ID,
		PrincipalID: binding.PrincipalID,
	}
	switch {
	case existing.PrincipalID != binding.PrincipalID:
		event.Type = "gateway.binding.reassigned"
		event.PreviousPrincipalID = existing.PrincipalID
	case existing.SessionKey != binding.SessionKey ||
		existing.Mode != binding.Mode ||
		existing.Status != binding.Status ||
		existing.AgentProfile != binding.AgentProfile ||
		existing.Workspace != binding.Workspace:
		event.Type = "gateway.binding.updated"
	}
	if event.Type != "" {
		f.events = append(f.events, event)
	}
	binding.ID = existing.ID
	binding.CreatedAt = existing.CreatedAt
	f.bindings[key] = binding
	return binding, nil
}

func (f *fakeGatewayStore) ActiveUnifiedGatewayBinding(_ context.Context, principalID string) (model.GatewayBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, binding := range f.bindings {
		if binding.PrincipalID == principalID &&
			binding.Mode == model.GatewayBindingUnified &&
			binding.Status == model.GatewayBindingActive {
			return binding, nil
		}
	}
	return model.GatewayBinding{}, model.NewError(model.CodeNotFound,
		"fake.gateway_binding", "unified binding not found")
}

func (f *fakeGatewayStore) bindingCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bindings)
}

func (f *fakeGatewayStore) lastEvent() fakeBindingAudit {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.events) == 0 {
		return fakeBindingAudit{}
	}
	return f.events[len(f.events)-1]
}

func testGatewayID(prefix string, fill byte) string {
	return prefix + strings.Repeat(string([]byte{fill}), 32)
}

func testNow() time.Time {
	return time.Unix(1_800_000_000, 0).UTC()
}

func resolverTestOrigin(channel string, kind ChannelKind, peer string) Origin {
	return Origin{
		Channel:           channel,
		ChannelKind:       kind,
		Peer:              peer,
		PlatformMessageID: "m1",
		ReceivedAt:        testNow(),
	}
}

func newTestPrincipalResolver(t *testing.T, store *fakeGatewayStore) *StorePrincipalResolver {
	t.Helper()
	resolver, err := NewStorePrincipalResolver(StorePrincipalResolverOptions{
		Store: store,
		Now:   testNow,
	})
	if err != nil {
		t.Fatalf("NewStorePrincipalResolver: %v", err)
	}
	return resolver
}

func newTestBindingResolver(t *testing.T, store *fakeGatewayStore, policy BindingPolicyFunc) *StoreBindingResolver {
	t.Helper()
	resolver, err := NewStoreBindingResolver(StoreBindingResolverOptions{
		Store:  store,
		Policy: policy,
		Now:    testNow,
	})
	if err != nil {
		t.Fatalf("NewStoreBindingResolver: %v", err)
	}
	return resolver
}

func testExternalPrincipal(fill byte) Principal {
	return Principal{
		ID:          testGatewayID("gwp_", fill),
		Kind:        PrincipalExternalUser,
		Channel:     "telegram",
		ExternalID:  "42",
		DisplayName: "Alice",
		Trust:       TrustPaired,
		Scopes:      []string{},
		Status:      PrincipalActive,
	}
}

func TestStorePrincipalResolverMapsVerifiedAuthKinds(t *testing.T) {
	tests := []struct {
		name      string
		claims    PrincipalClaims
		origin    Origin
		wantKind  PrincipalKind
		wantTrust TrustLevel
		wantIdent string
	}{
		{
			name: "local token ignores payload identity",
			claims: PrincipalClaims{
				Channel: "local", ExternalID: "spoofed-user", AuthKind: AuthLocalToken,
			},
			origin:    resolverTestOrigin("local", ChannelLocal, "local-peer"),
			wantKind:  PrincipalLocalOwner,
			wantTrust: TrustTrustedLocal,
			wantIdent: localOwnerExternalID,
		},
		{
			name: "telegram pairing",
			claims: PrincipalClaims{
				Channel: "telegram", ExternalID: "42", DisplayName: "Alice",
				AuthKind: AuthPairing,
			},
			origin:    resolverTestOrigin("telegram", ChannelExternal, "100"),
			wantKind:  PrincipalExternalUser,
			wantTrust: TrustPaired,
			wantIdent: "42",
		},
		{
			name: "telegram allowlist",
			claims: PrincipalClaims{
				Channel: "telegram", ExternalID: "42", AuthKind: AuthAllowlist,
			},
			origin:    resolverTestOrigin("telegram", ChannelExternal, "100"),
			wantKind:  PrincipalExternalUser,
			wantTrust: TrustAllowlisted,
			wantIdent: "42",
		},
		{
			name: "webhook hmac",
			claims: PrincipalClaims{
				Channel: "webhook", ExternalID: "deploy", AuthKind: AuthHMAC,
			},
			origin:    resolverTestOrigin("webhook", ChannelExternal, "ci"),
			wantKind:  PrincipalService,
			wantTrust: TrustService,
			wantIdent: "deploy",
		},
		{
			name: "internal system",
			claims: PrincipalClaims{
				Channel: "cron", ExternalID: "cron:nightly", AuthKind: AuthInternal,
			},
			origin:    resolverTestOrigin("cron", ChannelInternal, "cron"),
			wantKind:  PrincipalSystem,
			wantTrust: TrustService,
			wantIdent: "cron:nightly",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := newFakeGatewayStore()
			resolver := newTestPrincipalResolver(t, store)
			principal, err := resolver.Resolve(context.Background(), test.claims, test.origin)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if principal.Kind != test.wantKind || principal.Trust != test.wantTrust {
				t.Errorf("kind/trust = %q/%q, want %q/%q",
					principal.Kind, principal.Trust, test.wantKind, test.wantTrust)
			}
			if principal.ExternalID != test.wantIdent {
				t.Errorf("external id = %q, want %q", principal.ExternalID, test.wantIdent)
			}
			if principal.Channel != test.origin.Channel || principal.Status != PrincipalActive {
				t.Errorf("principal = %+v", principal)
			}
			if len(principal.ID) != len("gwp_")+32 || !strings.HasPrefix(principal.ID, "gwp_") {
				t.Errorf("principal id = %q", principal.ID)
			}

			// Replaying the same authenticated event must resolve to the same
			// canonical principal (idempotent redelivery, no duplicate rows).
			replayed, err := resolver.Resolve(context.Background(), test.claims, test.origin)
			if err != nil {
				t.Fatalf("replayed Resolve: %v", err)
			}
			if replayed.ID != principal.ID {
				t.Errorf("replay principal id = %q, want %q", replayed.ID, principal.ID)
			}
		})
	}
}

func TestStorePrincipalResolverRejectsForgedIdentity(t *testing.T) {
	valid := resolverTestOrigin("telegram", ChannelExternal, "100")
	tests := []struct {
		name   string
		claims PrincipalClaims
		origin Origin
	}{
		{
			name: "local token on external origin",
			claims: PrincipalClaims{
				Channel: "telegram", ExternalID: "42", AuthKind: AuthLocalToken,
			},
			origin: valid,
		},
		{
			name: "pairing claim on local origin",
			claims: PrincipalClaims{
				Channel: "local", ExternalID: "42", AuthKind: AuthPairing,
			},
			origin: resolverTestOrigin("local", ChannelLocal, "peer"),
		},
		{
			name: "hmac claim on internal origin",
			claims: PrincipalClaims{
				Channel: "cron", ExternalID: "deploy", AuthKind: AuthHMAC,
			},
			origin: resolverTestOrigin("cron", ChannelInternal, "cron"),
		},
		{
			name: "claim channel mismatch",
			claims: PrincipalClaims{
				Channel: "webhook", ExternalID: "42", AuthKind: AuthPairing,
			},
			origin: valid,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := newFakeGatewayStore()
			resolver := newTestPrincipalResolver(t, store)
			if _, err := resolver.Resolve(context.Background(), test.claims, test.origin); err == nil {
				t.Fatal("expected forged identity to be rejected")
			}
			if store.bindingCount() != 0 {
				t.Fatal("forged identity created state")
			}
		})
	}

	t.Run("revoked and pending principals are not active", func(t *testing.T) {
		for _, status := range []string{model.GatewayPrincipalRevoked, model.GatewayPrincipalPending} {
			store := newFakeGatewayStore()
			store.seedPrincipal(model.GatewayPrincipal{
				ID:          testGatewayID("gwp_", 'a'),
				Kind:        model.GatewayPrincipalExternalUser,
				Channel:     "telegram",
				ExternalID:  "42",
				DisplayName: "Alice",
				Trust:       model.GatewayTrustPaired,
				Scopes:      []string{},
				Status:      status,
				CreatedAt:   testNow(),
				LastSeenAt:  testNow(),
			})
			resolver := newTestPrincipalResolver(t, store)
			_, err := resolver.Resolve(context.Background(), PrincipalClaims{
				Channel: "telegram", ExternalID: "42", AuthKind: AuthPairing,
			}, valid)
			if !IsCode(err, ErrorCodeUnauthorized) {
				t.Errorf("status %q error = %v, want GATEWAY_UNAUTHORIZED", status, err)
			}
		}
	})

	t.Run("identity kind cannot be replayed across auth kinds", func(t *testing.T) {
		store := newFakeGatewayStore()
		store.seedPrincipal(model.GatewayPrincipal{
			ID:          testGatewayID("gwp_", 'b'),
			Kind:        model.GatewayPrincipalService,
			Channel:     "telegram",
			ExternalID:  "42",
			DisplayName: "Alice",
			Trust:       model.GatewayTrustService,
			Scopes:      []string{},
			Status:      model.GatewayPrincipalActive,
			CreatedAt:   testNow(),
			LastSeenAt:  testNow(),
		})
		resolver := newTestPrincipalResolver(t, store)
		_, err := resolver.Resolve(context.Background(), PrincipalClaims{
			Channel: "telegram", ExternalID: "42", AuthKind: AuthPairing,
		}, valid)
		if !IsCode(err, ErrorCodeUnauthorized) {
			t.Errorf("kind collision error = %v, want GATEWAY_UNAUTHORIZED", err)
		}
	})
}

func TestStoreBindingResolverCreatesIsolatedBindingOnce(t *testing.T) {
	store := newFakeGatewayStore()
	policy := BindingPolicy{
		SessionKey:   "gw:telegram:private:100",
		AgentProfile: "default",
	}
	resolver := newTestBindingResolver(t, store, func(Principal, Origin) (BindingPolicy, error) {
		return policy, nil
	})
	principal := testExternalPrincipal('a')
	origin := resolverTestOrigin("telegram", ChannelExternal, "100")

	first, err := resolver.Resolve(context.Background(), principal, origin)
	if err != nil {
		t.Fatalf("first Resolve: %v", err)
	}
	if first.ID == "" || first.SessionKey != policy.SessionKey ||
		first.Mode != BindingIsolated || first.Status != BindingActive {
		t.Errorf("binding = %+v", first)
	}
	if first.PrincipalID != principal.ID || first.ThreadID != "" {
		t.Errorf("binding identity = %+v", first)
	}
	second, err := resolver.Resolve(context.Background(), principal, origin)
	if err != nil {
		t.Fatalf("second Resolve: %v", err)
	}
	if second.ID != first.ID {
		t.Errorf("second binding id = %q, want %q", second.ID, first.ID)
	}
	if store.bindingCount() != 1 {
		t.Errorf("binding count = %d, want 1", store.bindingCount())
	}
	if event := store.lastEvent(); event.Type != "gateway.binding.created" {
		t.Errorf("audit event = %+v", event)
	}
}

func TestStoreBindingResolverThreadFallback(t *testing.T) {
	store := newFakeGatewayStore()
	policy := BindingPolicy{SessionKey: "gw:telegram:group:100"}
	resolver := newTestBindingResolver(t, store, func(Principal, Origin) (BindingPolicy, error) {
		return policy, nil
	})
	principal := testExternalPrincipal('a')
	parentOrigin := resolverTestOrigin("telegram", ChannelExternal, "100")
	parent, err := resolver.Resolve(context.Background(), principal, parentOrigin)
	if err != nil {
		t.Fatalf("create parent binding: %v", err)
	}

	fallbackPolicy := BindingPolicy{
		SessionKey:          "gw:telegram:group:100:7",
		AllowThreadFallback: true,
	}
	resolver = newTestBindingResolver(t, store, func(Principal, Origin) (BindingPolicy, error) {
		return fallbackPolicy, nil
	})
	threadOrigin := resolverTestOrigin("telegram", ChannelExternal, "100")
	threadOrigin.Thread = "7"
	threadBinding, err := resolver.Resolve(context.Background(), principal, threadOrigin)
	if err != nil {
		t.Fatalf("thread fallback: %v", err)
	}
	if threadBinding.ID != parent.ID {
		t.Errorf("thread fallback binding = %q, want parent %q", threadBinding.ID, parent.ID)
	}
	if threadBinding.SessionKey != parent.SessionKey {
		t.Errorf("thread fallback session key = %q", threadBinding.SessionKey)
	}
	if store.bindingCount() != 1 {
		t.Errorf("thread fallback created a route row: %d", store.bindingCount())
	}

	// Without fallback, the thread gets its own isolated binding.
	resolver = newTestBindingResolver(t, store, func(Principal, Origin) (BindingPolicy, error) {
		return BindingPolicy{SessionKey: "gw:telegram:group:100:7"}, nil
	})
	threadBinding, err = resolver.Resolve(context.Background(), principal, threadOrigin)
	if err != nil {
		t.Fatalf("isolated thread binding: %v", err)
	}
	if threadBinding.ID == parent.ID || store.bindingCount() != 2 {
		t.Errorf("isolated thread binding = %+v, count = %d", threadBinding, store.bindingCount())
	}

	// A parent bound to another principal is never reused via fallback.
	other := testExternalPrincipal('b')
	other.ID = testGatewayID("gwp_", 'c')
	resolver = newTestBindingResolver(t, store, func(Principal, Origin) (BindingPolicy, error) {
		return BindingPolicy{
			SessionKey:          "gw:telegram:group:100:9",
			AllowThreadFallback: true,
		}, nil
	})
	otherThread := resolverTestOrigin("telegram", ChannelExternal, "100")
	otherThread.Thread = "9"
	if _, err := resolver.Resolve(context.Background(), other, otherThread); !IsCode(err, ErrorCodeUnauthorized) {
		t.Errorf("cross-principal fallback error = %v, want GATEWAY_UNAUTHORIZED", err)
	}
}

func TestStoreBindingResolverUnifiedBindings(t *testing.T) {
	store := newFakeGatewayStore()
	localPrincipal := Principal{
		ID:          testGatewayID("gwp_", 'd'),
		Kind:        PrincipalLocalOwner,
		Channel:     "local",
		ExternalID:  localOwnerExternalID,
		DisplayName: "owner",
		Trust:       TrustTrustedLocal,
		Scopes:      []string{},
		Status:      PrincipalActive,
	}
	resolver := newTestBindingResolver(t, store, func(Principal, Origin) (BindingPolicy, error) {
		return BindingPolicy{UnifiedSessionKey: "cli:local:default"}, nil
	})
	firstOrigin := resolverTestOrigin("local", ChannelLocal, "web")
	first, err := resolver.Resolve(context.Background(), localPrincipal, firstOrigin)
	if err != nil {
		t.Fatalf("explicit unified binding: %v", err)
	}
	if first.Mode != BindingUnified || first.SessionKey != "cli:local:default" {
		t.Errorf("unified binding = %+v", first)
	}

	resolver = newTestBindingResolver(t, store, func(Principal, Origin) (BindingPolicy, error) {
		return BindingPolicy{AllowUnified: true}, nil
	})
	secondOrigin := resolverTestOrigin("local", ChannelLocal, "web-2")
	second, err := resolver.Resolve(context.Background(), localPrincipal, secondOrigin)
	if err != nil {
		t.Fatalf("reuse unified binding: %v", err)
	}
	if second.ID == first.ID || second.Mode != BindingUnified ||
		second.SessionKey != first.SessionKey {
		t.Errorf("second unified binding = %+v", second)
	}

	// Unified is a local-only shortcut; external routes cannot opt in.
	externalPrincipal := testExternalPrincipal('e')
	externalOrigin := resolverTestOrigin("telegram", ChannelExternal, "100")
	if _, err := resolver.Resolve(context.Background(), externalPrincipal, externalOrigin); !IsCode(err, ErrorCodeUnauthorized) {
		t.Errorf("external unified error = %v, want GATEWAY_UNAUTHORIZED", err)
	}
}

func TestStoreBindingResolverCrossPrincipalRequiresAuthorization(t *testing.T) {
	store := newFakeGatewayStore()
	resolver := newTestBindingResolver(t, store, func(Principal, Origin) (BindingPolicy, error) {
		return BindingPolicy{SessionKey: "gw:telegram:private:100"}, nil
	})
	first := testExternalPrincipal('a')
	origin := resolverTestOrigin("telegram", ChannelExternal, "100")
	created, err := resolver.Resolve(context.Background(), first, origin)
	if err != nil {
		t.Fatalf("create binding: %v", err)
	}

	second := testExternalPrincipal('b')
	second.ID = testGatewayID("gwp_", 'f')
	if _, err := resolver.Resolve(context.Background(), second, origin); !IsCode(err, ErrorCodeUnauthorized) {
		t.Fatalf("unauthorized reuse error = %v, want GATEWAY_UNAUTHORIZED", err)
	}

	resolver = newTestBindingResolver(t, store, func(Principal, Origin) (BindingPolicy, error) {
		return BindingPolicy{
			SessionKey:          "gw:telegram:private:200",
			AllowCrossPrincipal: true,
		}, nil
	})
	reassigned, err := resolver.Resolve(context.Background(), second, origin)
	if err != nil {
		t.Fatalf("authorized reuse: %v", err)
	}
	if reassigned.ID != created.ID || reassigned.PrincipalID != second.ID ||
		reassigned.SessionKey != "gw:telegram:private:200" {
		t.Errorf("reassigned binding = %+v", reassigned)
	}
	event := store.lastEvent()
	if event.Type != "gateway.binding.reassigned" ||
		event.PreviousPrincipalID != first.ID || event.PrincipalID != second.ID {
		t.Errorf("reassign audit = %+v", event)
	}
}

func TestStoreBindingResolverRejectsMissingPolicyAndInvalidKey(t *testing.T) {
	store := newFakeGatewayStore()
	resolver := newTestBindingResolver(t, store, nil)
	principal := testExternalPrincipal('a')
	origin := resolverTestOrigin("telegram", ChannelExternal, "100")
	if _, err := resolver.Resolve(context.Background(), principal, origin); !IsCode(err, ErrorCodeUnauthorized) {
		t.Errorf("missing policy error = %v, want GATEWAY_UNAUTHORIZED", err)
	}

	resolver = newTestBindingResolver(t, store, func(Principal, Origin) (BindingPolicy, error) {
		return BindingPolicy{SessionKey: "not a session key"}, nil
	})
	if _, err := resolver.Resolve(context.Background(), principal, origin); !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Errorf("invalid key error = %v, want GATEWAY_INVALID_ENVELOPE", err)
	}

	inactive := principal
	inactive.Status = PrincipalRevoked
	if _, err := resolver.Resolve(context.Background(), inactive, origin); !IsCode(err, ErrorCodeUnauthorized) {
		t.Errorf("inactive principal error = %v, want GATEWAY_UNAUTHORIZED", err)
	}

	mismatched := principal
	mismatched.Channel = "webhook"
	if _, err := resolver.Resolve(context.Background(), mismatched, origin); !IsCode(err, ErrorCodeUnauthorized) {
		t.Errorf("channel mismatch error = %v, want GATEWAY_UNAUTHORIZED", err)
	}
	if store.bindingCount() != 0 {
		t.Errorf("rejected policies created %d bindings", store.bindingCount())
	}
}

func TestRouteSessionKey(t *testing.T) {
	origin := resolverTestOrigin("telegram", ChannelExternal, "100")
	key, err := RouteSessionKey(origin, ChatPrivate)
	if err != nil {
		t.Fatalf("RouteSessionKey: %v", err)
	}
	if key != "gw:telegram:private:100" {
		t.Errorf("session key = %q", key)
	}
	origin.Thread = "7"
	key, err = RouteSessionKey(origin, ChatGroup)
	if err != nil {
		t.Fatalf("RouteSessionKey with thread: %v", err)
	}
	if key != "gw:telegram:group:100:7" {
		t.Errorf("thread session key = %q", key)
	}
	if _, err := RouteSessionKey(origin, ChatType("forum")); !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Errorf("invalid chat type error = %v", err)
	}
}
