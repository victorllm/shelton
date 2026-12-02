package gateway

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type recordingPrincipalResolver struct {
	principal Principal
	err       error
	claims    PrincipalClaims
	origin    Origin
	calls     int
}

func (r *recordingPrincipalResolver) Resolve(_ context.Context, claims PrincipalClaims, origin Origin) (Principal, error) {
	r.calls++
	r.claims = claims
	r.origin = origin
	return r.principal, r.err
}

type recordingBindingResolver struct {
	binding Binding
	err     error
	calls   int
}

func (r *recordingBindingResolver) Resolve(_ context.Context, _ Principal, _ Origin) (Binding, error) {
	r.calls++
	return r.binding, r.err
}

func systemPrincipal() Principal {
	return Principal{
		ID:         "gwp_0123456789abcdef0123456789abcdef",
		Kind:       PrincipalSystem,
		Channel:    "cron",
		ExternalID: "scheduler",
		Trust:      TrustService,
		Scopes:     []string{},
		Status:     PrincipalActive,
	}
}

func systemBinding(principalID string) Binding {
	return Binding{
		ID:           "gwb_0123456789abcdef0123456789abcdef",
		Channel:      "cron",
		PeerID:       "job_1",
		PrincipalID:  principalID,
		SessionKey:   "cron:job_1",
		AgentProfile: "default",
		Mode:         BindingIsolated,
		Status:       BindingActive,
	}
}

func newInternalOriginTestRouter(t *testing.T) (*InternalOriginRouter, *fakeOutboxStore, *recordingPrincipalResolver, *recordingBindingResolver) {
	t.Helper()
	principal := systemPrincipal()
	principals := &recordingPrincipalResolver{principal: principal}
	bindings := &recordingBindingResolver{binding: systemBinding(principal.ID)}
	store := newFakeOutboxStore()
	manager, err := NewOutboxManager(OutboxManagerOptions{Store: store})
	if err != nil {
		t.Fatalf("NewOutboxManager: %v", err)
	}
	router, err := NewInternalOriginRouter(InternalOriginRouterOptions{
		Channel:    "cron",
		ExternalID: "scheduler",
		Principals: principals,
		Bindings:   bindings,
		Outbox:     manager,
		Now: func() time.Time {
			return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
		},
	})
	if err != nil {
		t.Fatalf("NewInternalOriginRouter: %v", err)
	}
	return router, store, principals, bindings
}

func internalTestResult() InternalResult {
	return InternalResult{
		JobID:       "job_1",
		RunID:       "run_1",
		CompletedAt: time.Date(2026, 12, 2, 12, 0, 0, 500_000_000, time.UTC),
		Text:        "daily report",
		Delivery:    DeliveryTarget{Channel: "telegram", Peer: "42", Thread: "7"},
	}
}

func TestInternalOriginEnqueuesJobEvent(t *testing.T) {
	t.Parallel()
	router, store, principals, _ := newInternalOriginTestRouter(t)

	envelope, outboxID, err := router.EnqueueResult(context.Background(), internalTestResult())
	if err != nil {
		t.Fatalf("EnqueueResult: %v", err)
	}
	if !strings.HasPrefix(outboxID, "gwo_") {
		t.Fatalf("outbox id = %q", outboxID)
	}
	if principals.calls != 1 {
		t.Fatalf("principal calls = %d", principals.calls)
	}
	if principals.claims.AuthKind != AuthInternal || principals.claims.Channel != "cron" ||
		principals.claims.ExternalID != "scheduler" {
		t.Fatalf("claims = %+v", principals.claims)
	}
	if principals.origin.ChannelKind != ChannelInternal || principals.origin.Peer != "job_1" ||
		principals.origin.PlatformMessageID != "run_1" {
		t.Fatalf("origin = %+v", principals.origin)
	}
	if !principals.origin.ReceivedAt.Equal(time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("received_at = %v, want truncated UTC second", principals.origin.ReceivedAt)
	}
	if envelope.Direction != DirectionOutbound || envelope.Kind != KindJobEvent {
		t.Fatalf("direction/kind = %s/%s", envelope.Direction, envelope.Kind)
	}
	if envelope.Principal.Kind != PrincipalSystem || envelope.Principal.Trust != TrustService {
		t.Fatalf("principal = %+v", envelope.Principal)
	}
	if len(envelope.Principal.Scopes) != 0 {
		t.Fatalf("system principal scopes = %v", envelope.Principal.Scopes)
	}
	if envelope.Target.BindingID != "gwb_0123456789abcdef0123456789abcdef" ||
		envelope.Target.SessionKey != "cron:job_1" ||
		envelope.Target.AgentProfile != "default" {
		t.Fatalf("target = %+v", envelope.Target)
	}
	if envelope.Target.Delivery != internalTestResult().Delivery {
		t.Fatalf("delivery = %+v", envelope.Target.Delivery)
	}
	if envelope.Content.Text != "daily report" {
		t.Fatalf("text = %q", envelope.Content.Text)
	}
	if envelope.Capabilities.MaxTextLength != internalMaxTextBytes {
		t.Fatalf("capabilities = %+v", envelope.Capabilities)
	}
	if envelope.IdempotencyKey != "cron:job_1:run_1:delivery" {
		t.Fatalf("idempotency key = %q", envelope.IdempotencyKey)
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	row := store.rows[outboxID]
	if row.Channel != "telegram" || row.PeerID != "42" || row.ThreadID != "7" {
		t.Fatalf("outbox target = %+v", row)
	}
	if row.BindingID != envelope.Target.BindingID || row.SessionKey != "cron:job_1" {
		t.Fatalf("outbox binding = %+v", row)
	}
	if row.IdempotencyKey != "cron:job_1:run_1:delivery" {
		t.Fatalf("outbox idempotency key = %q", row.IdempotencyKey)
	}
}

func TestInternalOriginDuplicateEnqueueReturnsCanonicalRow(t *testing.T) {
	t.Parallel()
	router, store, _, _ := newInternalOriginTestRouter(t)

	_, first, err := router.EnqueueResult(context.Background(), internalTestResult())
	if err != nil {
		t.Fatalf("first EnqueueResult: %v", err)
	}
	_, second, err := router.EnqueueResult(context.Background(), internalTestResult())
	if err != nil {
		t.Fatalf("second EnqueueResult: %v", err)
	}
	if first != second {
		t.Fatalf("outbox ids differ: %q vs %q", first, second)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.rows) != 1 {
		t.Fatalf("outbox rows = %d, want 1", len(store.rows))
	}
}

func TestInternalOriginUsesCallerIdempotencyKey(t *testing.T) {
	t.Parallel()
	router, _, _, _ := newInternalOriginTestRouter(t)

	result := internalTestResult()
	result.IdempotencyKey = "cron:recovery:job_1:run_1"
	envelope, _, err := router.EnqueueResult(context.Background(), result)
	if err != nil {
		t.Fatalf("EnqueueResult: %v", err)
	}
	if envelope.IdempotencyKey != "cron:recovery:job_1:run_1" {
		t.Fatalf("idempotency key = %q", envelope.IdempotencyKey)
	}
}

func TestInternalOriginRequiresSystemPrincipal(t *testing.T) {
	t.Parallel()
	router, store, principals, _ := newInternalOriginTestRouter(t)
	principal := testPrincipal()
	principal.Channel = "cron"
	principals.principal = principal

	_, _, err := router.EnqueueResult(context.Background(), internalTestResult())
	if CodeOf(err) != ErrorCodeUnauthorized {
		t.Fatalf("EnqueueResult error = %v, want unauthorized", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.rows) != 0 {
		t.Fatalf("outbox rows = %d, want 0", len(store.rows))
	}
}

func TestInternalOriginRejectsUnusableBinding(t *testing.T) {
	t.Parallel()
	router, store, _, bindings := newInternalOriginTestRouter(t)
	bindings.binding = systemBinding("gwp_ffffffffffffffffffffffffffffffff")

	_, _, err := router.EnqueueResult(context.Background(), internalTestResult())
	if CodeOf(err) != ErrorCodeUnauthorized {
		t.Fatalf("EnqueueResult error = %v, want unauthorized", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.rows) != 0 {
		t.Fatalf("outbox rows = %d, want 0", len(store.rows))
	}
}

func TestInternalOriginRejectsInvalidResults(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(*InternalResult)
	}{
		{"empty job", func(r *InternalResult) { r.JobID = "" }},
		{"empty run", func(r *InternalResult) { r.RunID = "" }},
		{"job with control character", func(r *InternalResult) { r.JobID = "job\x01id" }},
		{"bad channel", func(r *InternalResult) { r.Delivery.Channel = "Telegram" }},
		{"empty peer", func(r *InternalResult) { r.Delivery.Peer = "" }},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			router, store, _, _ := newInternalOriginTestRouter(t)
			result := internalTestResult()
			test.mutate(&result)
			if _, _, err := router.EnqueueResult(context.Background(), result); err == nil {
				t.Fatal("EnqueueResult succeeded, want error")
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			if len(store.rows) != 0 {
				t.Fatalf("outbox rows = %d, want 0", len(store.rows))
			}
		})
	}
}

func TestInternalOriginSanitizesText(t *testing.T) {
	t.Parallel()
	router, _, _, _ := newInternalOriginTestRouter(t)

	result := internalTestResult()
	result.Text = "a\x00b\x01c\x7fd\tkeep\n" + string([]byte{0xff}) + "e"
	envelope, _, err := router.EnqueueResult(context.Background(), result)
	if err != nil {
		t.Fatalf("EnqueueResult: %v", err)
	}
	text := envelope.Content.Text
	if !utf8.ValidString(text) {
		t.Fatalf("text is not valid UTF-8: %q", text)
	}
	if text != "abcd\tkeep\n�e" {
		t.Fatalf("text = %q", text)
	}
}

func TestInternalOriginTruncatesText(t *testing.T) {
	t.Parallel()
	router, _, _, _ := newInternalOriginTestRouter(t)

	result := internalTestResult()
	result.Text = strings.Repeat("é", internalMaxTextBytes)
	envelope, _, err := router.EnqueueResult(context.Background(), result)
	if err != nil {
		t.Fatalf("EnqueueResult: %v", err)
	}
	text := envelope.Content.Text
	if len(text) > internalMaxTextBytes {
		t.Fatalf("text bytes = %d, want <= %d", len(text), internalMaxTextBytes)
	}
	if !strings.HasSuffix(text, internalTextTruncatedMarker) {
		t.Fatalf("text does not end with the truncation marker")
	}
	if !utf8.ValidString(text) {
		t.Fatalf("truncated text is not valid UTF-8")
	}
}

func TestNewInternalOriginRouterValidation(t *testing.T) {
	t.Parallel()
	principals := &recordingPrincipalResolver{principal: systemPrincipal()}
	bindings := &recordingBindingResolver{}
	manager, err := NewOutboxManager(OutboxManagerOptions{Store: newFakeOutboxStore()})
	if err != nil {
		t.Fatalf("NewOutboxManager: %v", err)
	}
	base := InternalOriginRouterOptions{
		Channel:    "cron",
		ExternalID: "scheduler",
		Principals: principals,
		Bindings:   bindings,
		Outbox:     manager,
	}
	tests := []struct {
		name   string
		mutate func(*InternalOriginRouterOptions)
	}{
		{"missing channel", func(o *InternalOriginRouterOptions) { o.Channel = "" }},
		{"bad channel", func(o *InternalOriginRouterOptions) { o.Channel = "Cron" }},
		{"missing external id", func(o *InternalOriginRouterOptions) { o.ExternalID = "" }},
		{"missing principals", func(o *InternalOriginRouterOptions) { o.Principals = nil }},
		{"missing bindings", func(o *InternalOriginRouterOptions) { o.Bindings = nil }},
		{"missing outbox", func(o *InternalOriginRouterOptions) { o.Outbox = nil }},
		{"bad agent profile", func(o *InternalOriginRouterOptions) { o.AgentProfile = "bad\x00profile" }},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			options := base
			test.mutate(&options)
			if _, err := NewInternalOriginRouter(options); err == nil {
				t.Fatal("NewInternalOriginRouter succeeded, want error")
			}
		})
	}
	if _, err := NewInternalOriginRouter(base); err != nil {
		t.Fatalf("valid options: %v", err)
	}
}
