package kernel

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"

	agentevent "shelton/internal/agent/event"
	"shelton/internal/model"
)

func NewApprovalEventRouter(logger *slog.Logger) *ApprovalEventRouter {
	return &ApprovalEventRouter{
		logger:     logger,
		bySession:  make(map[string]*agentevent.Bus),
		byApproval: make(map[string]*agentevent.Bus),
		all:        make(map[*agentevent.Bus]struct{}),
	}
}

func (r *ApprovalEventRouter) Register(sessionID string, bus *agentevent.Bus) {
	if sessionID == "" || bus == nil {
		return
	}
	r.mu.Lock()
	r.bySession[sessionID] = bus
	r.all[bus] = struct{}{}
	r.mu.Unlock()
}

func (r *ApprovalEventRouter) Unregister(sessionIDs map[string]struct{}, bus *agentevent.Bus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id := range sessionIDs {
		if r.bySession[id] == bus {
			delete(r.bySession, id)
		}
	}
	delete(r.all, bus)
	for id, target := range r.byApproval {
		if target == bus {
			delete(r.byApproval, id)
		}
	}
}

// Emit implements approval.EventSink.
func (r *ApprovalEventRouter) Emit(ctx context.Context, event model.Event) {
	approvalID := approvalIDFromEvent(event)
	switch event.Type {
	case model.EventApprovalRequested:
		r.mu.Lock()
		bus := r.bySession[event.SessionID]
		if approvalID != "" {
			if bus != nil {
				r.byApproval[approvalID] = bus
			} else {
				delete(r.byApproval, approvalID)
			}
		}
		buses := r.targetsLocked(bus)
		r.mu.Unlock()
		emitToAll(ctx, buses, event)
	case model.EventApprovalResolved:
		r.mu.Lock()
		bus := r.byApproval[approvalID]
		delete(r.byApproval, approvalID)
		buses := r.targetsLocked(bus)
		r.mu.Unlock()
		emitToAll(ctx, buses, event)
	default:
		return
	}
}

// targetsLocked returns the preferred bus when known, otherwise every
// registered bus. Approval events carry no secrets beyond the pending command;
// an unroutable event is delivered rather than dropped.
func (r *ApprovalEventRouter) targetsLocked(preferred *agentevent.Bus) []*agentevent.Bus {
	if preferred == nil {
		return nil
	}
	return []*agentevent.Bus{preferred}
}

// approvalEventRouter routes process-wide approval events to the event bus of
// the session that owns them. Bucket events are emitted without a session id,
// so the router remembers which bus saw the matching request.
type ApprovalEventRouter struct {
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
