package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/gateway/platform/webhook"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

// fakeControlPlaneAdapter is a scripted external platform used to drive the
// v1.1 control plane without network I/O. Inbound events are injected by the
// test; outbound messages are recorded for assertions.
type fakeControlPlaneAdapter struct {
	name string
	caps gateway.Capabilities

	mu       sync.Mutex
	sink     gateway.InboundSink
	outbound []gateway.OutboundMessage
	sendErr  error
	sent     chan struct{}
}

func newFakeControlPlaneAdapter(name string) *fakeControlPlaneAdapter {
	return &fakeControlPlaneAdapter{
		name: name,
		caps: gateway.Capabilities{
			MaxTextLength:  4000,
			Markdown:       false,
			Media:          true,
			Threads:        true,
			Approval:       true,
			Commands:       true,
			IdempotentSend: true,
		},
		sent: make(chan struct{}, 32),
	}
}

func (a *fakeControlPlaneAdapter) Name() string { return a.name }

func (a *fakeControlPlaneAdapter) Start(_ context.Context, sink gateway.InboundSink) error {
	a.mu.Lock()
	a.sink = sink
	a.mu.Unlock()
	return nil
}

func (a *fakeControlPlaneAdapter) Stop(context.Context) error { return nil }

func (a *fakeControlPlaneAdapter) Capabilities() gateway.Capabilities { return a.caps }

func (a *fakeControlPlaneAdapter) Send(_ context.Context, message gateway.OutboundMessage) (gateway.Receipt, error) {
	a.mu.Lock()
	if a.sendErr != nil {
		err := a.sendErr
		a.mu.Unlock()
		return gateway.Receipt{}, err
	}
	a.outbound = append(a.outbound, message)
	a.mu.Unlock()
	select {
	case a.sent <- struct{}{}:
	default:
	}
	return gateway.Receipt{MessageIDs: []string{"out-" + message.ChatID}}, nil
}

func (a *fakeControlPlaneAdapter) deliver(t *testing.T, event gateway.MessageEvent) {
	t.Helper()
	a.mu.Lock()
	sink := a.sink
	a.mu.Unlock()
	if sink == nil {
		t.Fatal("adapter was not started")
	}
	if resultSink, ok := sink.(gateway.InboundResultSink); ok {
		if err := resultSink.DeliverResult(context.Background(), event); err != nil {
			t.Fatalf("inbound delivery failed: %v", err)
		}
		return
	}
	sink.Deliver(context.Background(), event)
}

func (a *fakeControlPlaneAdapter) outboundMessages() []gateway.OutboundMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]gateway.OutboundMessage(nil), a.outbound...)
}

func waitForOutbound(t *testing.T, adapter *fakeControlPlaneAdapter, count int,
	timeout time.Duration,
) []gateway.OutboundMessage {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		messages := adapter.outboundMessages()
		if len(messages) >= count {
			return messages
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("adapter %q delivered %d outbound message(s), want at least %d",
		adapter.name, len(adapter.outboundMessages()), count)
	return nil
}

// TestControlPlaneInboundToOutbox covers the M5-12 external path end to end:
// authenticated channel event -> inbox Envelope -> command service -> runtime
// turn -> durable outbox -> channel send.
func waitForOutboxSent(t *testing.T, store *sqlite.Store, want int, timeout time.Duration) model.GatewayQueueStats {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(timeout)
	var last model.GatewayQueueStats
	for time.Now().Before(deadline) {
		stats, err := store.GatewayOutboxStats(ctx)
		if err != nil {
			t.Fatalf("GatewayOutboxStats() error = %v", err)
		}
		last = stats
		if stats.Counts[model.GatewayOutboxSent] >= int64(want) {
			return stats
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("outbox counts = %#v, want at least %d sent", last.Counts, want)
	return last
}

func TestControlPlaneInboundToOutbox(t *testing.T) {
	home := t.TempDir()
	fakeModel := newFakeChatServer(t)
	writeControlPlaneConfig(t, home, fakeModel.URL)

	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	adapter := newFakeControlPlaneAdapter("telegram")
	spec := &externalChannelSpec{
		platform:   gateway.PlatformTelegram,
		channel:    "telegram",
		adapter:    adapter,
		authorizer: gateway.NewAuthorizer(gateway.AuthOptions{Platform: "telegram", AllowAllUsers: true}, nil),
		authKind:   gateway.AuthAllowlist,
		logger:     runtime.Logger(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cp, err := newGatewayControlPlane(ctx, runtime, plane, []*externalChannelSpec{spec})
	if err != nil {
		t.Fatalf("newGatewayControlPlane() error = %v", err)
	}
	defer func() { _ = cp.stop() }()
	outbox, err := startOutbox(ctx, runtime, cp)
	if err != nil {
		t.Fatalf("startOutbox() error = %v", err)
	}
	defer func() { _ = stopOutbox(outbox) }()

	event := gateway.MessageEvent{
		Platform:   gateway.PlatformTelegram,
		ChatType:   gateway.ChatPrivate,
		ChatID:     "chat-1",
		UserID:     "user-1",
		UserName:   "Ada",
		MessageID:  "msg-1",
		Text:       "hello from telegram",
		ReceivedAt: time.Now().UTC(),
	}
	adapter.deliver(t, event)
	messages := waitForOutbound(t, adapter, 1, 10*time.Second)
	if got := messages[0].Text; got != "reply-1" {
		t.Errorf("outbound text = %q, want %q", got, "reply-1")
	}
	if messages[0].ChatID != "chat-1" || messages[0].ThreadID != "" {
		t.Errorf("outbound route = %q/%q, want chat-1/\"\"", messages[0].ChatID, messages[0].ThreadID)
	}
	if messages[0].ReplyTo != "" {
		t.Errorf("assistant reply ReplyTo = %q, want empty", messages[0].ReplyTo)
	}
	if stats := plane.limiter.Stats(); stats.Allowed != 1 {
		t.Errorf("rate limiter allowed = %d after one message, want 1", stats.Allowed)
	}

	// The principal and isolated binding are durable; the session key is the
	// canonical gateway route key.
	principal, err := runtime.store.GatewayPrincipalByChannelExternalID(ctx,
		"telegram", "user-1")
	if err != nil {
		t.Fatalf("principal was not persisted: %v", err)
	}
	if principal.Kind != string(gateway.PrincipalExternalUser) ||
		principal.Trust != string(gateway.TrustAllowlisted) {
		t.Errorf("principal = %#v, want external_user/allowlisted", principal)
	}
	binding, err := runtime.store.GatewayBindingByRoute(ctx, "telegram", "", "chat-1", "")
	if err != nil {
		t.Fatalf("binding was not persisted: %v", err)
	}
	key, err := gateway.RouteSessionKey(gateway.Origin{
		Channel: "telegram", ChannelKind: gateway.ChannelExternal, Peer: "chat-1",
		ReceivedAt: time.Now().UTC(), PlatformMessageID: "msg-1",
	}, gateway.ChatPrivate)
	if err != nil {
		t.Fatalf("RouteSessionKey() error = %v", err)
	}
	if binding.SessionKey != key {
		t.Errorf("binding session key = %q, want %q", binding.SessionKey, key)
	}
	if binding.PrincipalID != principal.ID {
		t.Errorf("binding principal = %q, want %q", binding.PrincipalID, principal.ID)
	}
	if binding.Mode != string(gateway.BindingIsolated) {
		t.Errorf("binding mode = %q, want isolated", binding.Mode)
	}

	inboxStats, err := runtime.store.GatewayInboxStats(ctx)
	if err != nil {
		t.Fatalf("GatewayInboxStats() error = %v", err)
	}
	if inboxStats.Counts[model.GatewayInboxCompleted] != 1 {
		t.Errorf("inbox counts = %#v, want one completed", inboxStats.Counts)
	}
	waitForOutboxSent(t, runtime.store, 1, 5*time.Second)

	// A duplicate platform event must not add an inbox row or a second reply.
	adapter.deliver(t, event)
	time.Sleep(200 * time.Millisecond)
	if got := len(adapter.outboundMessages()); got != 1 {
		t.Errorf("duplicate delivery produced %d outbound messages, want 1", got)
	}
	inboxStats, err = runtime.store.GatewayInboxStats(ctx)
	if err != nil {
		t.Fatalf("GatewayInboxStats() after duplicate error = %v", err)
	}
	if total := inboxStats.Counts[model.GatewayInboxCompleted]; total != 1 {
		t.Errorf("completed inbox count after duplicate = %d, want 1", total)
	}

	// Slash commands share the same admission and outbox path. A known command
	// is handled without a model call.
	before := len(fakeModel.captured())
	adapter.deliver(t, gateway.MessageEvent{
		Platform:   gateway.PlatformTelegram,
		ChatType:   gateway.ChatPrivate,
		ChatID:     "chat-1",
		UserID:     "user-1",
		MessageID:  "msg-2",
		Text:       "/status",
		ReceivedAt: time.Now().UTC(),
	})
	messages = waitForOutbound(t, adapter, 2, 10*time.Second)
	if !strings.Contains(messages[1].Text, "session: ") {
		t.Errorf("/status reply = %q, want session prefix", messages[1].Text)
	}
	if messages[1].ReplyTo != "msg-2" {
		t.Errorf("/status ReplyTo = %q, want msg-2", messages[1].ReplyTo)
	}
	if after := len(fakeModel.captured()); after != before {
		t.Errorf("model calls after /status = %d, want %d", after, before)
	}
	// Commands bypass the message budget; only the first plain message counted.
	if stats := plane.limiter.Stats(); stats.Allowed != 1 {
		t.Errorf("rate limiter allowed = %d after /status, want 1", stats.Allowed)
	}

	// An unknown slash command is rejected before the model.
	adapter.deliver(t, gateway.MessageEvent{
		Platform:   gateway.PlatformTelegram,
		ChatType:   gateway.ChatPrivate,
		ChatID:     "chat-1",
		UserID:     "user-1",
		MessageID:  "msg-3",
		Text:       "/does-not-exist",
		ReceivedAt: time.Now().UTC(),
	})
	messages = waitForOutbound(t, adapter, 3, 10*time.Second)
	if !strings.Contains(strings.ToLower(messages[2].Text), "unknown") {
		t.Errorf("/does-not-exist reply = %q, want unknown command text", messages[2].Text)
	}
	if after := len(fakeModel.captured()); after != before {
		t.Errorf("model calls after unknown command = %d, want %d", after, before)
	}
	if stats := plane.limiter.Stats(); stats.Allowed != 1 {
		t.Errorf("rate limiter allowed = %d after unknown command, want 1", stats.Allowed)
	}
}

// TestControlPlaneDeniedUserCreatesNoState verifies the gateway default-deny
// boundary: an unauthorized user never mints a principal, binding or inbox row.
func TestControlPlaneDeniedUserCreatesNoState(t *testing.T) {
	home := t.TempDir()
	fakeModel := newFakeChatServer(t)
	writeControlPlaneConfig(t, home, fakeModel.URL)

	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	adapter := newFakeControlPlaneAdapter("telegram")
	spec := &externalChannelSpec{
		platform:   gateway.PlatformTelegram,
		channel:    "telegram",
		adapter:    adapter,
		authorizer: gateway.NewAuthorizer(gateway.AuthOptions{Platform: "telegram"}, nil),
		authKind:   gateway.AuthAllowlist,
		logger:     runtime.Logger(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cp, err := newGatewayControlPlane(ctx, runtime, plane, []*externalChannelSpec{spec})
	if err != nil {
		t.Fatalf("newGatewayControlPlane() error = %v", err)
	}
	defer func() { _ = cp.stop() }()

	adapter.deliver(t, gateway.MessageEvent{
		Platform:   gateway.PlatformTelegram,
		ChatType:   gateway.ChatPrivate,
		ChatID:     "chat-denied",
		UserID:     "intruder",
		MessageID:  "denied-1",
		Text:       "hello?",
		ReceivedAt: time.Now().UTC(),
	})
	time.Sleep(200 * time.Millisecond)

	if _, err := runtime.store.GatewayPrincipalByChannelExternalID(ctx,
		"telegram", "intruder"); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("denied user principal lookup error = %v, want not_found", err)
	}
	if _, err := runtime.store.GatewayBindingByRoute(ctx,
		"telegram", "", "chat-denied", ""); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("denied user binding lookup error = %v, want not_found", err)
	}
	stats, err := runtime.store.GatewayInboxStats(ctx)
	if err != nil {
		t.Fatalf("GatewayInboxStats() error = %v", err)
	}
	if stats.Depth != 0 {
		t.Errorf("inbox depth after denied event = %d, want 0", stats.Depth)
	}
	if got := len(adapter.outboundMessages()); got != 0 {
		t.Errorf("denied user produced %d outbound message(s), want 0", got)
	}
	if modelCalls := len(fakeModel.captured()); modelCalls != 0 {
		t.Errorf("denied user produced %d model call(s), want 0", modelCalls)
	}
}

// TestControlPlaneStopIsIdempotent guards the serve defer/explicit shutdown
// pair: both paths call stop, and the second call must not fail.
func TestControlPlaneStopIsIdempotent(t *testing.T) {
	home := t.TempDir()
	fakeModel := newFakeChatServer(t)
	writeControlPlaneConfig(t, home, fakeModel.URL)
	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	adapter := newFakeControlPlaneAdapter("telegram")
	spec := &externalChannelSpec{
		platform:   gateway.PlatformTelegram,
		channel:    "telegram",
		adapter:    adapter,
		authorizer: gateway.NewAuthorizer(gateway.AuthOptions{Platform: "telegram", AllowAllUsers: true}, nil),
		authKind:   gateway.AuthAllowlist,
		logger:     runtime.Logger(),
	}
	cp, err := newGatewayControlPlane(context.Background(), runtime, plane,
		[]*externalChannelSpec{spec})
	if err != nil {
		t.Fatalf("newGatewayControlPlane() error = %v", err)
	}
	if err := cp.stop(); err != nil {
		t.Fatalf("first stop() error = %v", err)
	}
	if err := cp.stop(); err != nil {
		t.Fatalf("second stop() error = %v", err)
	}
}

// TestControlPlaneHealthAggregatesChannels verifies that /healthz reports the
// durable control plane's channel status instead of a static "running" line.
func TestControlPlaneHealthAggregatesChannels(t *testing.T) {
	home := t.TempDir()
	fakeModel := newFakeChatServer(t)
	writeControlPlaneConfig(t, home, fakeModel.URL)
	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	adapter := newFakeControlPlaneAdapter("telegram")
	spec := &externalChannelSpec{
		platform:   gateway.PlatformTelegram,
		channel:    "telegram",
		adapter:    adapter,
		authorizer: gateway.NewAuthorizer(gateway.AuthOptions{Platform: "telegram", AllowAllUsers: true}, nil),
		authKind:   gateway.AuthAllowlist,
		logger:     runtime.Logger(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cp, err := newGatewayControlPlane(ctx, runtime, plane, []*externalChannelSpec{spec})
	if err != nil {
		t.Fatalf("newGatewayControlPlane() error = %v", err)
	}
	reporter := healthReporter{
		runtime:          runtime,
		controlPlane:     true,
		controlPlaneLive: cp,
		limiter:          plane.limiter,
	}
	gatewayCheck := func() (string, string) {
		t.Helper()
		report := reporter.Health(context.Background())
		for _, check := range report.Checks {
			if check.Name == "gateway" {
				return check.Status, check.Detail
			}
		}
		t.Fatal("gateway health check missing")
		return "", ""
	}
	status, detail := gatewayCheck()
	if status != "ok" || !strings.Contains(detail, "telegram=healthy") {
		t.Errorf("running gateway check = %q/%q, want ok with telegram=healthy", status, detail)
	}

	if err := cp.stop(); err != nil {
		t.Fatalf("stop() error = %v", err)
	}
	status, detail = gatewayCheck()
	if status != "error" || !strings.Contains(detail, "telegram=unavailable") {
		t.Errorf("stopped gateway check = %q/%q, want error with telegram=unavailable", status, detail)
	}
}

func writeControlPlaneRollbackConfig(t *testing.T, home, baseURL string, enabled bool) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
gateway:
  control_plane:
    enabled: %t
`, baseURL, enabled)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

// TestControlPlaneRollbackPreservesPersistedState is the v1.0 <-> v1.1 drill:
// run one external turn through the durable control plane, back the profile up,
// flip gateway.control_plane.enabled off, and verify that history, principals,
// bindings, and unprocessed queue rows all survive. Re-enabling the flag must
// find the same rows untouched.
func TestControlPlaneRollbackPreservesPersistedState(t *testing.T) {
	home := t.TempDir()
	fakeModel := newFakeChatServer(t)
	writeControlPlaneRollbackConfig(t, home, fakeModel.URL, true)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Phase 1: v1.1 control plane handles one message end to end.
	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	adapter := newFakeControlPlaneAdapter("telegram")
	spec := &externalChannelSpec{
		platform:   gateway.PlatformTelegram,
		channel:    "telegram",
		adapter:    adapter,
		authorizer: gateway.NewAuthorizer(gateway.AuthOptions{Platform: "telegram", AllowAllUsers: true}, nil),
		authKind:   gateway.AuthAllowlist,
		logger:     runtime.Logger(),
	}
	cp, err := newGatewayControlPlane(ctx, runtime, plane, []*externalChannelSpec{spec})
	if err != nil {
		t.Fatalf("newGatewayControlPlane() error = %v", err)
	}
	outbox, err := startOutbox(ctx, runtime, cp)
	if err != nil {
		t.Fatalf("startOutbox() error = %v", err)
	}
	receivedAt := time.Now().UTC()
	event := gateway.MessageEvent{
		Platform:   gateway.PlatformTelegram,
		ChatType:   gateway.ChatPrivate,
		ChatID:     "chat-rollback",
		UserID:     "user-rollback",
		UserName:   "Ada",
		MessageID:  "msg-rollback",
		Text:       "hello before rollback",
		ReceivedAt: receivedAt,
	}
	adapter.deliver(t, event)
	waitForOutbound(t, adapter, 1, 10*time.Second)

	inboundOrigin := gateway.Origin{
		Channel:           "telegram",
		ChannelKind:       gateway.ChannelExternal,
		Peer:              event.ChatID,
		PlatformMessageID: event.MessageID,
		ReceivedAt:        receivedAt,
	}
	inboxKey := gateway.DeriveIdempotencyKey(inboundOrigin)
	inboxRow, err := runtime.store.GatewayInboxByIdempotencyKey(ctx, inboxKey)
	if err != nil {
		t.Fatalf("inbox row lookup: %v", err)
	}
	if inboxRow.Status != model.GatewayInboxCompleted {
		t.Fatalf("inbox status = %q, want completed", inboxRow.Status)
	}
	binding, err := runtime.store.GatewayBindingByRoute(ctx, "telegram", "", event.ChatID, "")
	if err != nil {
		t.Fatalf("binding lookup: %v", err)
	}
	principal, err := runtime.store.GatewayPrincipalByChannelExternalID(ctx,
		"telegram", event.UserID)
	if err != nil {
		t.Fatalf("principal lookup: %v", err)
	}
	canonical, err := runtime.store.Binding(ctx, binding.SessionKey)
	if err != nil {
		t.Fatalf("canonical binding lookup: %v", err)
	}
	messages, err := runtime.store.Messages(ctx, canonical.ActiveSessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != 2 || messages[0].Text() != event.Text || messages[1].Text() != "reply-1" {
		t.Fatalf("session history = %#v, want the completed turn", messages)
	}

	// Persist one unprocessed row per queue so the rollback drill covers more
	// than terminal history. The store only requires bounded, valid JSON here.
	now := time.Now().UTC()
	pendingInbox := model.GatewayInbox{
		ID:             "gwi_" + strings.Repeat("a", 32),
		EventID:        "gwe_" + strings.Repeat("b", 32),
		IdempotencyKey: "rollback:inbox:pending",
		Direction:      model.GatewayDirectionInbound,
		Kind:           model.GatewayKindMessage,
		Channel:        "telegram",
		PrincipalID:    principal.ID,
		BindingID:      binding.ID,
		SessionKey:     binding.SessionKey,
		Envelope:       []byte(`{"test":"pending"}`),
		Status:         model.GatewayInboxReceived,
		Priority:       50,
		MaxAttempts:    3,
		ReceivedAt:     now,
		UpdatedAt:      now,
	}
	if _, _, err := runtime.store.CreateGatewayInbox(ctx, pendingInbox, 0); err != nil {
		t.Fatalf("seed pending inbox: %v", err)
	}
	pendingOutbox := model.GatewayOutbox{
		ID:             "gwo_" + strings.Repeat("c", 32),
		EventID:        "gwe_" + strings.Repeat("d", 32),
		IdempotencyKey: "rollback:outbox:pending",
		Channel:        "telegram",
		PeerID:         event.ChatID,
		BindingID:      binding.ID,
		SessionKey:     binding.SessionKey,
		Payload:        []byte(`{"test":"pending"}`),
		Status:         model.GatewayOutboxPending,
		Priority:       50,
		MaxAttempts:    3,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if _, _, err := runtime.store.CreateGatewayOutbox(ctx, pendingOutbox, 0); err != nil {
		t.Fatalf("seed pending outbox: %v", err)
	}

	if err := stopOutbox(outbox); err != nil {
		t.Fatalf("stopOutbox() error = %v", err)
	}
	if err := cp.stop(); err != nil {
		t.Fatalf("control plane stop() error = %v", err)
	}
	if err := runtime.Close(); err != nil {
		t.Fatalf("runtime Close() error = %v", err)
	}

	// Offline backup while the flag is still on: the snapshot must carry the
	// v5 schema and the queue rows.
	backupPath := filepath.Join(t.TempDir(), "v11-profile.tar.gz")
	backup, err := BackupCLI(ctx, BackupOptions{
		Home:    home,
		Version: "v1.1-rollback-drill",
		Out:     backupPath,
	})
	if err != nil {
		t.Fatalf("BackupCLI() error = %v", err)
	}
	latest, err := sqlite.LatestSchemaVersion()
	if err != nil {
		t.Fatalf("LatestSchemaVersion() error = %v", err)
	}
	if backup.SchemaVersion != latest {
		t.Errorf("backup schema = %d, want %d", backup.SchemaVersion, latest)
	}
	if info, err := os.Stat(backupPath); err != nil {
		t.Fatalf("stat backup: %v", err)
	} else if info.Mode().Perm() != 0o600 {
		t.Errorf("backup mode = %o, want 600", info.Mode().Perm())
	}

	// Phase 2: roll back to the v1.0 flag. Nothing persisted may disappear.
	writeControlPlaneRollbackConfig(t, home, fakeModel.URL, false)
	legacy := openTestRuntime(t, home)
	if _, err := legacy.store.GatewayPrincipalByChannelExternalID(ctx,
		"telegram", event.UserID); err != nil {
		t.Fatalf("principal after rollback: %v", err)
	}
	rolledBack, err := legacy.store.GatewayBindingByRoute(ctx, "telegram", "", event.ChatID, "")
	if err != nil || rolledBack.ID != binding.ID {
		t.Fatalf("binding after rollback = %#v, %v", rolledBack, err)
	}
	if _, err := legacy.store.Binding(ctx, binding.SessionKey); err != nil {
		t.Fatalf("canonical binding after rollback: %v", err)
	}
	history, err := legacy.store.Messages(ctx, canonical.ActiveSessionID)
	if err != nil || len(history) != 2 || history[1].Text() != "reply-1" {
		t.Fatalf("history after rollback = %#v, %v", history, err)
	}
	if row, err := legacy.store.GatewayInboxByIdempotencyKey(ctx,
		pendingInbox.IdempotencyKey); err != nil || row.ID != pendingInbox.ID {
		t.Fatalf("pending inbox after rollback = %#v, %v", row, err)
	}
	if row, err := legacy.store.GatewayOutboxByIdempotencyKey(ctx,
		pendingOutbox.IdempotencyKey); err != nil || row.ID != pendingOutbox.ID {
		t.Fatalf("pending outbox after rollback = %#v, %v", row, err)
	}
	inboxStats, err := legacy.store.GatewayInboxStats(ctx)
	if err != nil {
		t.Fatalf("GatewayInboxStats() error = %v", err)
	}
	if inboxStats.Counts[model.GatewayInboxReceived] != 1 ||
		inboxStats.Counts[model.GatewayInboxCompleted] != 1 {
		t.Errorf("inbox counts after rollback = %#v", inboxStats.Counts)
	}
	outboxStats, err := legacy.store.GatewayOutboxStats(ctx)
	if err != nil {
		t.Fatalf("GatewayOutboxStats() error = %v", err)
	}
	if outboxStats.Counts[model.GatewayOutboxPending] != 1 ||
		outboxStats.Counts[model.GatewayOutboxSent] != 1 {
		t.Errorf("outbox counts after rollback = %#v", outboxStats.Counts)
	}
	report := healthReporter{runtime: legacy, controlPlane: false}.Health(ctx)
	for _, check := range report.Checks {
		if check.Name == "gateway_inbox" && check.Status != "disabled" {
			t.Errorf("inbox health after rollback = %#v, want disabled", check)
		}
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("legacy runtime Close() error = %v", err)
	}

	// Phase 3: re-enable and confirm the same rows are still canonical.
	writeControlPlaneRollbackConfig(t, home, fakeModel.URL, true)
	reenabled := openTestRuntime(t, home)
	if row, err := reenabled.store.GatewayInboxByIdempotencyKey(ctx,
		inboxKey); err != nil || row.Status != model.GatewayInboxCompleted {
		t.Fatalf("completed inbox after re-enable = %#v, %v", row, err)
	}
	if row, err := reenabled.store.GatewayOutboxByIdempotencyKey(ctx,
		pendingOutbox.IdempotencyKey); err != nil || row.Status != model.GatewayOutboxPending {
		t.Fatalf("pending outbox after re-enable = %#v, %v", row, err)
	}
}

func writeControlPlaneApprovalConfig(t *testing.T, home, baseURL, workspace string) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
agent:
  workspace: %q
approvals:
  mode: manual
  timeout_seconds: 60
gateway:
  control_plane:
    enabled: true
`, baseURL, workspace)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

// TestControlPlaneApprovalProjection proves that an external approval flows
// through the durable path (request -> outbox -> /approve -> broker) and that
// both lifecycle events land in gateway_events without the command text.
func TestControlPlaneApprovalProjection(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	notes := filepath.Join(workspace, "notes.txt")
	if err := os.WriteFile(notes, []byte("private notes"), 0o644); err != nil {
		t.Fatalf("write notes: %v", err)
	}

	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		index := requests
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if index == 1 {
			fmt.Fprint(w, `{
				"choices": [{"index": 0, "message": {
					"role": "assistant",
					"tool_calls": [{"id": "call-chmod", "type": "function",
						"function": {"name": "terminal", "arguments": "{\"command\":\"chmod 600 notes.txt\"}"}}]
				}, "finish_reason": "tool_calls"}]
			}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"approved and done"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	writeControlPlaneApprovalConfig(t, home, server.URL, workspace)

	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}
	adapter := newFakeControlPlaneAdapter("telegram")
	spec := &externalChannelSpec{
		platform:   gateway.PlatformTelegram,
		channel:    "telegram",
		adapter:    adapter,
		authorizer: gateway.NewAuthorizer(gateway.AuthOptions{Platform: "telegram", AllowAllUsers: true}, nil),
		authKind:   gateway.AuthAllowlist,
		logger:     runtime.Logger(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cp, err := newGatewayControlPlane(ctx, runtime, plane, []*externalChannelSpec{spec})
	if err != nil {
		t.Fatalf("newGatewayControlPlane() error = %v", err)
	}
	defer func() { _ = cp.stop() }()
	outbox, err := startOutbox(ctx, runtime, cp)
	if err != nil {
		t.Fatalf("startOutbox() error = %v", err)
	}
	defer func() { _ = stopOutbox(outbox) }()

	adapter.deliver(t, gateway.MessageEvent{
		Platform:   gateway.PlatformTelegram,
		ChatType:   gateway.ChatPrivate,
		ChatID:     "chat-approval",
		UserID:     "user-approval",
		MessageID:  "msg-approval-1",
		Text:       "make the notes private",
		ReceivedAt: time.Now().UTC(),
	})

	messages := waitForOutbound(t, adapter, 1, 10*time.Second)
	approvalText := messages[0].Text
	if !strings.Contains(approvalText, "Approval required for terminal") {
		t.Fatalf("first outbound = %q, want an approval request", approvalText)
	}
	var approvalID string
	fields := strings.Fields(approvalText)
	for i, field := range fields {
		if field == "/approve" && i+1 < len(fields) {
			approvalID = fields[i+1]
			break
		}
	}
	if approvalID == "" {
		t.Fatalf("approval request %q has no approval id", approvalText)
	}

	events := waitForGatewayEvents(t, runtime, 10*time.Second, func(events []model.GatewayEvent) bool {
		for _, event := range events {
			if event.Type == "gateway.approval.requested" {
				return true
			}
		}
		return false
	})
	var requested, resolved model.GatewayEvent
	for _, event := range events {
		switch event.Type {
		case "gateway.approval.requested":
			requested = event
		case "gateway.approval.resolved":
			resolved = event
		}
	}
	if requested.Summary != approvalID+" terminal" {
		t.Errorf("requested projection summary = %q, want %q", requested.Summary, approvalID+" terminal")
	}
	if requested.Channel != "telegram" || requested.SessionKey == "" || requested.PrincipalID == "" {
		t.Errorf("requested projection = %#v, want channel/session/principal", requested)
	}
	if strings.Contains(requested.Summary, "chmod") {
		t.Errorf("requested projection leaked the command: %q", requested.Summary)
	}
	if resolved.Type != "" {
		t.Fatalf("approval resolved projection appeared before /approve: %#v", resolved)
	}

	adapter.deliver(t, gateway.MessageEvent{
		Platform:   gateway.PlatformTelegram,
		ChatType:   gateway.ChatPrivate,
		ChatID:     "chat-approval",
		UserID:     "user-approval",
		MessageID:  "msg-approval-2",
		Text:       "/approve " + approvalID,
		ReceivedAt: time.Now().UTC(),
	})
	messages = waitForOutboundText(t, adapter, "approved and done", 15*time.Second)
	if len(messages) < 2 {
		t.Fatalf("outbound after approval = %#v, want at least two messages", messages)
	}

	events = waitForGatewayEvents(t, runtime, 10*time.Second, func(events []model.GatewayEvent) bool {
		for _, event := range events {
			if event.Type == "gateway.approval.resolved" {
				return true
			}
		}
		return false
	})
	for _, event := range events {
		if event.Type != "gateway.approval.resolved" {
			continue
		}
		if !strings.HasPrefix(event.Summary, approvalID+" ") {
			t.Errorf("resolved projection summary = %q, want prefix %q", event.Summary, approvalID+" ")
		}
		if strings.Contains(event.Summary, "chmod") {
			t.Errorf("resolved projection leaked the command: %q", event.Summary)
		}
	}
	info, err := os.Stat(notes)
	if err != nil {
		t.Fatalf("stat notes: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("notes mode = %o, want 600 after approval", info.Mode().Perm())
	}
}

// waitForGatewayEvents polls the observability projection until the predicate
// holds, returning the latest snapshot.
func waitForGatewayEvents(t *testing.T, runtime *Runtime, timeout time.Duration,
	ready func([]model.GatewayEvent) bool,
) []model.GatewayEvent {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		events, err := runtime.store.GatewayEvents(context.Background(), 200)
		if err != nil {
			t.Fatalf("GatewayEvents() error = %v", err)
		}
		if ready(events) {
			return events
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for gateway events")
	return nil
}

// waitForOutboundText waits until the adapter has recorded a message containing
// the given text.
func waitForOutboundText(t *testing.T, adapter *fakeControlPlaneAdapter, text string,
	timeout time.Duration,
) []gateway.OutboundMessage {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		messages := adapter.outboundMessages()
		for _, message := range messages {
			if strings.Contains(message.Text, text) {
				return messages
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("adapter %q never delivered text %q; messages = %#v",
		adapter.name, text, adapter.outboundMessages())
	return nil
}

// signWebhookRequest signs one inbound body exactly as an external caller of
// the HMAC-authenticated webhook entry does.
func signWebhookRequest(secret, timestamp, requestURI string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("\n"))
	mac.Write([]byte(requestURI))
	mac.Write([]byte("\n"))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// TestControlPlaneWebhookEndToEnd drives the real webhook adapter through the
// durable control plane: signed HTTP inbound -> inbox -> turn -> outbox ->
// signed callback. It proves the Webhook entry shares the same envelope path as
// Telegram and that the HMAC principal is a service principal.
func TestControlPlaneWebhookEndToEnd(t *testing.T) {
	home := t.TempDir()
	fakeModel := newFakeChatServer(t)
	writeControlPlaneRollbackConfig(t, home, fakeModel.URL, true)

	runtime := openTestRuntime(t, home)
	plane, err := newLocalCommandPlane(runtime)
	if err != nil {
		t.Fatalf("newLocalCommandPlane() error = %v", err)
	}

	const secret = "0123456789abcdef"
	callbacks := make(chan []byte, 4)
	callbackServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get(webhook.SignatureHeader) == "" ||
			r.Header.Get(webhook.TimestampHeader) == "" {
			t.Errorf("callback missing signature headers")
		}
		callbacks <- body
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"message_id":"cb-1"}`)
	}))
	defer callbackServer.Close()

	adapter, err := webhook.New(webhook.Options{
		Listen: "127.0.0.1:0",
		Secret: []byte(secret),
		Routes: []webhook.Route{{
			Path:        "/hooks/e2e",
			ChatID:      "build",
			ChatType:    gateway.ChatPrivate,
			UserID:      "ci",
			UserName:    "CI",
			CallbackURL: callbackServer.URL + "/callback",
		}},
		Logger: runtime.Logger(),
	})
	if err != nil {
		t.Fatalf("webhook.New() error = %v", err)
	}
	spec := &externalChannelSpec{
		platform:   gateway.PlatformWebhook,
		channel:    "webhook",
		adapter:    adapter,
		authorizer: gateway.NewAuthorizer(gateway.AuthOptions{Platform: "webhook", AllowAllUsers: true}, nil),
		authKind:   gateway.AuthHMAC,
		logger:     runtime.Logger(),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cp, err := newGatewayControlPlane(ctx, runtime, plane, []*externalChannelSpec{spec})
	if err != nil {
		t.Fatalf("newGatewayControlPlane() error = %v", err)
	}
	defer func() { _ = cp.stop() }()
	outbox, err := startOutbox(ctx, runtime, cp)
	if err != nil {
		t.Fatalf("startOutbox() error = %v", err)
	}
	defer func() { _ = stopOutbox(outbox) }()

	body := []byte(`{"message_id":"wh-1","text":"hello webhook","user_id":"ci","user_name":"CI"}`)
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	request, err := http.NewRequest(http.MethodPost, "http://"+adapter.Addr()+"/hooks/e2e", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(webhook.TimestampHeader, timestamp)
	request.Header.Set(webhook.SignatureHeader,
		signWebhookRequest(secret, timestamp, "/hooks/e2e", body))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("webhook request error = %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", response.StatusCode)
	}

	select {
	case callback := <-callbacks:
		if !strings.Contains(string(callback), "reply-1") {
			t.Errorf("callback body = %s, want the assistant reply", callback)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the signed callback")
	}

	principal, err := runtime.store.GatewayPrincipalByChannelExternalID(ctx, "webhook", "ci")
	if err != nil {
		t.Fatalf("webhook principal lookup: %v", err)
	}
	if principal.Kind != string(gateway.PrincipalService) ||
		principal.Trust != string(gateway.TrustService) {
		t.Errorf("webhook principal = %#v, want service/service", principal)
	}
	binding, err := runtime.store.GatewayBindingByRoute(ctx, "webhook", "", "build", "")
	if err != nil {
		t.Fatalf("webhook binding lookup: %v", err)
	}
	wantKey, err := gateway.RouteSessionKey(gateway.Origin{
		Channel: "webhook", ChannelKind: gateway.ChannelExternal, Peer: "build",
		ReceivedAt: time.Now().UTC(), PlatformMessageID: "wh-1",
	}, gateway.ChatPrivate)
	if err != nil {
		t.Fatalf("RouteSessionKey() error = %v", err)
	}
	if binding.SessionKey != wantKey {
		t.Errorf("webhook session key = %q, want %q", binding.SessionKey, wantKey)
	}
}
