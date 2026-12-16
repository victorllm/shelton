package tool

import (
	"errors"
	"sync"
	"time"
)

// ToolSource describes where tools in a snapshot came from.
type ToolSource struct {
	Kind  string `json:"kind"`
	Name  string `json:"name,omitempty"`
	Count int    `json:"count,omitempty"`
}

// MCPServerState reports one MCP server's contribution to a snapshot.
type MCPServerState struct {
	Name          string    `json:"name"`
	Status        string    `json:"status"`
	ToolCount     int       `json:"tool_count"`
	ErrorSummary  string    `json:"error_summary,omitempty"`
	LastSuccessAt time.Time `json:"last_success_at,omitempty"`
}

// ToolSnapshot is an immutable, versioned tool set for one workspace.
type ToolSnapshot struct {
	Version    uint64                    `json:"version"`
	Workspace  string                    `json:"workspace"`
	Set        *Set                      `json:"-"`
	Sources    []ToolSource              `json:"sources,omitempty"`
	MCPServers map[string]MCPServerState `json:"mcp_servers,omitempty"`
	CreatedAt  time.Time                 `json:"created_at"`
}

// SnapshotStore publishes immutable tool snapshots atomically per workspace.
type SnapshotStore struct {
	mu      sync.Mutex
	next    uint64
	current map[string]*ToolSnapshot
	history map[string][]*ToolSnapshot
	maxKeep int
}

// NewSnapshotStore creates a store retaining at most maxKeep history entries
// per workspace. Zero selects 8.
func NewSnapshotStore(maxKeep int) *SnapshotStore {
	if maxKeep <= 0 {
		maxKeep = 8
	}
	return &SnapshotStore{
		current: make(map[string]*ToolSnapshot),
		history: make(map[string][]*ToolSnapshot),
		maxKeep: maxKeep,
	}
}

// Publish creates a new version and atomically replaces current for workspace.
func (s *SnapshotStore) Publish(workspace string, set *Set, sources []ToolSource,
	mcp map[string]MCPServerState,
) (*ToolSnapshot, error) {
	if s == nil {
		return nil, errors.New("tool.snapshot: store is nil")
	}
	if set == nil {
		return nil, errors.New("tool.snapshot: set is nil")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		s.current = make(map[string]*ToolSnapshot)
		s.history = make(map[string][]*ToolSnapshot)
	}
	s.next++
	snapshot := &ToolSnapshot{
		Version: s.next, Workspace: workspace, Set: set,
		Sources:    append([]ToolSource(nil), sources...),
		MCPServers: cloneMCPStates(mcp),
		CreatedAt:  time.Now().UTC(),
	}
	s.current[workspace] = snapshot
	history := append(s.history[workspace], snapshot)
	if len(history) > s.maxKeep {
		history = history[len(history)-s.maxKeep:]
	}
	s.history[workspace] = history
	return snapshot, nil
}

// Current returns the current snapshot for workspace.
// SetNext advances the version counter after restoring persisted metadata.
func (s *SnapshotStore) SetNext(next uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if next > s.next {
		s.next = next
	}
}

func (s *SnapshotStore) Current(workspace string) *ToolSnapshot {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current[workspace]
}

// History returns snapshots from oldest to newest (bounded).
func (s *SnapshotStore) History(workspace string) []*ToolSnapshot {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*ToolSnapshot(nil), s.history[workspace]...)
}

func cloneMCPStates(source map[string]MCPServerState) map[string]MCPServerState {
	if len(source) == 0 {
		return nil
	}
	out := make(map[string]MCPServerState, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}
