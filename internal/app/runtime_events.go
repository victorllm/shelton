package app

import (
	"context"
	"encoding/json"
	"log/slog"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/model"
	"sync"
)

// sessionEventSink forwards runner events to the session bus and records any
// new segment ids for approval routing.
type sessionEventSink struct {
	bus     *agentevent.Bus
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
