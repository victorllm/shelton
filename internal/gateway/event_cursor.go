package gateway

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"shelton/internal/model"
)

// Event cursor bounds. The cursor is an opaque continuation token over the
// bounded gateway_events projection; it is not canonical message storage and
// clients must treat a reset as "discard local state and read again".
const (
	EventCursorDefaultLimit = 100
	EventCursorMaxLimit     = 1000
	eventCursorPrefix       = "evt_"
)

// EventStore is the persistence surface the cursor needs. It is declared on the
// consumer side so the cursor does not depend on a concrete store.
type EventStore interface {
	GatewayEventsAfter(ctx context.Context, afterSeq int64, sessionKey string, limit int) ([]model.GatewayEvent, error)
	GatewayEventBounds(ctx context.Context) (int64, int64, error)
	PruneGatewayEvents(ctx context.Context, before time.Time, maxRows int) (int64, error)
}

// EventPage is one bounded read from the observation projection. Cursor is the
// continuation token to send on the next request. Reset is true when the
// supplied cursor can no longer be resumed because retained history no longer
// covers it; the page then starts at the oldest retained event.
type EventPage struct {
	Events    []model.GatewayEvent
	Cursor    string
	HasMore   bool
	Reset     bool
	OldestSeq int64
	LatestSeq int64
}

// EventCursor reads resumable pages of the gateway event projection. Multiple
// readers may share one cursor value; each Read is a consistent keyset scan over
// the append-only seq column.
type EventCursor struct {
	store EventStore
}

// NewEventCursor validates the store dependency.
func NewEventCursor(store EventStore) (*EventCursor, error) {
	const op = "gateway.event_cursor"
	if store == nil {
		return nil, NewError(ErrorCodeInternal, op, "event store is required")
	}
	return &EventCursor{store: store}, nil
}

// FormatEventCursor renders an event sequence as an opaque continuation token.
func FormatEventCursor(seq int64) string {
	return eventCursorPrefix + strconv.FormatInt(seq, 10)
}

// ParseEventCursor parses a continuation token. An empty token means "start
// from the oldest retained event" and returns zero.
func ParseEventCursor(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	if !strings.HasPrefix(raw, eventCursorPrefix) {
		return 0, fmt.Errorf("event cursor must start with %q", eventCursorPrefix)
	}
	seq, err := strconv.ParseInt(strings.TrimPrefix(raw, eventCursorPrefix), 10, 64)
	if err != nil || seq < 0 {
		return 0, fmt.Errorf("event cursor has an invalid sequence")
	}
	return seq, nil
}

// Read returns events after cursor (oldest first), optionally restricted to one
// session key. limit is clamped to [1, EventCursorMaxLimit].
func (c *EventCursor) Read(ctx context.Context, cursor, sessionKey string, limit int) (EventPage, error) {
	const op = "gateway.event_cursor.read"
	if c == nil || c.store == nil {
		return EventPage{}, NewError(ErrorCodeInternal, op, "event cursor is not initialized")
	}
	if limit <= 0 {
		limit = EventCursorDefaultLimit
	}
	if limit > EventCursorMaxLimit {
		limit = EventCursorMaxLimit
	}
	after, err := ParseEventCursor(cursor)
	if err != nil {
		return EventPage{}, WrapError(ErrorCodeInvalidEnvelope, op,
			"event cursor is invalid", err)
	}

	oldest, latest, err := c.store.GatewayEventBounds(ctx)
	if err != nil {
		return EventPage{}, mapGatewayStoreError(op, err)
	}
	page := EventPage{OldestSeq: oldest, LatestSeq: latest}

	switch {
	case cursor == "":
		// A fresh reader starts at the oldest retained event; pruned history is
		// not a reset because no prior cursor existed.
		if oldest > 0 {
			after = oldest - 1
		}
	case oldest == 0:
		// The projection is empty. A non-empty cursor cannot be resumed, so the
		// reader must reset rather than silently skip the gap.
		page.Reset = true
		after = 0
	case after < oldest-1:
		// Retention removed events the reader had not observed.
		page.Reset = true
		after = oldest - 1
	case after > latest:
		// The log no longer reaches the reader's position (restored or replaced
		// database). Treat it as a reset instead of skipping unknown history.
		page.Reset = true
		after = latest
	}

	events, err := c.store.GatewayEventsAfter(ctx, after, sessionKey, limit+1)
	if err != nil {
		return EventPage{}, mapGatewayStoreError(op, err)
	}
	if len(events) > limit {
		page.HasMore = true
		events = events[:limit]
	}
	page.Events = events
	if len(events) > 0 {
		page.Cursor = FormatEventCursor(events[len(events)-1].Seq)
		return page, nil
	}
	switch {
	case page.Reset:
		// The reset position is the new resumable point.
		page.Cursor = FormatEventCursor(after)
	case cursor != "":
		page.Cursor = cursor
	case oldest > 0:
		page.Cursor = FormatEventCursor(oldest - 1)
	default:
		page.Cursor = ""
	}
	return page, nil
}

// Prune applies the documented retention policy to the projection: events older
// than retention are deleted first, then the oldest rows are trimmed until at
// most maxRows remain. maxRows <= 0 disables the row cap.
func (c *EventCursor) Prune(ctx context.Context, now time.Time, retention time.Duration, maxRows int) (int64, error) {
	const op = "gateway.event_cursor.prune"
	if c == nil || c.store == nil {
		return 0, NewError(ErrorCodeInternal, op, "event cursor is not initialized")
	}
	if retention <= 0 {
		return 0, NewError(ErrorCodeInternal, op, "event retention must be positive")
	}
	if maxRows < 0 {
		return 0, NewError(ErrorCodeInternal, op, "event row cap must not be negative")
	}
	if now.IsZero() {
		now = time.Now()
	}
	deleted, err := c.store.PruneGatewayEvents(ctx, now.UTC().Add(-retention), maxRows)
	if err != nil {
		return 0, mapGatewayStoreError(op, err)
	}
	return deleted, nil
}
