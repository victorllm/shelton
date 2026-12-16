package agentops

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"shelton/internal/tool"
)

// MetaStore is the consumer-side state_meta persistence port.
type MetaStore interface {
	StateMeta(ctx context.Context, key string) (string, bool, error)
	SetStateMeta(ctx context.Context, key, value string) error
	StateMetaWithPrefix(ctx context.Context, prefix string) (map[string]string, error)
}

const snapshotMetaPrefix = "tool_snapshot."

// SnapshotMeta is persisted in state_meta so a restart can correlate audit
// snapshot versions without a schema migration.
type SnapshotMeta struct {
	Workspace      string                         `json:"workspace"`
	Version        uint64                         `json:"version"`
	ConfigRevision uint64                         `json:"config_revision"`
	RuntimeStarted time.Time                      `json:"runtime_started_at"`
	PublishedAt    time.Time                      `json:"published_at"`
	Sources        []tool.ToolSource              `json:"sources,omitempty"`
	MCPServers     map[string]tool.MCPServerState `json:"mcp_servers,omitempty"`
}

// SnapshotService is the single owner of immutable per-workspace tool snapshots.
type SnapshotService struct {
	store          *tool.SnapshotStore
	now            func() time.Time
	meta           MetaStore
	configRevision uint64
	runtimeStarted time.Time
}

func NewSnapshotService(history int) *SnapshotService {
	return &SnapshotService{store: tool.NewSnapshotStore(history), now: func() time.Time { return time.Now().UTC() }}
}

// ConfigureMeta attaches persistence metadata and restores the monotonic version.
func (s *SnapshotService) ConfigureMeta(ctx context.Context, meta MetaStore, configRevision uint64, startedAt time.Time) error {
	if s == nil {
		return nil
	}
	s.meta = meta
	s.configRevision = configRevision
	s.runtimeStarted = startedAt
	if meta == nil {
		return nil
	}
	entries, err := meta.StateMetaWithPrefix(ctx, snapshotMetaPrefix)
	if err != nil {
		return err
	}
	var maxVersion uint64
	for key, raw := range entries {
		var record SnapshotMeta
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			return fmt.Errorf("decode %s: %w", key, err)
		}
		if record.Version > maxVersion {
			maxVersion = record.Version
		}
	}
	s.store.SetNext(maxVersion)
	return nil
}

func snapshotKey(workspace string) string {
	return snapshotMetaPrefix + strings.TrimSpace(workspace)
}

func (s *SnapshotService) persist(ctx context.Context, snapshot *tool.ToolSnapshot) error {
	if s == nil || s.meta == nil || snapshot == nil {
		return nil
	}
	record := SnapshotMeta{
		Workspace: snapshot.Workspace, Version: snapshot.Version,
		ConfigRevision: s.configRevision, RuntimeStarted: s.runtimeStarted,
		PublishedAt: snapshot.CreatedAt, Sources: snapshot.Sources,
		MCPServers: snapshot.MCPServers,
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return s.meta.SetStateMeta(ctx, snapshotKey(snapshot.Workspace), string(raw))
}

func (s *SnapshotService) Publish(ctx context.Context, workspace string, set *tool.Set,
	sources []tool.ToolSource, mcpStates map[string]tool.MCPServerState,
) (*tool.ToolSnapshot, error) {
	snapshot, err := s.store.Publish(workspace, set, sources, mcpStates)
	if err != nil {
		return nil, err
	}
	if err := s.persist(ctx, snapshot); err != nil {
		return nil, err
	}
	return snapshot, nil
}

func (s *SnapshotService) Current(workspace string) *tool.ToolSnapshot {
	return s.store.Current(workspace)
}

// PublishBuiltinWithServerStates publishes one snapshot using explicit MCP
// server metadata supplied by the MCP manager/reload result.
func (s *SnapshotService) PublishBuiltinWithServerStates(ctx context.Context, workspace string, set *tool.Set,
	serverStates []tool.MCPServerState,
) (*tool.ToolSnapshot, error) {
	sources := []tool.ToolSource{{Kind: "builtin", Count: len(set.Names())}}
	var totalMCP int
	mcpStates := make(map[string]tool.MCPServerState, len(serverStates))
	for _, state := range serverStates {
		totalMCP += state.ToolCount
		mcpStates[state.Name] = state
	}
	if totalMCP > 0 {
		sources = append(sources, tool.ToolSource{Kind: "mcp", Count: totalMCP})
	}
	if len(mcpStates) == 0 {
		mcpStates = nil
	}
	return s.Publish(ctx, workspace, set, sources, mcpStates)
}
