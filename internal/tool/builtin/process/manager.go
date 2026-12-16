// Package process provides the process tool and an in-memory registry for
// background commands started by terminal(background=true).
package process

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"shelton/internal/approval"
	"shelton/internal/env"
)

// DefaultMaxProcesses bounds retained process records, including completed
// ones. Older completed records are evicted first.
const DefaultMaxProcesses = 64

var (
	// ErrNotFound reports an unknown process identifier.
	ErrNotFound = errors.New("process not found")
	// ErrLimit reports that the process registry is full of running processes.
	ErrLimit = errors.New("process limit reached")
	// ErrClosed reports that the manager has been closed and no longer accepts
	// new processes.
	ErrClosed = errors.New("process manager closed")
	// ErrOwnerRequired reports that production managers require session scope.
	ErrOwnerRequired = errors.New("process session owner is required")
)

// ManagerOptions configures a process Manager.
type ManagerOptions struct {
	MaxProcesses int
	// RequireOwner rejects calls without an explicit session owner, preventing
	// unscoped tools from listing or signalling another session's processes.
	RequireOwner bool
}

// Status is one process snapshot. Output is only populated by Log, Wait and
// Kill operations.
type Status struct {
	ID        string
	Command   string
	PID       int
	Running   bool
	ExitCode  int
	StartedAt time.Time
	Duration  time.Duration
	Stdout    string
	Stderr    string
	Truncated bool
}

type record struct {
	id         string
	owner      string
	command    string
	handle     env.ProcessHandle
	started    time.Time
	finishedAt time.Time
}

// Manager tracks background processes in memory. It is safe for concurrent
// use. Persistence across restarts is a later milestone.
type Manager struct {
	mu           sync.Mutex
	records      map[string]*record
	next         uint64
	starting     int
	max          int
	closed       bool
	requireOwner bool
}

// NewManager creates an empty manager.
func NewManager(options ManagerOptions) *Manager {
	max := options.MaxProcesses
	if max <= 0 {
		max = DefaultMaxProcesses
	}
	return &Manager{
		records:      make(map[string]*record),
		max:          max,
		requireOwner: options.RequireOwner,
	}
}

// Start launches a background process and returns its initial status.
func (m *Manager) Start(ctx context.Context, environment env.Environment, spec env.ExecSpec) (Status, error) {
	if ctx == nil {
		return Status{}, errors.New("process start: context is nil")
	}
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	if environment == nil {
		return Status{}, errors.New("process start: environment is nil")
	}

	owner := strings.TrimSpace(approval.SessionFromContext(ctx))
	if m.requireOwner && owner == "" {
		return Status{}, ErrOwnerRequired
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Status{}, ErrClosed
	}
	m.pruneLocked()
	if len(m.records)+m.starting >= m.max {
		m.mu.Unlock()
		return Status{}, fmt.Errorf("%w (limit %d)", ErrLimit, m.max)
	}
	m.starting++
	m.next++
	id := fmt.Sprintf("proc-%d", m.next)
	m.mu.Unlock()

	handle, err := environment.Start(ctx, spec)
	m.mu.Lock()
	m.starting--
	if err == nil && handle == nil {
		err = errors.New("process start: environment returned a nil handle")
	}
	if err != nil {
		m.mu.Unlock()
		return Status{}, err
	}
	if m.closed {
		m.mu.Unlock()
		_ = handle.Kill()
		return Status{}, ErrClosed
	}
	started := time.Now()
	item := &record{id: id, owner: owner, command: spec.Command, handle: handle, started: started}
	m.records[id] = item
	status := m.statusLocked(item, false)
	m.mu.Unlock()

	go m.watch(item)
	return status, nil
}

// List returns all retained processes sorted by start time.
func (m *Manager) List(ctx context.Context) ([]Status, error) {
	if ctx == nil {
		return nil, errors.New("process list: context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sessionID := strings.TrimSpace(approval.SessionFromContext(ctx))
	if m.requireOwner && sessionID == "" {
		return nil, ErrOwnerRequired
	}
	m.mu.Lock()
	items := make([]Status, 0, len(m.records))
	for _, item := range m.records {
		if sessionID != "" && item.owner != sessionID {
			continue
		}
		items = append(items, m.statusLocked(item, false))
	}
	m.mu.Unlock()
	sort.Slice(items, func(i, j int) bool {
		if items[i].StartedAt.Equal(items[j].StartedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].StartedAt.Before(items[j].StartedAt)
	})
	return items, nil
}

// Poll returns metadata without output.
func (m *Manager) Poll(ctx context.Context, id string) (Status, error) {
	item, err := m.lookup(ctx, id)
	if err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	status := m.statusLocked(item, false)
	m.mu.Unlock()
	return status, nil
}

// Log returns metadata plus the bounded output captured so far.
func (m *Manager) Log(ctx context.Context, id string) (Status, error) {
	item, err := m.lookup(ctx, id)
	if err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	status := m.statusLocked(item, true)
	m.mu.Unlock()
	return status, nil
}

// Wait blocks until the process exits or ctx is done. On success the returned
// status includes captured output.
func (m *Manager) Wait(ctx context.Context, id string) (Status, error) {
	item, err := m.lookup(ctx, id)
	if err != nil {
		return Status{}, err
	}
	select {
	case <-item.handle.Done():
		m.mu.Lock()
		status := m.statusLocked(item, true)
		m.mu.Unlock()
		return status, nil
	case <-ctx.Done():
		m.mu.Lock()
		status := m.statusLocked(item, false)
		m.mu.Unlock()
		return status, ctx.Err()
	}
}

// Kill terminates a process group and waits for the direct child to exit.
func (m *Manager) Kill(ctx context.Context, id string) (Status, error) {
	item, err := m.lookup(ctx, id)
	if err != nil {
		return Status{}, err
	}
	if isDone(item.handle) {
		m.mu.Lock()
		status := m.statusLocked(item, true)
		m.mu.Unlock()
		return status, nil
	}
	if err := item.handle.Kill(); err != nil {
		m.mu.Lock()
		status := m.statusLocked(item, false)
		m.mu.Unlock()
		return status, err
	}
	select {
	case <-item.handle.Done():
		m.mu.Lock()
		status := m.statusLocked(item, true)
		m.mu.Unlock()
		return status, nil
	case <-ctx.Done():
		m.mu.Lock()
		status := m.statusLocked(item, false)
		m.mu.Unlock()
		return status, ctx.Err()
	}
}

// Close kills every running process. Completed records remain for inspection.
func (m *Manager) Close(ctx context.Context) error {
	if ctx == nil {
		return errors.New("process close: context is nil")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	items := make([]*record, 0, len(m.records))
	for _, item := range m.records {
		items = append(items, item)
	}
	m.mu.Unlock()

	var firstErr error
	for _, item := range items {
		if isDone(item.handle) {
			continue
		}
		if err := item.handle.Kill(); err != nil && firstErr == nil {
			firstErr = err
		}
		select {
		case <-item.handle.Done():
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return firstErr
}

// Len reports the number of retained process records.
func (m *Manager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.records)
}

// CloseSession terminates and removes every process owned by sessionID. It is
// used when a session closes or is evicted from the runtime cache; processes
// owned by other sessions sharing the same workspace stack are untouched.
func (m *Manager) CloseSession(ctx context.Context, sessionID string) error {
	if ctx == nil {
		return errors.New("process close_session: context is nil")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	items := make([]*record, 0)
	for id, item := range m.records {
		if item.owner == sessionID {
			items = append(items, item)
			delete(m.records, id)
		}
	}
	m.mu.Unlock()
	var firstErr error
	for _, item := range items {
		if isDone(item.handle) {
			continue
		}
		if err := item.handle.Kill(); err != nil && firstErr == nil {
			firstErr = err
		}
		select {
		case <-item.handle.Done():
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return firstErr
}

func (m *Manager) lookup(ctx context.Context, id string) (*record, error) {
	if ctx == nil {
		return nil, errors.New("process lookup: context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sessionID := strings.TrimSpace(approval.SessionFromContext(ctx))
	if m.requireOwner && sessionID == "" {
		return nil, ErrOwnerRequired
	}
	m.mu.Lock()
	item, ok := m.records[id]
	if ok && sessionID != "" && item.owner != sessionID {
		ok = false
	}
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	return item, nil
}

func (m *Manager) watch(item *record) {
	<-item.handle.Done()
	m.mu.Lock()
	if item.finishedAt.IsZero() {
		item.finishedAt = time.Now()
	}
	m.mu.Unlock()
}

// statusLocked must be called with m.mu held.
func (m *Manager) statusLocked(item *record, withOutput bool) Status {
	running := !isDone(item.handle)
	exitCode := -1
	if !running {
		exitCode = item.handle.ExitCode()
	}
	end := time.Now()
	if !item.finishedAt.IsZero() {
		end = item.finishedAt
	}
	status := Status{
		ID:        item.id,
		Command:   item.command,
		PID:       item.handle.PID(),
		Running:   running,
		ExitCode:  exitCode,
		StartedAt: item.started,
		Duration:  end.Sub(item.started),
	}
	if withOutput {
		output := item.handle.Output()
		status.Stdout = output.Stdout
		status.Stderr = output.Stderr
		status.Truncated = output.Truncated
	}
	return status
}

func (m *Manager) pruneLocked() {
	for len(m.records)+m.starting >= m.max {
		id := m.oldestCompletedLocked()
		if id == "" {
			return
		}
		delete(m.records, id)
	}
}

func (m *Manager) oldestCompletedLocked() string {
	oldest := ""
	var oldestAt time.Time
	for id, item := range m.records {
		if !isDone(item.handle) {
			continue
		}
		if oldest == "" || item.started.Before(oldestAt) ||
			(item.started.Equal(oldestAt) && id < oldest) {
			oldest = id
			oldestAt = item.started
		}
	}
	return oldest
}

func isDone(handle env.ProcessHandle) bool {
	select {
	case <-handle.Done():
		return true
	default:
		return false
	}
}
