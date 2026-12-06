package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/store/sqlite"
)

func appTestGatewayID(prefix string, fill string) string {
	return prefix + strings.Repeat(fill, 32)
}

func appTestOutboundEnvelope(kind gateway.EnvelopeKind, key string) gateway.Envelope {
	now := time.Now().UTC().Truncate(time.Second)
	return gateway.Envelope{
		EventID:        appTestGatewayID("gwe_", "a"),
		IdempotencyKey: key,
		Direction:      gateway.DirectionOutbound,
		Kind:           kind,
		Origin: gateway.Origin{
			Channel:           "telegram",
			ChannelKind:       gateway.ChannelExternal,
			Account:           "bot",
			Peer:              "100",
			PlatformMessageID: "msg-1",
			ReceivedAt:        now,
		},
		Principal: gateway.Principal{
			ID:         appTestGatewayID("gwp_", "a"),
			Kind:       gateway.PrincipalExternalUser,
			Channel:    "telegram",
			ExternalID: "100",
			Trust:      gateway.TrustPaired,
			Scopes:     []string{"session:default"},
			Status:     gateway.PrincipalActive,
		},
		Target: gateway.Target{
			BindingID:    appTestGatewayID("gwb_", "a"),
			SessionKey:   "gw:telegram:private:100",
			AgentProfile: "default",
			Delivery: gateway.DeliveryTarget{
				Channel: "telegram",
				Peer:    "100",
			},
		},
		Content:      gateway.Content{Text: "hello"},
		Capabilities: gateway.Capabilities{MaxTextLength: 4096},
	}
}

func appTestSubagentInboxEnvelope(batchID, sessionKey, key string) gateway.Envelope {
	now := time.Now().UTC().Truncate(time.Second)
	return gateway.Envelope{
		EventID:        appTestGatewayID("gwe_", "b"),
		IdempotencyKey: key,
		Direction:      gateway.DirectionInternal,
		Kind:           gateway.KindSubagentEvent,
		Origin: gateway.Origin{
			Channel:           subagentInternalChannel,
			ChannelKind:       gateway.ChannelInternal,
			Peer:              sessionKey,
			PlatformMessageID: batchID,
			ReceivedAt:        now,
		},
		Principal: gateway.Principal{
			ID:         appTestGatewayID("gwp_", "b"),
			Kind:       gateway.PrincipalSystem,
			Channel:    subagentInternalChannel,
			ExternalID: subagentInternalExternalID,
			Trust:      gateway.TrustService,
			Status:     gateway.PrincipalActive,
		},
		Target: gateway.Target{
			SessionKey:   sessionKey,
			AgentProfile: "default",
			Delivery: gateway.DeliveryTarget{
				Channel: subagentInternalChannel,
				Peer:    sessionKey,
			},
		},
		Content:      gateway.Content{Text: "subagent notice"},
		Capabilities: gateway.Capabilities{MaxTextLength: 4096},
	}
}

// enqueueUnknownInbox writes a synthetic ambiguous inbox row, as a crash
// between the handler's side effect and its terminal transition would leave.
func enqueueUnknownInbox(t *testing.T, store *sqlite.Store, envelope gateway.Envelope) model.GatewayInbox {
	t.Helper()
	ctx := context.Background()
	manager, err := gateway.NewInboxManager(gateway.InboxManagerOptions{Store: store})
	if err != nil {
		t.Fatalf("NewInboxManager: %v", err)
	}
	item, duplicate, err := manager.Enqueue(ctx, envelope,
		gateway.InboxPriorityForKind(envelope.Kind))
	if err != nil || duplicate {
		t.Fatalf("enqueue: duplicate=%v err=%v", duplicate, err)
	}
	for _, step := range []struct{ from, to string }{
		{model.GatewayInboxReceived, model.GatewayInboxAdmitted},
		{model.GatewayInboxAdmitted, model.GatewayInboxQueued},
	} {
		if _, err := manager.Transition(ctx, item.ID, step.from, step.to, "", "", ""); err != nil {
			t.Fatalf("transition %s -> %s: %v", step.from, step.to, err)
		}
	}
	claimed, ok, err := manager.Claim(ctx, "crashed-worker")
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if _, err := manager.Transition(ctx, claimed.ID, model.GatewayInboxDispatched,
		model.GatewayInboxRunning, "crashed-worker", "", ""); err != nil {
		t.Fatalf("dispatched -> running: %v", err)
	}
	unknown, err := manager.Transition(ctx, claimed.ID, model.GatewayInboxRunning,
		model.GatewayInboxUnknown, "crashed-worker", "sink_error", "process crashed")
	if err != nil {
		t.Fatalf("running -> unknown: %v", err)
	}
	return unknown
}

func TestGatewayRecoveryClosesDeliveredSubagentNotice(t *testing.T) {
	ctx := context.Background()
	store := openSubagentTestStore(t)
	conversationID, sessionID := seedSubagentParent(t, store, "local:cli:default")
	seedFinishedBatch(t, store, conversationID, "batch-recover", []string{"alpha"})

	// Deliver once so subagent_jobs.delivered_at is stamped, then model a crash
	// that left a second inbox row ambiguous for the same batch.
	deliverer, err := newSubagentNoticeDeliverer(store, discardTestLogger())
	if err != nil {
		t.Fatalf("newSubagentNoticeDeliverer: %v", err)
	}
	manager := newSubagentTestManager(t, store, deliverer)
	if delivered, err := manager.DeliverPending(ctx, sessionID); err != nil || !delivered {
		t.Fatalf("DeliverPending = %v, %v", delivered, err)
	}
	unknown := enqueueUnknownInbox(t, store,
		appTestSubagentInboxEnvelope("batch-recover", "local:cli:default", "test:batch-recover:crash"))

	coordinator, err := newGatewayRecoveryCoordinator(store, gateway.DefaultRetentionPolicy(), discardTestLogger())
	if err != nil {
		t.Fatalf("newGatewayRecoveryCoordinator: %v", err)
	}
	report, err := coordinator.Startup(ctx)
	if err != nil {
		t.Fatalf("Startup: %v", err)
	}
	if report.InboxReconciled != 1 {
		t.Fatalf("InboxReconciled = %d, want 1 (report %+v)", report.InboxReconciled, report)
	}
	row, err := store.GatewayInbox(ctx, unknown.ID)
	if err != nil {
		t.Fatalf("GatewayInbox: %v", err)
	}
	if row.Status != model.GatewayInboxCompleted || row.ErrorCode != "reconciled_delivered" {
		t.Fatalf("reconciled row = %+v", row)
	}
	messages, err := store.Messages(ctx, sessionID)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("parent messages = %d, want 2 (recovery must not re-append)", len(messages))
	}

	// A second startup pass is a no-op.
	report, err = coordinator.Startup(ctx)
	if err != nil {
		t.Fatalf("second Startup: %v", err)
	}
	if report.InboxReconciled != 0 || report.InboxManual != 0 {
		t.Fatalf("second startup reconciled again: %+v", report)
	}
}

func TestGatewayRecoveryLeavesUndeliveredSubagentNoticeUnknown(t *testing.T) {
	ctx := context.Background()
	store := openSubagentTestStore(t)
	conversationID, _ := seedSubagentParent(t, store, "local:cli:default")
	seedFinishedBatch(t, store, conversationID, "batch-pending", []string{"alpha"})
	unknown := enqueueUnknownInbox(t, store,
		appTestSubagentInboxEnvelope("batch-pending", "local:cli:default", "test:batch-pending:crash"))

	coordinator, err := newGatewayRecoveryCoordinator(store, gateway.DefaultRetentionPolicy(), discardTestLogger())
	if err != nil {
		t.Fatalf("newGatewayRecoveryCoordinator: %v", err)
	}
	report, err := coordinator.Startup(ctx)
	if err != nil {
		t.Fatalf("Startup: %v", err)
	}
	if report.InboxReconciled != 0 || report.InboxManual != 1 {
		t.Fatalf("report = %+v, want the row left manual", report)
	}
	row, err := store.GatewayInbox(ctx, unknown.ID)
	if err != nil {
		t.Fatalf("GatewayInbox: %v", err)
	}
	if row.Status != model.GatewayInboxUnknown || row.ErrorCode != "sink_error" {
		t.Fatalf("row = %+v, want unchanged unknown", row)
	}
}

func TestGatewayRecoveryReplaysUnknownMessageOnce(t *testing.T) {
	ctx := context.Background()
	store := openSubagentTestStore(t)
	manager, err := gateway.NewOutboxManager(gateway.OutboxManagerOptions{Store: store})
	if err != nil {
		t.Fatalf("NewOutboxManager: %v", err)
	}
	envelope := appTestOutboundEnvelope(gateway.KindMessage, "test:message:1")
	if _, err := manager.Enqueue(ctx, envelope); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if claimed, ok, err := manager.Claim(ctx, "crashed-worker"); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	} else if claimed.Status != model.GatewayOutboxSending {
		t.Fatalf("claimed status = %s", claimed.Status)
	}

	coordinator, err := newGatewayRecoveryCoordinator(store, gateway.DefaultRetentionPolicy(), discardTestLogger())
	if err != nil {
		t.Fatalf("newGatewayRecoveryCoordinator: %v", err)
	}
	report, err := coordinator.Startup(ctx)
	if err != nil {
		t.Fatalf("Startup: %v", err)
	}
	if report.OutboxUnknown != 1 || report.OutboxReplayed != 1 {
		t.Fatalf("report = %+v, want one unknown replayed", report)
	}
	counts, err := manager.Counts(ctx)
	if err != nil {
		t.Fatalf("Counts: %v", err)
	}
	if counts[model.GatewayOutboxPending] != 1 || counts[model.GatewayOutboxUnknown] != 1 {
		t.Fatalf("counts = %v, want one pending replay and one unknown original", counts)
	}

	// A second restart sees the original unknown row again but the deterministic
	// replay key already exists, so no second attempt is created.
	report, err = coordinator.Startup(ctx)
	if err != nil {
		t.Fatalf("second Startup: %v", err)
	}
	if report.OutboxReplayed != 0 || report.OutboxManual != 1 {
		t.Fatalf("second startup = %+v, want manual only", report)
	}
	counts, err = manager.Counts(ctx)
	if err != nil {
		t.Fatalf("Counts after restart: %v", err)
	}
	if counts[model.GatewayOutboxPending] != 1 {
		t.Fatalf("counts after restart = %v", counts)
	}
}

func TestGatewayRecoveryLeavesNonMessageOutboxUnknown(t *testing.T) {
	ctx := context.Background()
	store := openSubagentTestStore(t)
	manager, err := gateway.NewOutboxManager(gateway.OutboxManagerOptions{Store: store})
	if err != nil {
		t.Fatalf("NewOutboxManager: %v", err)
	}
	envelope := appTestOutboundEnvelope(gateway.KindSystemEvent, "test:system:1")
	if _, err := manager.Enqueue(ctx, envelope); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if _, ok, err := manager.Claim(ctx, "crashed-worker"); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}

	coordinator, err := newGatewayRecoveryCoordinator(store, gateway.DefaultRetentionPolicy(), discardTestLogger())
	if err != nil {
		t.Fatalf("newGatewayRecoveryCoordinator: %v", err)
	}
	report, err := coordinator.Startup(ctx)
	if err != nil {
		t.Fatalf("Startup: %v", err)
	}
	if report.OutboxReplayed != 0 || report.OutboxManual != 1 {
		t.Fatalf("report = %+v, want no automatic replay", report)
	}
	counts, err := manager.Counts(ctx)
	if err != nil {
		t.Fatalf("Counts: %v", err)
	}
	if counts[model.GatewayOutboxPending] != 0 || counts[model.GatewayOutboxUnknown] != 1 {
		t.Fatalf("counts = %v", counts)
	}
}

func TestStartAndStopGatewayRecovery(t *testing.T) {
	store := openSubagentTestStore(t)
	runtime := &Runtime{store: store, logger: discardTestLogger()}
	recovery, err := startGatewayRecovery(context.Background(), runtime)
	if err != nil {
		t.Fatalf("startGatewayRecovery: %v", err)
	}
	if err := stopGatewayRecovery(recovery); err != nil {
		t.Fatalf("stopGatewayRecovery: %v", err)
	}
	if err := stopGatewayRecovery(recovery); err != nil {
		t.Fatalf("second stopGatewayRecovery: %v", err)
	}
	if err := stopGatewayRecovery(nil); err != nil {
		t.Fatalf("nil stopGatewayRecovery: %v", err)
	}
	if _, err := startGatewayRecovery(context.Background(), &Runtime{}); err == nil {
		t.Fatal("startGatewayRecovery accepted a runtime without a store")
	}
}

func TestSubagentNoticeReconcilerIgnoresNonNoticeRows(t *testing.T) {
	store := openSubagentTestStore(t)
	reconciler := subagentNoticeReconciler{store: store}
	ctx := context.Background()

	raw, err := model.MarshalStable(appTestOutboundEnvelope(gateway.KindMessage, "test:reconcile:1"))
	if err != nil {
		t.Fatalf("MarshalStable: %v", err)
	}
	decision, err := reconciler.ReconcileUnknownInbox(ctx, model.GatewayInbox{
		Kind:     string(gateway.KindMessage),
		Envelope: raw,
	})
	if err != nil || decision.Resolved {
		t.Fatalf("message row decision = %+v, err = %v", decision, err)
	}
	decision, err = reconciler.ReconcileUnknownInbox(ctx, model.GatewayInbox{
		Kind:     string(gateway.KindSubagentEvent),
		Envelope: []byte(`{"broken":`),
	})
	if err != nil || decision.Resolved {
		t.Fatalf("corrupt row decision = %+v, err = %v", decision, err)
	}
	if _, err := (subagentNoticeReconciler{}).ReconcileUnknownInbox(ctx,
		model.GatewayInbox{}); err == nil {
		t.Fatal("reconciler without a store accepted a row")
	}
}

func TestGatewayEventCursorResumesAcrossDatabaseRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	store, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	inbox, err := gateway.NewInboxManager(gateway.InboxManagerOptions{Store: store})
	if err != nil {
		t.Fatalf("NewInboxManager: %v", err)
	}
	for i := 0; i < 3; i++ {
		envelope := appTestSubagentInboxEnvelope("batch-cursor",
			"local:cli:default", "test:cursor:"+string(rune('a'+i)))
		if _, _, err := inbox.Enqueue(ctx, envelope, gateway.InboxPriorityBulk); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}
	cursor, err := gateway.NewEventCursor(store)
	if err != nil {
		t.Fatalf("NewEventCursor: %v", err)
	}
	page, err := cursor.Read(ctx, "", "", 2)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	if len(page.Events) != 2 || !page.HasMore {
		t.Fatalf("first page = %+v", page)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	cursor, err = gateway.NewEventCursor(reopened)
	if err != nil {
		t.Fatalf("NewEventCursor after restart: %v", err)
	}
	page, err = cursor.Read(ctx, page.Cursor, "", 10)
	if err != nil {
		t.Fatalf("resumed read: %v", err)
	}
	if page.Reset || len(page.Events) != 1 {
		t.Fatalf("resumed page = %+v, want exactly the remaining event", page)
	}
}
