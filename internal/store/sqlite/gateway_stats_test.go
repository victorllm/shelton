package sqlite

import (
	"testing"
	"time"

	"shelton/internal/model"
)

func TestGatewayInboxStatsCountsDepthAndOldest(t *testing.T) {
	store, ctx := openInboxTestStore(t)
	base := testGatewayTime()

	// Rejected terminal row.
	rejected := testInboxRecord('c', "stats-rejected")
	rejected.ReceivedAt = base.Add(2 * time.Minute)
	rejected.UpdatedAt = rejected.ReceivedAt
	if _, _, err := store.CreateGatewayInbox(ctx, rejected, 10); err != nil {
		t.Fatalf("create rejected row: %v", err)
	}
	transitionInbox(t, store, ctx, rejected.ID, model.GatewayInboxReceived,
		model.GatewayInboxRejected, "")

	// Unknown row reached through a claim and a running transition.
	unknownRow := testInboxRecord('d', "stats-unknown")
	unknownRow.ReceivedAt = base.Add(3 * time.Minute)
	unknownRow.UpdatedAt = unknownRow.ReceivedAt
	if _, _, err := store.CreateGatewayInbox(ctx, unknownRow, 10); err != nil {
		t.Fatalf("create unknown row: %v", err)
	}
	transitionInbox(t, store, ctx, unknownRow.ID, model.GatewayInboxReceived,
		model.GatewayInboxAdmitted, "")
	transitionInbox(t, store, ctx, unknownRow.ID, model.GatewayInboxAdmitted,
		model.GatewayInboxQueued, "")
	if _, ok, err := store.ClaimGatewayInbox(ctx, "worker-a", base, 10*time.Minute); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	transitionInbox(t, store, ctx, unknownRow.ID, model.GatewayInboxDispatched,
		model.GatewayInboxRunning, "worker-a")
	transitionInbox(t, store, ctx, unknownRow.ID, model.GatewayInboxRunning,
		model.GatewayInboxUnknown, "worker-a")

	// Oldest dispatchable row.
	received := testInboxRecord('a', "stats-received")
	received.ReceivedAt = base
	received.UpdatedAt = base
	if _, _, err := store.CreateGatewayInbox(ctx, received, 10); err != nil {
		t.Fatalf("create received row: %v", err)
	}

	// Queued dispatchable row.
	queued := testInboxRecord('b', "stats-queued")
	queued.ReceivedAt = base.Add(time.Minute)
	queued.UpdatedAt = queued.ReceivedAt
	if _, _, err := store.CreateGatewayInbox(ctx, queued, 10); err != nil {
		t.Fatalf("create queued row: %v", err)
	}
	transitionInbox(t, store, ctx, queued.ID, model.GatewayInboxReceived,
		model.GatewayInboxAdmitted, "")
	transitionInbox(t, store, ctx, queued.ID, model.GatewayInboxAdmitted,
		model.GatewayInboxQueued, "")

	stats, err := store.GatewayInboxStats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Counts[model.GatewayInboxReceived] != 1 ||
		stats.Counts[model.GatewayInboxQueued] != 1 ||
		stats.Counts[model.GatewayInboxRejected] != 1 ||
		stats.Counts[model.GatewayInboxUnknown] != 1 ||
		stats.Counts[model.GatewayInboxCompleted] != 0 {
		t.Fatalf("counts = %v", stats.Counts)
	}
	if stats.Depth != 3 {
		t.Fatalf("depth = %d, want 3 (received+queued+unknown)", stats.Depth)
	}
	if stats.OldestPending == nil || !stats.OldestPending.Equal(base) {
		t.Fatalf("oldest pending = %v, want %v", stats.OldestPending, base)
	}
}

func TestGatewayOutboxStatsCountsDepthAndOldest(t *testing.T) {
	store, ctx := openOutboxTestStore(t)
	base := testGatewayTime()

	createAndClaim := func(fill byte, key string, createdAt time.Time) model.GatewayOutbox {
		t.Helper()
		record := testOutboxRecord(fill, key)
		record.CreatedAt = createdAt
		record.UpdatedAt = createdAt
		if _, _, err := store.CreateGatewayOutbox(ctx, record, 10); err != nil {
			t.Fatalf("create %s: %v", key, err)
		}
		claimed, ok, err := store.ClaimGatewayOutbox(ctx, "worker-a", base.Add(time.Hour), time.Minute)
		if err != nil || !ok || claimed.ID != record.ID {
			t.Fatalf("claim %s: ok=%v claimed=%s err=%v", key, ok, claimed.ID, err)
		}
		return claimed
	}

	sending := createAndClaim('a', "stats-sending", base.Add(1*time.Minute))
	if sending.Status != model.GatewayOutboxSending {
		t.Fatalf("sending status = %q", sending.Status)
	}

	retry := createAndClaim('b', "stats-retry", base.Add(2*time.Minute))
	transitionOutbox(t, store, ctx, retry.ID, model.GatewayOutboxSending,
		model.GatewayOutboxRetryWait, "worker-a")

	sent := createAndClaim('c', "stats-sent", base.Add(3*time.Minute))
	transitionOutbox(t, store, ctx, sent.ID, model.GatewayOutboxSending,
		model.GatewayOutboxSent, "worker-a")

	unknownRow := createAndClaim('d', "stats-unknown", base.Add(4*time.Minute))
	transitionOutbox(t, store, ctx, unknownRow.ID, model.GatewayOutboxSending,
		model.GatewayOutboxUnknown, "worker-a")

	dead := createAndClaim('e', "stats-dead", base.Add(5*time.Minute))
	transitionOutbox(t, store, ctx, dead.ID, model.GatewayOutboxSending,
		model.GatewayOutboxUnknown, "worker-a")
	transitionOutbox(t, store, ctx, dead.ID, model.GatewayOutboxUnknown,
		model.GatewayOutboxDead, "")

	pending := testOutboxRecord('f', "stats-pending")
	pending.CreatedAt = base
	pending.UpdatedAt = base
	if _, _, err := store.CreateGatewayOutbox(ctx, pending, 10); err != nil {
		t.Fatalf("create pending: %v", err)
	}

	stats, err := store.GatewayOutboxStats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	want := map[string]int64{
		model.GatewayOutboxPending:   1,
		model.GatewayOutboxSending:   1,
		model.GatewayOutboxRetryWait: 1,
		model.GatewayOutboxSent:      1,
		model.GatewayOutboxFailed:    0,
		model.GatewayOutboxDead:      1,
		model.GatewayOutboxCancelled: 0,
		model.GatewayOutboxUnknown:   1,
	}
	for status, count := range want {
		if stats.Counts[status] != count {
			t.Fatalf("counts[%s] = %d, want %d (%v)", status, stats.Counts[status], count, stats.Counts)
		}
	}
	if stats.Depth != 4 {
		t.Fatalf("depth = %d, want 4 (pending+sending+retry_wait+unknown)", stats.Depth)
	}
	if stats.OldestPending == nil || !stats.OldestPending.Equal(base) {
		t.Fatalf("oldest pending = %v, want %v", stats.OldestPending, base)
	}
}

func TestGatewayQueueStatsEmptyQueues(t *testing.T) {
	store, ctx := openInboxTestStore(t)
	inbox, err := store.GatewayInboxStats(ctx)
	if err != nil {
		t.Fatalf("inbox stats: %v", err)
	}
	if inbox.Depth != 0 || inbox.OldestPending != nil ||
		inbox.Counts[model.GatewayInboxReceived] != 0 {
		t.Fatalf("empty inbox stats = %+v", inbox)
	}
	outbox, err := store.GatewayOutboxStats(ctx)
	if err != nil {
		t.Fatalf("outbox stats: %v", err)
	}
	if outbox.Depth != 0 || outbox.OldestPending != nil ||
		outbox.Counts[model.GatewayOutboxUnknown] != 0 {
		t.Fatalf("empty outbox stats = %+v", outbox)
	}
}
