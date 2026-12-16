package kernel

import (
	"testing"
	"time"

	"shelton/internal/config"
)

func TestSettingsSnapshotIsDeeplyImmutable(t *testing.T) {
	cfg := config.Defaults(config.Paths{})
	cfg.Logging.Level = "info"
	env := map[string]string{"KEY": "one"}
	snapshot := NewSettings(&cfg, env, 1, time.Now(), time.Now())
	store := NewSettingsStore(snapshot)
	// Mutating the original inputs must not affect the published snapshot.
	cfg.Logging.Level = "debug"
	env["KEY"] = "two"
	got := store.Current().Config()
	if got.Logging.Level != "info" {
		t.Fatalf("level = %q, want info", got.Logging.Level)
	}
	if store.Current().Env()["KEY"] != "one" {
		t.Fatalf("env = %v, want one", store.Current().Env())
	}
	// Mutating a returned clone must not affect the snapshot either.
	got.Logging.Level = "error"
	if store.Current().Config().Logging.Level != "info" {
		t.Fatal("returned config mutated the snapshot")
	}
}

func TestReadConfigAvoidsCloneForInternalPaths(t *testing.T) {
	cfg := config.Defaults(config.Paths{})
	snapshot := NewSettings(&cfg, nil, 1, time.Now(), time.Now())
	if snapshot.ReadConfig() != snapshot.ReadConfig() {
		t.Fatal("ReadConfig unexpectedly returned distinct clones")
	}
	if snapshot.ReadConfig() == snapshot.Config() {
		t.Fatal("public Config returned the internal snapshot instead of a clone")
	}
}
