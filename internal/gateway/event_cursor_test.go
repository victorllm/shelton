package gateway

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

type fakeEventStore struct {
	mu     sync.Mutex
	events []model.GatewayEvent

	boundsErr error
	afterErr  error
	pruneErr  error

	prunedBefore time.Time
	prunedMax    int
	pruned       int64
	pruneCalls   int
}

func newFakeEventStore(seqs ...int64) *fakeEventStore {
	store := &fakeEventStore{}
	for i, seq := range seqs {
		session := "s1"
		if i%2 == 1 {
			session = "s2"
		}
		store.events = append(store.events, model.GatewayEvent{
			Seq:        seq,
			EventID:    "gwe_0123456789abcdef0123456789abcdef",
			Type:       "gateway.test",
			SessionKey: session,
			CreatedAt:  testRecoveryNow,
		})
	}
	return store
}

func (f *fakeEventStore) GatewayEventsAfter(_ context.Context, afterSeq int64, sessionKey string, limit int) ([]model.GatewayEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.afterErr != nil {
		return nil, f.afterErr
	}
	var events []model.GatewayEvent
	for _, event := range f.events {
		if event.Seq <= afterSeq {
			continue
		}
		if sessionKey != "" && event.SessionKey != sessionKey {
			continue
		}
		events = append(events, event)
		if limit > 0 && len(events) == limit {
			break
		}
	}
	return events, nil
}

func (f *fakeEventStore) GatewayEventBounds(context.Context) (int64, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.boundsErr != nil {
		return 0, 0, f.boundsErr
	}
	if len(f.events) == 0 {
		return 0, 0, nil
	}
	return f.events[0].Seq, f.events[len(f.events)-1].Seq, nil
}

func (f *fakeEventStore) PruneGatewayEvents(_ context.Context, before time.Time, maxRows int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pruneCalls++
	f.prunedBefore = before
	f.prunedMax = maxRows
	if f.pruneErr != nil {
		return 0, f.pruneErr
	}
	return f.pruned, nil
}

func TestEventCursorFormatAndParse(t *testing.T) {
	if got := FormatEventCursor(42); got != "evt_42" {
		t.Fatalf("FormatEventCursor(42) = %q", got)
	}
	for _, raw := range []string{"", "  "} {
		if seq, err := ParseEventCursor(raw); err != nil || seq != 0 {
			t.Fatalf("ParseEventCursor(%q) = %d, %v", raw, seq, err)
		}
	}
	for _, raw := range []string{"42", "evt_", "evt_-1", "evt_ten", "evt_1x", "seq_1"} {
		if _, err := ParseEventCursor(raw); err == nil {
			t.Fatalf("ParseEventCursor(%q) accepted invalid input", raw)
		}
	}
	if seq, err := ParseEventCursor(" evt_7 "); err != nil || seq != 7 {
		t.Fatalf("ParseEventCursor(evt_7) = %d, %v", seq, err)
	}
}

func TestEventCursorPaginatesAndResumes(t *testing.T) {
	store := newFakeEventStore(1, 2, 3, 4, 5)
	cursor := newTestEventCursor(t, store)
	ctx := context.Background()

	page, err := cursor.Read(ctx, "", "", 2)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	if page.Cursor != "evt_2" || !page.HasMore || page.Reset ||
		page.OldestSeq != 1 || page.LatestSeq != 5 ||
		len(page.Events) != 2 || page.Events[0].Seq != 1 {
		t.Fatalf("first page = %+v", page)
	}

	page, err = cursor.Read(ctx, page.Cursor, "", 2)
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	if page.Cursor != "evt_4" || !page.HasMore || len(page.Events) != 2 ||
		page.Events[0].Seq != 3 {
		t.Fatalf("second page = %+v", page)
	}

	page, err = cursor.Read(ctx, page.Cursor, "", 2)
	if err != nil {
		t.Fatalf("third read: %v", err)
	}
	if page.Cursor != "evt_5" || page.HasMore || len(page.Events) != 1 ||
		page.Events[0].Seq != 5 {
		t.Fatalf("third page = %+v", page)
	}

	page, err = cursor.Read(ctx, page.Cursor, "", 2)
	if err != nil {
		t.Fatalf("empty tail read: %v", err)
	}
	if page.Cursor != "evt_5" || page.HasMore || len(page.Events) != 0 || page.Reset {
		t.Fatalf("empty tail page = %+v", page)
	}
}

func TestEventCursorFiltersBySession(t *testing.T) {
	store := newFakeEventStore(1, 2, 3, 4)
	cursor := newTestEventCursor(t, store)
	page, err := cursor.Read(context.Background(), "", "s2", 10)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(page.Events) != 2 || page.Events[0].Seq != 2 || page.Events[1].Seq != 4 {
		t.Fatalf("session filtered page = %+v", page)
	}
	if page.Cursor != "evt_4" {
		t.Fatalf("cursor = %q", page.Cursor)
	}
}

func TestEventCursorFreshReaderStartsAtOldestRetained(t *testing.T) {
	store := newFakeEventStore(10, 11, 12)
	cursor := newTestEventCursor(t, store)
	page, err := cursor.Read(context.Background(), "", "", 10)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if page.Reset {
		t.Fatalf("fresh reader was reset: %+v", page)
	}
	if len(page.Events) != 3 || page.Events[0].Seq != 10 ||
		page.OldestSeq != 10 || page.LatestSeq != 12 {
		t.Fatalf("page = %+v", page)
	}
}

func TestEventCursorResetsWhenHistoryWasPruned(t *testing.T) {
	store := newFakeEventStore(10, 11, 12)
	cursor := newTestEventCursor(t, store)
	page, err := cursor.Read(context.Background(), "evt_2", "", 10)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !page.Reset {
		t.Fatalf("gapped cursor did not reset: %+v", page)
	}
	if len(page.Events) != 3 || page.Events[0].Seq != 10 || page.Cursor != "evt_12" {
		t.Fatalf("reset page = %+v", page)
	}
}

func TestEventCursorResetsWhenCursorIsAhead(t *testing.T) {
	store := newFakeEventStore(10, 11, 12)
	cursor := newTestEventCursor(t, store)
	page, err := cursor.Read(context.Background(), "evt_99", "", 10)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !page.Reset || len(page.Events) != 0 {
		t.Fatalf("ahead cursor page = %+v", page)
	}
	if page.Cursor != "evt_12" {
		t.Fatalf("reset cursor = %q, want evt_12", page.Cursor)
	}
	// The returned cursor is resumable and yields the retained tail.
	page, err = cursor.Read(context.Background(), page.Cursor, "", 10)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if page.Reset || len(page.Events) != 0 {
		t.Fatalf("resume page = %+v", page)
	}
}

func TestEventCursorResetsWhenProjectionIsEmpty(t *testing.T) {
	store := newFakeEventStore()
	cursor := newTestEventCursor(t, store)
	page, err := cursor.Read(context.Background(), "evt_7", "", 10)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !page.Reset || page.Cursor != "evt_0" || len(page.Events) != 0 {
		t.Fatalf("empty projection page = %+v", page)
	}
}

func TestEventCursorRejectsMalformedCursor(t *testing.T) {
	cursor := newTestEventCursor(t, newFakeEventStore(1))
	_, err := cursor.Read(context.Background(), "nope", "", 10)
	if !IsCode(err, ErrorCodeInvalidEnvelope) {
		t.Fatalf("error = %v, want invalid envelope", err)
	}
}

func TestEventCursorPruneDelegatesWithRetention(t *testing.T) {
	store := newFakeEventStore()
	store.pruned = 7
	cursor := newTestEventCursor(t, store)
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	deleted, err := cursor.Prune(context.Background(), now, 6*time.Hour, 50)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if deleted != 7 || store.prunedMax != 50 ||
		!store.prunedBefore.Equal(now.Add(-6*time.Hour)) {
		t.Fatalf("prune call = deleted %d, before %v, max %d",
			deleted, store.prunedBefore, store.prunedMax)
	}
	if _, err := cursor.Prune(context.Background(), now, 0, 50); err == nil {
		t.Fatal("zero retention accepted")
	}
	if _, err := cursor.Prune(context.Background(), now, time.Hour, -1); err == nil {
		t.Fatal("negative row cap accepted")
	}
	store.pruneErr = errors.New("disk full")
	if _, err := cursor.Prune(context.Background(), now, time.Hour, 1); err == nil {
		t.Fatal("prune store error was not surfaced")
	}
}

func TestNewEventCursorValidatesStore(t *testing.T) {
	if _, err := NewEventCursor(nil); err == nil {
		t.Fatal("nil store accepted")
	}
}

func newTestEventCursor(t *testing.T, store EventStore) *EventCursor {
	t.Helper()
	cursor, err := NewEventCursor(store)
	if err != nil {
		t.Fatalf("NewEventCursor: %v", err)
	}
	return cursor
}

func eventSeqs(events []model.GatewayEvent) []int64 {
	seqs := make([]int64, len(events))
	for i, event := range events {
		seqs[i] = event.Seq
	}
	return seqs
}

func TestEventCursorPageOrdering(t *testing.T) {
	cursor := newTestEventCursor(t, newFakeEventStore(1, 2, 3))
	page, err := cursor.Read(context.Background(), "", "", 10)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if want := []int64{1, 2, 3}; !slices.Equal(eventSeqs(page.Events), want) {
		t.Fatalf("page seqs = %v, want %v", eventSeqs(page.Events), want)
	}
}
