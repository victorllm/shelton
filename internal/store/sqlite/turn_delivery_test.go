package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/model"
)

func TestTurnDeliveryLifecycleAndIdempotency(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(1_800_000_000, 0).UTC()
	delivery := model.TurnDelivery{
		ID: "gwd_1", QueueMessageID: "q_1", SessionKey: "gw:telegram:private:1",
		ConversationID: "conv_1", State: model.TurnDeliveryAccepted, CreatedAt: now,
		Target: model.TurnDeliveryTarget{Channel: "telegram", Peer: "100", PrincipalID: "gwp_1", BindingID: "gwb_1"},
	}
	if err := store.CreateTurnDelivery(ctx, delivery); err != nil {
		t.Fatalf("CreateTurnDelivery: %v", err)
	}
	if err := store.CreateTurnDelivery(ctx, delivery); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("duplicate CreateTurnDelivery error = %v, want conflict", err)
	}
	got, err := store.TurnDelivery(ctx, delivery.ID)
	if err != nil || got.State != model.TurnDeliveryAccepted || got.Target.Peer != "100" {
		t.Fatalf("TurnDelivery = %+v err=%v", got, err)
	}
	if byQueue, err := store.TurnDeliveryByQueueMessage(ctx, "q_1"); err != nil || byQueue.ID != delivery.ID {
		t.Fatalf("TurnDeliveryByQueueMessage = %+v err=%v", byQueue, err)
	}
	got, err = store.TransitionTurnDelivery(ctx, delivery.ID, model.TurnDeliveryAccepted,
		model.TurnDeliveryRunning, model.TurnDeliveryUpdate{LeaseOwner: "worker-1", IncrementAttempt: true}, now.Add(time.Second))
	if err != nil || got.State != model.TurnDeliveryRunning || got.Attempts != 1 || got.DispatchedAt == nil {
		t.Fatalf("run transition = %+v err=%v", got, err)
	}
	got, err = store.TransitionTurnDelivery(ctx, delivery.ID, model.TurnDeliveryRunning,
		model.TurnDeliveryResultReady, model.TurnDeliveryUpdate{
			TerminalStatus: "completed", ResultMessageIDs: []string{"msg_1"},
		}, now.Add(2*time.Second))
	if err != nil || got.State != model.TurnDeliveryResultReady || got.ResultAt == nil || len(got.ResultMessageIDs) != 1 {
		t.Fatalf("result transition = %+v err=%v", got, err)
	}
	if _, err := store.TransitionTurnDelivery(ctx, delivery.ID, model.TurnDeliveryAccepted,
		model.TurnDeliveryRunning, model.TurnDeliveryUpdate{}, now.Add(3*time.Second)); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("stale transition error = %v, want conflict", err)
	}
	if _, err := store.TransitionTurnDelivery(ctx, delivery.ID, model.TurnDeliveryResultReady,
		model.TurnDeliveryRunning, model.TurnDeliveryUpdate{}, now.Add(3*time.Second)); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("invalid transition error = %v, want conflict", err)
	}
	if _, err := store.TransitionTurnDelivery(ctx, delivery.ID, model.TurnDeliveryResultReady,
		model.TurnDeliveryOutboxQueued, model.TurnDeliveryUpdate{}, now.Add(4*time.Second)); err != nil {
		t.Fatalf("outbox transition: %v", err)
	}
	if _, err := store.TransitionTurnDelivery(ctx, delivery.ID, model.TurnDeliveryOutboxQueued,
		model.TurnDeliveryDelivered, model.TurnDeliveryUpdate{}, now.Add(5*time.Second)); err != nil {
		t.Fatalf("delivered transition: %v", err)
	}
	got, err = store.TurnDelivery(ctx, delivery.ID)
	if err != nil || got.State != model.TurnDeliveryDelivered || got.OutboxAt == nil || got.DeliveredAt == nil {
		t.Fatalf("final delivery = %+v err=%v", got, err)
	}
}

func TestListTurnDeliveriesByRecoverableState(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(1_800_000_000, 0).UTC()
	for index, id := range []string{"gwd_a", "gwd_b"} {
		delivery := model.TurnDelivery{
			ID: id, QueueMessageID: "q_" + id, SessionKey: "gw:telegram:private:1",
			ConversationID: "conv_1", State: model.TurnDeliveryAccepted,
			CreatedAt: now.Add(time.Duration(index) * time.Second),
		}
		if err := store.CreateTurnDelivery(ctx, delivery); err != nil {
			t.Fatalf("CreateTurnDelivery %s: %v", id, err)
		}
	}
	if _, err := store.TransitionTurnDelivery(ctx, "gwd_b", model.TurnDeliveryAccepted,
		model.TurnDeliveryRunning, model.TurnDeliveryUpdate{}, now.Add(3*time.Second)); err != nil {
		t.Fatalf("transition: %v", err)
	}
	items, err := store.ListTurnDeliveries(ctx, []model.TurnDeliveryState{
		model.TurnDeliveryAccepted, model.TurnDeliveryRunning,
	}, 10)
	if err != nil || len(items) != 2 || items[0].ID != "gwd_a" || items[1].ID != "gwd_b" {
		t.Fatalf("ListTurnDeliveries = %+v err=%v", items, err)
	}
}

func TestAppendFinalMessageAndDeliveryCompleteAtomically(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(1_800_000_000, 0).UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-final", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: "sess-final", ConversationID: "conv-final", Source: model.SourceCLI,
		Model: "test", Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	delivery := model.TurnDelivery{
		ID: "gwd-final", QueueMessageID: "q-final", SessionKey: "gw:telegram:private:1",
		ConversationID: "conv-final", State: model.TurnDeliveryAccepted, CreatedAt: now,
	}
	if err := store.CreateTurnDelivery(ctx, delivery); err != nil {
		t.Fatalf("CreateTurnDelivery: %v", err)
	}
	// A failing append must roll back the delivery transition as well.
	if _, err := store.AppendMessageAndCompleteTurnDelivery(ctx, "missing-session",
		model.AssistantMessage("reply"), "q-final", "completed", "", ""); err == nil {
		t.Fatal("AppendMessageAndCompleteTurnDelivery succeeded for missing session")
	}
	still, err := store.TurnDelivery(ctx, delivery.ID)
	if err != nil || still.State != model.TurnDeliveryAccepted {
		t.Fatalf("delivery after rolled back append = %+v err=%v", still, err)
	}
	stored, err := store.AppendMessageAndCompleteTurnDelivery(ctx, "sess-final",
		model.AssistantMessage("reply"), "q-final", "completed", "", "")
	if err != nil {
		t.Fatalf("AppendMessageAndCompleteTurnDelivery: %v", err)
	}
	got, err := store.TurnDelivery(ctx, delivery.ID)
	if err != nil || got.State != model.TurnDeliveryResultReady ||
		got.TerminalStatus != "completed" || len(got.ResultMessageIDs) != 1 ||
		got.ResultMessageIDs[0] != stored.ID || got.ResultAt == nil {
		t.Fatalf("delivery = %+v err=%v", got, err)
	}
	// Second/fallback completion is idempotent and leaves the result unchanged.
	if err := store.CompleteTurnDelivery(ctx, "q-final", "failed", "internal", "late"); err != nil {
		t.Fatalf("CompleteTurnDelivery: %v", err)
	}
	again, _ := store.TurnDelivery(ctx, delivery.ID)
	if again.State != model.TurnDeliveryResultReady || again.TerminalStatus != "completed" {
		t.Fatalf("delivery changed on idempotent completion: %+v", again)
	}
}

func TestCompleteTurnDeliveryWithoutMessage(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(1_800_000_000, 0).UTC()
	if err := store.CreateTurnDelivery(ctx, model.TurnDelivery{
		ID: "gwd-cancel", QueueMessageID: "q-cancel", SessionKey: "gw:telegram:private:1",
		ConversationID: "conv-cancel", State: model.TurnDeliveryRunning, CreatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTurnDelivery: %v", err)
	}
	if err := store.CompleteTurnDelivery(ctx, "q-cancel", "canceled", "canceled", "user stopped"); err != nil {
		t.Fatalf("CompleteTurnDelivery: %v", err)
	}
	got, err := store.TurnDelivery(ctx, "gwd-cancel")
	if err != nil || got.State != model.TurnDeliveryResultReady || got.TerminalStatus != "canceled" ||
		len(got.ResultMessageIDs) != 0 {
		t.Fatalf("delivery = %+v err=%v", got, err)
	}
}

func TestAcceptSessionMessageWithDeliveryIsAtomic(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(1_800_000_000, 0).UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-accept", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	queueMessage := model.SessionQueueMessage{
		ID: "q-accept", SessionKey: "gw:telegram:private:1", ConversationID: "conv-accept",
		Text: "hello", State: model.SessionQueueQueued, Priority: 50, CreatedAt: now,
	}
	delivery := model.TurnDelivery{
		ID: "gwd-accept", QueueMessageID: "q-accept", SessionKey: "gw:telegram:private:1",
		ConversationID: "conv-accept", State: model.TurnDeliveryAccepted,
		Target:    model.TurnDeliveryTarget{Channel: "telegram", Peer: "100"},
		CreatedAt: now,
	}
	if err := store.AcceptSessionMessageWithDelivery(ctx, queueMessage, delivery, 16); err != nil {
		t.Fatalf("AcceptSessionMessageWithDelivery: %v", err)
	}
	queued, err := store.ListQueuedSessionMessages(ctx, "gw:telegram:private:1", 10)
	if err != nil || len(queued) != 1 || queued[0].ID != "q-accept" {
		t.Fatalf("queued = %+v err=%v", queued, err)
	}
	if got, err := store.TurnDeliveryByQueueMessage(ctx, "q-accept"); err != nil || got.ID != "gwd-accept" {
		t.Fatalf("delivery = %+v err=%v", got, err)
	}
	// A rejected pre-enqueue (duplicate primary key) must not leave a second delivery.
	duplicateDelivery := delivery
	duplicateDelivery.ID = "gwd-duplicate"
	if err := store.AcceptSessionMessageWithDelivery(ctx, model.SessionQueueMessage{
		ID: "q-accept-duplicate", SessionKey: "gw:telegram:private:1", ConversationID: "conv-accept",
		Text: "other", State: model.SessionQueueQueued, Priority: 50, CreatedAt: now,
	}, duplicateDelivery, 16); err == nil {
		t.Fatal("duplicate delivery accept succeeded")
	}
	if _, err := store.TurnDelivery(ctx, "gwd-duplicate"); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("duplicate delivery error = %v, want not found", err)
	}
	// Canceling a still-queued pre-inserted message is supported.
	if err := store.FinishSessionMessage(ctx, "q-accept", model.SessionQueueCanceled, "submit_rejected", ""); err != nil {
		t.Fatalf("Finish queued message: %v", err)
	}
}

func TestRecoverTurnDeliveriesClassifiesQueueStates(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(1_800_000_000, 0).UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-recover", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	for _, id := range []string{"q-queued", "q-dispatched", "q-canceled", "q-completed"} {
		if err := store.EnqueueSessionMessage(ctx, model.SessionQueueMessage{
			ID: id, SessionKey: "gw:telegram:private:1", ConversationID: "conv-recover",
			Text: id, State: model.SessionQueueQueued, Priority: 50, CreatedAt: now,
		}); err != nil {
			t.Fatalf("Enqueue %s: %v", id, err)
		}
	}
	deliveries := []string{"d-queued", "d-dispatched", "d-canceled", "d-completed", "d-orphan"}
	for index, id := range deliveries {
		queueID := "q-" + id[2:]
		if id == "d-orphan" {
			queueID = "q-missing"
		}
		if err := store.CreateTurnDelivery(ctx, model.TurnDelivery{
			ID: id, QueueMessageID: queueID, SessionKey: "gw:telegram:private:1",
			ConversationID: "conv-recover", State: model.TurnDeliveryAccepted,
			CreatedAt: now.Add(time.Duration(index) * time.Second),
		}); err != nil {
			t.Fatalf("CreateTurnDelivery %s: %v", id, err)
		}
	}
	if err := store.ClaimSessionMessage(ctx, "q-dispatched"); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := store.FinishSessionMessage(ctx, "q-canceled", model.SessionQueueCanceled, "submit_rejected", ""); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := store.FinishSessionMessage(ctx, "q-completed", model.SessionQueueCompleted, "", ""); err != nil {
		t.Fatalf("complete: %v", err)
	}
	// Recovery first interrupts in-flight queue rows, then classifies deliveries.
	if _, err := store.RecoverSessionQueue(ctx, now); err != nil {
		t.Fatalf("RecoverSessionQueue: %v", err)
	}
	count, err := store.RecoverTurnDeliveries(ctx, now)
	if err != nil || count != 4 {
		t.Fatalf("RecoverTurnDeliveries = %d err=%v, want 4", count, err)
	}
	want := map[string]model.TurnDeliveryState{
		"d-queued": model.TurnDeliveryAccepted, "d-dispatched": model.TurnDeliveryFailed,
		"d-canceled": model.TurnDeliveryCanceled, "d-completed": model.TurnDeliveryFailed,
		"d-orphan": model.TurnDeliveryFailed,
	}
	for id, state := range want {
		got, err := store.TurnDelivery(ctx, id)
		if err != nil || got.State != state {
			t.Fatalf("%s state = %q err=%v, want %q", id, got.State, err, state)
		}
	}
}

func TestMigration0009UpgradesV1_34Database(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	var upToV8 []migration
	for _, item := range migrations {
		if item.version <= 8 {
			upToV8 = append(upToV8, item)
		}
	}
	if len(upToV8) != 8 {
		t.Fatalf("v8 migration set = %d, want 8", len(upToV8))
	}
	db, err := sql.Open(driverName, dataSourceName(path))
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	if _, err := ensureSchemaVersion(ctx, db); err != nil {
		t.Fatalf("ensureSchemaVersion: %v", err)
	}
	if _, err := applyMigrations(ctx, db, path, upToV8, 0); err != nil {
		t.Fatalf("apply up to v8: %v", err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	if _, err := db.ExecContext(ctx, `INSERT INTO conversations(id, kind, title, created_at, updated_at) VALUES(?, 'cli', 'v1.34 profile', ?, ?)`,
		"conv-v134", now.Unix(), now.Unix()); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open upgraded store: %v", err)
	}
	defer func() { _ = store.Close() }()
	version, err := store.schemaVersion(ctx)
	latest, err := LatestSchemaVersion()
	if err != nil {
		t.Fatalf("LatestSchemaVersion: %v", err)
	}
	if err != nil || version != latest {
		t.Fatalf("schema version = %d err=%v, want %d", version, err, latest)
	}
	conversation, err := store.GetConversation(ctx, "conv-v134")
	if err != nil || conversation.Title != "v1.34 profile" {
		t.Fatalf("existing conversation = %+v err=%v", conversation, err)
	}
	if err := store.CreateTurnDelivery(ctx, model.TurnDelivery{
		ID: "d-upgrade", QueueMessageID: "q-upgrade", SessionKey: "gw:telegram:private:1",
		ConversationID: "conv-v134", State: model.TurnDeliveryAccepted, CreatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTurnDelivery after upgrade: %v", err)
	}
}

func TestMigration0010EnforcesBindingCascade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	if err := store.CreateConversation(ctx, model.Conversation{
		ID: "conv-fk", Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := store.CreateSession(ctx, model.Session{
		ID: "sess-fk", ConversationID: "conv-fk", Source: model.SourceCLI,
		Model: "test", Status: model.SessionActive, StartedAt: now,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := store.BindSession(ctx, Binding{SessionKey: "cli:local:fk", ConversationID: "conv-fk", ActiveSessionID: "sess-fk", UpdatedAt: now}); err != nil {
		t.Fatalf("BindSession: %v", err)
	}
	// Deleting the session must cascade to the binding.
	if _, err := store.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, "sess-fk"); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	var count int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_bindings WHERE session_key = ?`, "cli:local:fk").Scan(&count); err != nil {
		t.Fatalf("count bindings: %v", err)
	}
	if count != 0 {
		t.Fatalf("binding count after conversation delete = %d, want 0", count)
	}
	// Orphan bindings are rejected by the foreign key.
	_, err = store.db.ExecContext(ctx, `INSERT INTO session_bindings(session_key, conversation_id, active_session_id, updated_at) VALUES('cli:local:orphan','missing','missing',1)`)
	if err == nil {
		t.Fatal("inserted orphan binding without foreign key failure")
	}
}

func TestMigration0010UpgradesV9Database(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	var upToV9 []migration
	for _, item := range migrations {
		if item.version <= 9 {
			upToV9 = append(upToV9, item)
		}
	}
	db, err := sql.Open(driverName, dataSourceName(path))
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	if _, err := ensureSchemaVersion(ctx, db); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	if _, err := applyMigrations(ctx, db, path, upToV9, 0); err != nil {
		t.Fatalf("apply up to v9: %v", err)
	}
	_ = db.Close()
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open upgraded: %v", err)
	}
	defer func() { _ = store.Close() }()
	version, err := store.schemaVersion(ctx)
	if err != nil || version < 10 {
		t.Fatalf("schema version = %d err=%v, want >= 10", version, err)
	}
}

func TestClaimTurnDeliveriesLeaseAndExpiry(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(1_800_000_000, 0).UTC()
	if err := store.CreateTurnDelivery(ctx, model.TurnDelivery{
		ID: "d-lease", QueueMessageID: "q-lease", SessionKey: "gw:telegram:private:1",
		ConversationID: "c-lease", State: model.TurnDeliveryResultReady, CreatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTurnDelivery: %v", err)
	}
	first, err := store.ClaimTurnDeliveries(ctx, "worker-a", now, time.Minute, 10)
	if err != nil || len(first) != 1 || first[0].LeaseOwner != "worker-a" {
		t.Fatalf("first claim = %+v err=%v", first, err)
	}
	second, err := store.ClaimTurnDeliveries(ctx, "worker-b", now.Add(30*time.Second), time.Minute, 10)
	if err != nil || len(second) != 0 {
		t.Fatalf("second claim during lease = %+v err=%v", second, err)
	}
	reclaimed, err := store.ClaimTurnDeliveries(ctx, "worker-b", now.Add(2*time.Minute), time.Minute, 10)
	if err != nil || len(reclaimed) != 1 || reclaimed[0].LeaseOwner != "worker-b" {
		t.Fatalf("reclaim after expiry = %+v err=%v", reclaimed, err)
	}
}

func TestOutboxTerminalSyncsTurnDelivery(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	now := time.Unix(1_800_000_000, 0).UTC()
	if err := store.CreateTurnDelivery(ctx, model.TurnDelivery{
		ID: "d-sync", QueueMessageID: "q-sync", SessionKey: "gw:telegram:private:1",
		ConversationID: "c-sync", State: model.TurnDeliveryResultReady, CreatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTurnDelivery: %v", err)
	}
	_, err = store.TransitionTurnDelivery(ctx, "d-sync", model.TurnDeliveryResultReady,
		model.TurnDeliveryOutboxQueued, model.TurnDeliveryUpdate{OutboxID: "gwo_11111111111111111111111111111111"}, now)
	if err != nil {
		t.Fatalf("delivery to outbox_queued: %v", err)
	}
	outbox := model.GatewayOutbox{
		ID: "gwo_11111111111111111111111111111111", IdempotencyKey: "reply:sync", EventID: "gwe_22222222222222222222222222222222",
		Channel: "telegram", PeerID: "100", BindingID: "gwb_33333333333333333333333333333333", SessionKey: "gw:telegram:private:1",
		DeliveryID: "d-sync", Payload: []byte("{}"), Status: model.GatewayOutboxPending,
		MaxAttempts: 3, Receipt: []byte("{}"), CreatedAt: now, UpdatedAt: now,
	}
	if _, _, err := store.CreateGatewayOutbox(ctx, outbox, 10); err != nil {
		t.Fatalf("CreateGatewayOutbox: %v", err)
	}
	if _, err := store.TransitionGatewayOutbox(ctx, "gwo_11111111111111111111111111111111", model.GatewayOutboxTransition{
		From: model.GatewayOutboxPending, To: model.GatewayOutboxSending,
	}, now); err != nil {
		t.Fatalf("timeout transition: %v", err)
	}
	if _, err := store.TransitionGatewayOutbox(ctx, "gwo_11111111111111111111111111111111", model.GatewayOutboxTransition{
		From: model.GatewayOutboxSending, To: model.GatewayOutboxSent,
	}, now.Add(time.Second)); err != nil {
		t.Fatalf("sent transition: %v", err)
	}
	got, err := store.TurnDelivery(ctx, "d-sync")
	if err != nil || got.State != model.TurnDeliveryDelivered || got.DeliveredAt == nil {
		t.Fatalf("delivery after outbox sent = %+v err=%v", got, err)
	}
}
