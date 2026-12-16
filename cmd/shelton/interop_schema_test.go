package main

import (
	"fmt"
	"testing"

	"shelton/internal/store/sqlite"
)

// skipInteropForSchema skips historical version-interop checks when the
// current schema is newer than the last zero-migration schema (v5). Those
// binaries predate the v1.8 migration and cannot open the profile.
func skipInteropForSchema(t *testing.T) {
	t.Helper()
	latest, err := sqlite.LatestSchemaVersion()
	if err != nil {
		t.Fatalf("LatestSchemaVersion: %v", err)
	}
	if latest > 5 {
		t.Skipf("current schema %d is newer than old interop binary's schema 5", latest)
	}
}

func currentSchemaVersion(t *testing.T) int {
	t.Helper()
	latest, err := sqlite.LatestSchemaVersion()
	if err != nil {
		t.Fatalf("LatestSchemaVersion: %v", err)
	}
	return latest
}

func currentSchemaDetail(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("schema %d is current", currentSchemaVersion(t))
}
