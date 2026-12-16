package sqlite

import (
	"context"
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
