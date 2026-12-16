package app

import (
	"context"
	"encoding/json"
	"log/slog"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/model"
	"sync"
	"time"
)

// sessionEventSink forwards runner events to the session bus and records any
// new segment ids for approval routing.
type sessionEventSink struct {
	bus     *agentevent.Bus
	runtime *Runtime
	observe func(string)
	onEvent func(model.Event)
}

// approvalEventRouter routes process-wide approval events to the event bus of
// the session that owns them. Bucket events are emitted without a session id,
// so the router remembers which bus saw the matching request.
type approvalEventRouter struct {
	logger *slog.Logger

	mu         sync.Mutex
	bySession  map[string]*agentevent.Bus
	byApproval map[string]*agentevent.Bus
	all        map[*agentevent.Bus]struct{}
}

func (r *Runtime) stampStableEventID(event *model.Event) {
	if r == nil || event == nil || (event.SessionID == "" && event.ConversationID == "") || event.StableSessionID != "" {
		return
	}
	key := event.SessionID + "\x00" + event.ConversationID
	if value, ok := r.eventStableIDs.Load(key); ok {
		event.StableSessionID, _ = value.(string)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	id, err := r.sessionStableEventID(ctx, event.SessionID, event.ConversationID)
	if err != nil || id == "" {
		return
	}
	r.eventStableIDs.Store(key, id)
	event.StableSessionID = id
}

func emitToAll(ctx context.Context, buses []*agentevent.Bus, event model.Event) {
	for _, bus := range buses {
		bus.Emit(ctx, event)
	}
}

func approvalIDFromEvent(event model.Event) string {
	if len(event.Data) == 0 {
		return ""
	}
	var payload struct {
		ApprovalID string `json:"approval_id"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return ""
	}
	return payload.ApprovalID
}
