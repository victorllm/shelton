package app

import (
	"context"
	"shelton/internal/agent"
	"shelton/internal/app/agentops"
	"shelton/internal/approval"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/store/sqlite"
	"strings"
	"time"
)

// currentModel returns the model the session's runner is configured with.
func (s *runtimeSession) currentModel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.modelSpec
}

func (s *runtimeSession) setModel(modelSpec string) {
	s.mu.Lock()
	s.modelSpec = modelSpec
	s.mu.Unlock()
}

// newRunner builds a replacement runner with the given model, same event
// wiring, tools and workspace as the current one. The caller holds the
// lifecycle write lock.
func (s *runtimeSession) newRunner(modelSpec string) (*agent.Runner, error) {
	if s.stack == nil {
		return nil, model.NewError(model.CodeConflict, "app.runtime.model",
			"session tools are no longer available")
	}
	sink := &sessionEventSink{runtime: s.runtime, bus: s.events, observe: s.observeEventSession, onEvent: s.observeTurnEvent}
	return s.runtime.buildRunner(modelSpec, &turnStateSink{
		next:   sink,
		store:  s.runtime.store,
		logger: s.runtime.logger,
		turns:  s.runtime.turnCounters,
	}, s.workspace, s.stack.set)
}

func (s *runtimeSession) watch() {
	defer close(s.watchDone)
	for outcome := range s.actor.Outcomes() {
		if outcome.Turn.SessionID != "" {
			s.adopt(outcome.Turn.SessionID, true)
		}
		if outcome.Err != nil {
			if !model.IsCode(outcome.Err, model.CodeCanceled) {
				s.runtime.logger.Warn("session turn failed",
					observability.Component("app.runtime"),
					observability.SessionID(outcome.Turn.SessionID),
					observability.Err(outcome.Err))
			}
			continue
		}
		s.runtime.noteCuratorActivity(outcome.Turn.SessionID)
		if s.runtime.titles != nil &&
			outcome.Turn.Status == agent.TurnStatusCompleted &&
			strings.TrimSpace(outcome.Turn.Message.Text()) != "" {
			sessionID := outcome.Turn.SessionID
			if sessionID == "" {
				sessionID = s.currentSessionID()
			}
			s.runtime.titles.Schedule(s.conversationID, sessionID, outcome.Turn.TurnID, s.emitTitleEvent)
		}
		if outcome.Turn.Status == agent.TurnStatusCompleted {
			s.runtime.scheduleBackgroundCompact(s)
		}
	}
}

// emitTitleEvent forwards title-generated budget events through the same
// session bus and audit pipeline as turn events.
func (s *runtimeSession) emitTitleEvent(event model.Event) {
	sink := &agentops.AuditEventSink{
		Next:  &sessionEventSink{runtime: s.runtime, bus: s.events, observe: s.observeEventSession},
		Audit: s.runtime.audit,
	}
	sink.Emit(context.Background(), event)
}

// observeTurnEvent retains the latest terminal turn usage and status for
// /budget. It only copies numeric fields and the fixed status enum.
func (s *runtimeSession) observeTurnEvent(event model.Event) {
	if event.Type != model.EventTurnFinished {
		return
	}
	s.mu.Lock()
	s.lastTurnStatus = event.Status
	s.lastTurnAt = event.At
	if event.Usage != nil {
		s.lastTurnUsage = *event.Usage
	}
	s.mu.Unlock()
}

// observeEventSession registers a segment id seen in an event. Compression can
// switch the segment mid-turn; approval events must already be routable before
// the turn outcome arrives.
func (s *runtimeSession) observeEventSession(sessionID string) {
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if _, known := s.sessionIDs[sessionID]; known {
		s.mu.Unlock()
		return
	}
	s.sessionIDs[sessionID] = struct{}{}
	s.current = sessionID
	s.mu.Unlock()
	s.runtime.approvalEvents.register(sessionID, s.events)
}

// adopt records a completed turn's active segment and rebinds the key when the
// conversation moved to a compressed child.
func (s *runtimeSession) adopt(sessionID string, rebind bool) {
	if sessionID == "" {
		return
	}
	s.observeEventSession(sessionID)
	if !rebind {
		return
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed || !s.isCurrent() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), runtimeBindTimeout)
	defer cancel()
	if err := s.runtime.store.BindSession(ctx, sqlite.Binding{
		SessionKey:      s.key,
		ConversationID:  s.conversationID,
		ActiveSessionID: sessionID,
		UpdatedAt:       time.Now().UTC(),
	}); err != nil {
		s.runtime.logger.Warn("refresh session binding",
			observability.Component("app.runtime"),
			observability.SessionID(sessionID),
			observability.Err(err))
	}
}

func (s *runtimeSession) isCurrent() bool {
	s.runtime.mu.Lock()
	defer s.runtime.mu.Unlock()
	return !s.runtime.closed && s.runtime.sessions[s.key] == s
}

func (s *runtimeSession) currentSessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

// knownSessionIDs returns every segment observed for this session key.
func (s *runtimeSession) knownSessionIDs() map[string]struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	known := make(map[string]struct{}, len(s.sessionIDs))
	for id := range s.sessionIDs {
		known[id] = struct{}{}
	}
	return known
}

func (s *runtimeSession) hasSessionID(id string) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.sessionIDs[id]
	return ok
}

// hasAnySessionID reports whether any of ids belongs to this session key.
func (s *runtimeSession) hasAnySessionID(ids map[string]struct{}) bool {
	if len(ids) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range ids {
		if _, ok := s.sessionIDs[id]; ok {
			return true
		}
	}
	return false
}

func (s *runtimeSession) pendingApprovals(all []approval.Request) []localapi.PendingApproval {
	known := s.knownSessionIDs()
	pending := make([]localapi.PendingApproval, 0, len(all))
	for _, request := range all {
		if _, ok := known[request.SessionID]; !ok {
			continue
		}
		pending = append(pending, localapi.PendingApproval{
			ID:       request.ID,
			ToolName: request.ToolName,
			Command:  request.Command,
		})
	}
	return pending
}

// beginClose prevents binding refreshes from a session being replaced.
func (s *runtimeSession) beginClose() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

// isClosed reports whether the session has started closing. Operations that
// already hold a pointer must re-check after taking the lifecycle lock: a
// delete or /new may have replaced the session while they waited.
func (s *runtimeSession) isClosed() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// close stops the actor, then tears down the event bus and approval routes and
// releases the session's workspace stack.
func (s *runtimeSession) close(ctx context.Context) error {
	s.beginClose()
	var closeErr error
	if s.actor != nil {
		if err := s.actor.Close(ctx); err != nil {
			closeErr = err
		}
	}
	s.runtime.approvalEvents.unregister(s.knownSessionIDs(), s.events)
	if s.events != nil {
		s.events.Close()
	}
	select {
	case <-s.watchDone:
	case <-ctx.Done():
	}
	s.runtime.releaseWorkspaceStack(s.stack)
	s.stack = nil
	return closeErr
}
