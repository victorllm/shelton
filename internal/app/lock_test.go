package app

import (
	"path/filepath"
	"testing"

	"shelton/internal/config"
	"shelton/internal/model"
)

func TestProfileLockExcludesSecondHolder(t *testing.T) {
	home := t.TempDir()
	paths := config.Paths{BaseHome: home, HomeDir: home, Profile: "default"}

	first, err := acquireProfileLock(paths, "test-version")
	if err != nil {
		if model.IsCode(err, model.CodeUnavailable) {
			t.Skip("profile locking is not supported on this platform")
		}
		t.Fatalf("first acquire: %v", err)
	}

	second, err := acquireProfileLock(paths, "test-version")
	if second != nil {
		_ = second.Close()
		t.Fatal("second acquire succeeded while the first lock was held")
	}
	if !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("second acquire = %v, want conflict", err)
	}
	if want := filepath.Join(home, "run", "runtime.lock"); first.Path() != want {
		t.Fatalf("lock path = %q, want %q", first.Path(), want)
	}

	if err := first.Close(); err != nil {
		t.Fatalf("close first lock: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("second close should be a no-op: %v", err)
	}

	reacquired, err := acquireProfileLock(paths, "test-version")
	if err != nil {
		t.Fatalf("reacquire after close: %v", err)
	}
	if err := reacquired.Close(); err != nil {
		t.Fatalf("close reacquired lock: %v", err)
	}
}
