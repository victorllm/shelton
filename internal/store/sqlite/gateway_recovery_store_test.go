package sqlite

import (
	"fmt"
	"testing"
	"time"

	"shelton/internal/model"
)

func seedGatewayEvent(t *testing.T, store *Store, fill byte, key, sessionKey string) model.GatewayInbox {
	t.Helper()
	record := testInboxRecord(fill, key)
	record.SessionKey = sessionKey
	created, duplicate, err := store.CreateGatewayInbox(t.Context(), record, 10)
	if err != nil || duplicate {
		t.Fatalf("seed inbox %q: duplicate=%v err=%v", key, duplicate, err)
	}
	return created
}

func TestGatewayEventsAfterBoundsAndFilter(t *testing.T) {
	store, ctx := openInboxTestStore(t)
	for i, fill := range []byte{'a', 'b', 'c'} {
		seedGatewayEvent(t, store, fill, fmt.Sprintf("event-%d", i),
			fmt.Sprintf("gw:telegram:private:%d", 100+i))
	}

	oldest, latest, err := store.GatewayEventBounds(ctx)
	if err != nil {
		t.Fatalf("bounds: %v", err)
	}
	if oldest != 1 || latest != 3 {
		t.Fatalf("bounds = %d..%d, want 1..3", oldest, latest)
	}

	after, err := store.GatewayEventsAfter(ctx, 1, "", 100)
	if err != nil {
		t.Fatalf("events after 1: %v", err)
	}
	if len(after) != 2 || after[0].Seq != 2 || after[1].Seq != 3 {
		t.Fatalf("events after 1 = %+v", after)
	}

	filtered, err := store.GatewayEventsAfter(ctx, 0, "gw:telegram:private:101", 100)
	if err != nil {
		t.Fatalf("filtered events: %v", err)
	}
	if len(filtered) != 1 || filtered[0].Seq != 2 ||
		filtered[0].SessionKey != "gw:telegram:private:101" {
		t.Fatalf("filtered events = %+v", filtered)
	}

	limited, err := store.GatewayEventsAfter(ctx, 0, "", 1)
	if err != nil {
		t.Fatalf("limited events: %v", err)
	}
	if len(limited) != 1 || limited[0].Seq != 1 {
		t.Fatalf("limited events = %+v", limited)
	}

	if _, err := store.GatewayEventsAfter(ctx, -1, "", 10); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("negative after error = %v, want invalid input", err)
	}
}

func TestPruneGatewayEventsByAgeAndCap(t *testing.T) {
	store, ctx := openInboxTestStore(t)
	if _, err := store.PruneGatewayEvents(ctx, time.Time{}, 0); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("empty prune error = %v, want invalid input", err)
	}

	for i, fill := range []byte{'a', 'b', 'c'} {
		seedGatewayEvent(t, store, fill, fmt.Sprintf("prune-age-%d", i),
			fmt.Sprintf("gw:telegram:private:%d", 200+i))
	}
	// Inbound events use the record's UpdatedAt, which is testGatewayTime.
	deleted, err := store.PruneGatewayEvents(ctx, testGatewayTime().Add(time.Hour), 0)
	if err != nil {
		t.Fatalf("prune by age: %v", err)
	}
	if deleted != 3 {
		t.Fatalf("prune by age deleted %d, want 3", deleted)
	}
	if oldest, latest, err := store.GatewayEventBounds(ctx); err != nil || oldest != 0 || latest != 0 {
		t.Fatalf("bounds after age prune = %d..%d err=%v", oldest, latest, err)
	}

	for i, fill := range []byte{'d', 'e', 'f'} {
		seedGatewayEvent(t, store, fill, fmt.Sprintf("prune-cap-%d", i),
			fmt.Sprintf("gw:telegram:private:%d", 300+i))
	}
	deleted, err = store.PruneGatewayEvents(ctx, time.Time{}, 2)
	if err != nil {
		t.Fatalf("prune by cap: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("prune by cap deleted %d, want 1", deleted)
	}
	oldest, latest, err := store.GatewayEventBounds(ctx)
	if err != nil {
		t.Fatalf("bounds: %v", err)
	}
	if latest-oldest+1 != 2 {
		t.Fatalf("remaining events = %d..%d, want two rows", oldest, latest)
	}
}

func TestGatewayInboxUnknownListingAndPrune(t *testing.T) {
	store, ctx := openInboxTestStore(t)
	record := testInboxRecord('a', "unknown-inbox")
	if _, _, err := store.CreateGatewayInbox(ctx, record, 10); err != nil {
		t.Fatalf("create: %v", err)
	}
	transitionInbox(t, store, ctx, record.ID, model.GatewayInboxReceived, model.GatewayInboxAdmitted, "")
	transitionInbox(t, store, ctx, record.ID, model.GatewayInboxAdmitted, model.GatewayInboxQueued, "")
	if _, ok, err := store.ClaimGatewayInbox(ctx, "worker-a", testGatewayTime(), 10*time.Minute); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	transitionInbox(t, store, ctx, record.ID, model.GatewayInboxDispatched, model.GatewayInboxRunning, "worker-a")

	recovery, err := store.RecoverGatewayInbox(ctx, testGatewayTime().Add(2*time.Minute), 24*time.Hour)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if recovery.Unknown != 1 || recovery.Expired != 0 {
		t.Fatalf("recovery = %+v", recovery)
	}
	unknown, err := store.GatewayInboxUnknown(ctx, 100)
	if err != nil {
		t.Fatalf("unknown list: %v", err)
	}
	if len(unknown) != 1 || unknown[0].ID != record.ID ||
		unknown[0].Status != model.GatewayInboxUnknown ||
		unknown[0].ErrorCode != "recovery_unknown" {
		t.Fatalf("unknown = %+v", unknown)
	}

	// Terminal-only pruning must not touch ambiguous rows.
	deleted, err := store.PruneGatewayInbox(ctx, testGatewayTime().Add(time.Hour), time.Time{})
	if err != nil {
		t.Fatalf("prune terminal: %v", err)
	}
	if deleted != 0 {
		t.Fatalf("terminal prune deleted %d unknown rows", deleted)
	}
	deleted, err = store.PruneGatewayInbox(ctx, time.Time{}, testGatewayTime().Add(time.Hour))
	if err != nil {
		t.Fatalf("prune unknown: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("unknown prune deleted %d, want 1", deleted)
	}
	unknown, err = store.GatewayInboxUnknown(ctx, 100)
	if err != nil || len(unknown) != 0 {
		t.Fatalf("unknown after prune = %+v err=%v", unknown, err)
	}
}

func TestGatewayOutboxUnknownListingAndPrune(t *testing.T) {
	store, ctx := openOutboxTestStore(t)
	record := testOutboxRecord('a', "unknown-outbox")
	if _, _, err := store.CreateGatewayOutbox(ctx, record, 10); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, ok, err := store.ClaimGatewayOutbox(ctx, "worker-a", testGatewayTime(), 10*time.Minute); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}

	recovery, err := store.RecoverGatewayOutbox(ctx, testGatewayTime().Add(2*time.Minute))
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if recovery.Unknown != 1 {
		t.Fatalf("recovery = %+v", recovery)
	}
	unknown, err := store.GatewayOutboxUnknown(ctx, 100)
	if err != nil {
		t.Fatalf("unknown list: %v", err)
	}
	if len(unknown) != 1 || unknown[0].ID != record.ID ||
		unknown[0].Status != model.GatewayOutboxUnknown ||
		unknown[0].ErrorCode != "recovery_unknown" {
		t.Fatalf("unknown = %+v", unknown)
	}

	// Sent-only pruning must not touch ambiguous rows.
	deleted, err := store.PruneGatewayOutbox(ctx, testGatewayTime().Add(time.Hour), time.Time{})
	if err != nil {
		t.Fatalf("prune sent: %v", err)
	}
	if deleted != 0 {
		t.Fatalf("sent prune deleted %d unknown rows", deleted)
	}
	deleted, err = store.PruneGatewayOutbox(ctx, time.Time{}, testGatewayTime().Add(time.Hour))
	if err != nil {
		t.Fatalf("prune terminal: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("terminal prune deleted %d, want 1", deleted)
	}
	unknown, err = store.GatewayOutboxUnknown(ctx, 100)
	if err != nil || len(unknown) != 0 {
		t.Fatalf("unknown after prune = %+v err=%v", unknown, err)
	}
}
