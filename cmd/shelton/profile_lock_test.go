package main

import (
	"strings"
	"testing"

	"shelton/internal/app/ops/backup"
	"shelton/internal/config"
)

func TestSkillsMutationHonorsProfileLock(t *testing.T) {
	home := t.TempDir()
	res, err := config.Load(config.Options{Home: home})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	lock, err := backup.AcquireProfileLock(res.Paths, "test")
	if err != nil {
		t.Fatalf("AcquireProfileLock: %v", err)
	}
	defer func() { _ = lock.Close() }()

	code, _, errOut := runSkillsForTest(t, home, "install", "official/skill-authoring")
	if code != 1 {
		t.Fatalf("skills install exit = %d, want 1; stderr=%s", code, errOut)
	}
	if !strings.Contains(errOut, "already served") && !strings.Contains(errOut, "profile") {
		t.Fatalf("skills install stderr = %q, want profile lock conflict", errOut)
	}
}
