package agentops

import (
	"context"
	"testing"
	"time"

	"shelton/internal/tool"
)

type memMeta struct{ values map[string]string }

func (m *memMeta) StateMeta(_ context.Context, key string) (string, bool, error) {
	v, ok := m.values[key]
	return v, ok, nil
}
func (m *memMeta) SetStateMeta(_ context.Context, key, value string) error {
	if m.values == nil {
		m.values = map[string]string{}
	}
	m.values[key] = value
	return nil
}
func (m *memMeta) StateMetaWithPrefix(_ context.Context, prefix string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range m.values {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			out[k] = v
		}
	}
	return out, nil
}

func TestSnapshotServicePersistsMetadataAndRestoresVersion(t *testing.T) {
	ctx := context.Background()
	meta := &memMeta{}
	svc := NewSnapshotService(4)
	if err := svc.ConfigureMeta(ctx, meta, 7, time.Unix(100, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	set := &tool.Set{}
	if _, err := svc.PublishBuiltinWithServerStates(ctx, "/workspace", set, []tool.MCPServerState{{Name: "mcp-a", Status: "ok", ToolCount: 2}}); err != nil {
		t.Fatal(err)
	}
	if len(meta.values) != 1 {
		t.Fatalf("metadata not persisted: %+v", meta.values)
	}
	restarted := NewSnapshotService(4)
	if err := restarted.ConfigureMeta(ctx, meta, 8, time.Unix(200, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	snap, err := restarted.Publish(ctx, "/workspace", set, []tool.ToolSource{{Kind: "builtin", Count: 1}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Version <= 1 {
		t.Fatalf("version did not advance across restart: %d", snap.Version)
	}
}
