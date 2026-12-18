package kernel

import (
	"sync"
	"sync/atomic"
	"time"

	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/approval"
	"shelton/internal/model"
	"shelton/internal/session"
)

// SessionRuntimeState owns the concurrent per-session state previously embedded
// directly in app.runtimeSession.
type SessionRuntimeState struct {
	mu sync.Mutex

	modelSpec            string
	key                  string
	conversationID       string
	sessionIDs           map[string]struct{}
	current              string
	closed               bool
	lastUsed             time.Time
	lastTurnStatus       string
	lastTurnUsage        model.Usage
	lastTurnAt           time.Time
	toolVersion          uint64
	toolsStale           bool
	backgroundCompacting atomic.Bool
	switching            atomic.Bool
	workspace            string
	watchDone            chan struct{}
	events               *agentevent.Bus
	runner               *agent.Runner
	actor                *session.Actor
	lifecycle            sync.RWMutex
	stack                ToolStackHandle
}

func NewSessionRuntimeState(sessionID, modelSpec string) *SessionRuntimeState {
	state := &SessionRuntimeState{
		modelSpec:  modelSpec,
		sessionIDs: make(map[string]struct{}),
		lastUsed:   time.Now().UTC(),
		watchDone:  make(chan struct{}),
	}
	if sessionID != "" {
		state.sessionIDs[sessionID] = struct{}{}
		state.current = sessionID
	}
	return state
}

func (s *SessionRuntimeState) CurrentModel() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.modelSpec
}

func (s *SessionRuntimeState) SetModel(modelSpec string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.modelSpec = modelSpec
	s.mu.Unlock()
}

func (s *SessionRuntimeState) ObserveTurnEvent(event model.Event) {
	if s == nil || event.Type != model.EventTurnFinished {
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

// ObserveSessionID records a newly observed segment and reports whether it is
// new so the caller can register its approval route.
func (s *SessionRuntimeState) ObserveSessionID(sessionID string) bool {
	if s == nil || sessionID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if _, known := s.sessionIDs[sessionID]; known {
		return false
	}
	s.sessionIDs[sessionID] = struct{}{}
	s.current = sessionID
	return true
}

func (s *SessionRuntimeState) IsClosed() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *SessionRuntimeState) CurrentSessionID() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (s *SessionRuntimeState) KnownSessionIDs() map[string]struct{} {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	known := make(map[string]struct{}, len(s.sessionIDs))
	for id := range s.sessionIDs {
		known[id] = struct{}{}
	}
	return known
}

func (s *SessionRuntimeState) HasSessionID(id string) bool {
	if s == nil || id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.sessionIDs[id]
	return ok
}

func (s *SessionRuntimeState) HasAnySessionID(ids map[string]struct{}) bool {
	if s == nil || len(ids) == 0 {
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

func (s *SessionRuntimeState) PendingApprovalViews(all []approval.Request) []PendingApprovalView {
	if s == nil {
		return nil
	}
	known := s.KnownSessionIDs()
	out := make([]PendingApprovalView, 0, len(all))
	for _, request := range all {
		if _, ok := known[request.SessionID]; !ok {
			continue
		}
		out = append(out, PendingApprovalView{ID: request.ID, ToolName: request.ToolName, Command: request.Command})
	}
	return out
}

func (s *SessionRuntimeState) LastUsed() time.Time {
	if s == nil {
		return time.Time{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastUsed
}

func (s *SessionRuntimeState) Touch(at time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.lastUsed = at
	s.mu.Unlock()
}

func (s *SessionRuntimeState) SetToolsStale(stale bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.toolsStale = stale
	s.mu.Unlock()
}

func (s *SessionRuntimeState) ToolsStale() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.toolsStale
}

func (s *SessionRuntimeState) SetToolVersion(version uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.toolVersion = version
	s.mu.Unlock()
}

func (s *SessionRuntimeState) ToolVersion() uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.toolVersion
}

// BudgetSnapshot exposes the last terminal turn observation for budget views.
func (s *SessionRuntimeState) BudgetSnapshot() (current, status string, at time.Time, usage model.Usage) {
	if s == nil {
		return "", "", time.Time{}, model.Usage{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current, s.lastTurnStatus, s.lastTurnAt, s.lastTurnUsage
}

func (s *SessionRuntimeState) BeginClose() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

// TryBeginBackgroundCompaction claims the per-session background compactor.
func (s *SessionRuntimeState) TryBeginBackgroundCompaction() bool {
	return s != nil && s.backgroundCompacting.CompareAndSwap(false, true)
}

func (s *SessionRuntimeState) EndBackgroundCompaction() {
	if s != nil {
		s.backgroundCompacting.Store(false)
	}
}

func (s *SessionRuntimeState) IsSwitching() bool {
	return s != nil && s.switching.Load()
}

func (s *SessionRuntimeState) SetSwitching(value bool) {
	if s != nil {
		s.switching.Store(value)
	}
}

func (s *SessionRuntimeState) Workspace() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workspace
}

func (s *SessionRuntimeState) SetWorkspace(workspace string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.workspace = workspace
	s.mu.Unlock()
}

func (s *SessionRuntimeState) WatchDoneChan() chan struct{} {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.watchDone
}

func (s *SessionRuntimeState) Key() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.key
}

func (s *SessionRuntimeState) ConversationID() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conversationID
}

func (s *SessionRuntimeState) SetIdentity(key, conversationID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.key = key
	s.conversationID = conversationID
	s.mu.Unlock()
}

func (s *SessionRuntimeState) Events() *agentevent.Bus {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.events
}

func (s *SessionRuntimeState) SetEvents(events *agentevent.Bus) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.events = events
	s.mu.Unlock()
}

func (s *SessionRuntimeState) Runner() *agent.Runner {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runner
}

func (s *SessionRuntimeState) SetRunner(runner *agent.Runner) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.runner = runner
	s.mu.Unlock()
}

func (s *SessionRuntimeState) Actor() *session.Actor {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.actor
}

func (s *SessionRuntimeState) SetActor(actor *session.Actor) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.actor = actor
	s.mu.Unlock()
}

func (s *SessionRuntimeState) RLock() {
	if s != nil {
		s.lifecycle.RLock()
	}
}
func (s *SessionRuntimeState) RUnlock() {
	if s != nil {
		s.lifecycle.RUnlock()
	}
}
func (s *SessionRuntimeState) Lock() {
	if s != nil {
		s.lifecycle.Lock()
	}
}
func (s *SessionRuntimeState) Unlock() {
	if s != nil {
		s.lifecycle.Unlock()
	}
}

func (s *SessionRuntimeState) Stack() ToolStackHandle {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stack
}

func (s *SessionRuntimeState) SetStack(stack ToolStackHandle) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stack = stack
	s.mu.Unlock()
}
