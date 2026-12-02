package sqlite

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
)

func testGatewayID(prefix string, fill byte) string {
	return prefix + strings.Repeat(string([]byte{fill}), 32)
}

func testGatewayTime() time.Time {
	return time.Unix(1_800_000_000, 0).UTC()
}

func testPrincipal(fill byte, channel, externalID string) model.GatewayPrincipal {
	return model.GatewayPrincipal{
		ID:          testGatewayID("gwp_", fill),
		Kind:        model.GatewayPrincipalExternalUser,
		Channel:     channel,
		ExternalID:  externalID,
		DisplayName: "Alice",
		Trust:       model.GatewayTrustPaired,
		Scopes:      []string{"session:default"},
		Status:      model.GatewayPrincipalActive,
		CreatedAt:   testGatewayTime(),
		LastSeenAt:  testGatewayTime(),
	}
}

func testBinding(fill byte, principalID, sessionKey string) model.GatewayBinding {
	return model.GatewayBinding{
		ID:           testGatewayID("gwb_", fill),
		Channel:      "telegram",
		PeerID:       "100",
		PrincipalID:  principalID,
		SessionKey:   sessionKey,
		AgentProfile: "default",
		Mode:         model.GatewayBindingIsolated,
		Status:       model.GatewayBindingActive,
		CreatedAt:    testGatewayTime(),
		LastSeenAt:   testGatewayTime(),
	}
}

func TestGatewayMigrationUpgradesExistingDatabase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")

	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	var upToV4 []migration
	for _, m := range migrations {
		if m.version <= 4 {
			upToV4 = append(upToV4, m)
		}
	}
	if len(upToV4) != 4 {
		t.Fatalf("v4 migration set has %d migrations, want 4", len(upToV4))
	}

	db, err := sql.Open(driverName, dataSourceName(path))
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}
	if _, err := ensureSchemaVersion(ctx, db); err != nil {
		t.Fatalf("ensure schema version: %v", err)
	}
	if _, err := applyMigrations(ctx, db, path, upToV4, 0); err != nil {
		t.Fatalf("apply v4 migrations: %v", err)
	}
	const (
		conversationID = "conv-existing"
		sessionID      = "sess-existing"
		sessionKey     = "gw:telegram:private:100"
	)
	now := testGatewayTime().Unix()
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO conversations(id, kind, title, created_at, updated_at) VALUES(?, 'cli', 'before', ?, ?)`,
			[]any{conversationID, now, now}},
		{`INSERT INTO sessions(id, conversation_id, source, status, started_at) VALUES(?, ?, 'cli', 'active', ?)`,
			[]any{sessionID, conversationID, now}},
		{`INSERT INTO session_bindings(session_key, conversation_id, active_session_id, updated_at) VALUES(?, ?, ?, ?)`,
			[]any{sessionKey, conversationID, sessionID, now}},
		{`INSERT INTO messages(conversation_id, session_id, seq, role, content, created_at) VALUES(?, ?, 1, 'user', ?, ?)`,
			[]any{conversationID, sessionID, `[{"type":"text","text":"before upgrade"}]`, now}},
	}
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatalf("seed v4 database: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw database: %v", err)
	}

	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open upgraded store: %v", err)
	}
	defer func() { _ = store.Close() }()

	version, err := store.schemaVersion(ctx)
	if err != nil {
		t.Fatalf("schema version: %v", err)
	}
	latest, err := LatestSchemaVersion()
	if err != nil {
		t.Fatalf("latest schema version: %v", err)
	}
	if version != latest || version != 5 {
		t.Errorf("schema version = %d, want %d (latest %d)", version, 5, latest)
	}
	backups, err := filepath.Glob(filepath.Join(dir, "state.db.bak-v4-*"))
	if err != nil {
		t.Fatalf("glob backups: %v", err)
	}
	if len(backups) != 1 {
		t.Fatalf("pre-migration backups = %v, want exactly one v4 backup", backups)
	}
	if runtimePerm(t, backups[0]) != 0o600 {
		t.Errorf("backup permissions are not 0600")
	}
	backup, err := sql.Open(driverName, dataSourceName(backups[0]))
	if err != nil {
		t.Fatalf("open pre-migration backup: %v", err)
	}
	var backupVersion int
	if err := backup.QueryRowContext(ctx,
		`SELECT version FROM schema_version`).Scan(&backupVersion); err != nil {
		_ = backup.Close()
		t.Fatalf("read backup version: %v", err)
	}
	if backupVersion != 4 {
		t.Errorf("backup schema version = %d, want 4", backupVersion)
	}
	var backupSession string
	if err := backup.QueryRowContext(ctx,
		`SELECT active_session_id FROM session_bindings WHERE session_key = ?`,
		sessionKey).Scan(&backupSession); err != nil {
		_ = backup.Close()
		t.Fatalf("read backup session binding: %v", err)
	}
	if backupSession != sessionID {
		t.Errorf("backup active session = %q, want %q", backupSession, sessionID)
	}
	if err := backup.Close(); err != nil {
		t.Fatalf("close pre-migration backup: %v", err)
	}

	binding, err := store.Binding(ctx, sessionKey)
	if err != nil {
		t.Fatalf("canonical session binding before upgrade is unreadable: %v", err)
	}
	if binding.ActiveSessionID != sessionID {
		t.Errorf("active session = %q, want %q", binding.ActiveSessionID, sessionID)
	}
	conversation, err := store.GetConversation(ctx, conversationID)
	if err != nil {
		t.Fatalf("conversation before upgrade is unreadable: %v", err)
	}
	if conversation.Title != "before" {
		t.Errorf("conversation title = %q", conversation.Title)
	}
	messages, err := store.Messages(ctx, sessionID)
	if err != nil {
		t.Fatalf("messages before upgrade are unreadable: %v", err)
	}
	if len(messages) != 1 || messages[0].Text() != "before upgrade" {
		t.Errorf("messages = %+v", messages)
	}

	var gatewayTables int
	if err := store.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'table' AND name IN
			('gateway_principals', 'gateway_bindings', 'gateway_inbox',
			 'gateway_outbox', 'gateway_events')`).Scan(&gatewayTables); err != nil {
		t.Fatalf("count gateway tables: %v", err)
	}
	if gatewayTables != 5 {
		t.Errorf("gateway tables = %d, want 5", gatewayTables)
	}

	// Reopening at the latest version must not take another backup or change
	// canonical rows.
	if err := store.Close(); err != nil {
		t.Fatalf("close upgraded store: %v", err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen upgraded store: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	backups, err = filepath.Glob(filepath.Join(dir, "state.db.bak-*"))
	if err != nil {
		t.Fatalf("glob backups after reopen: %v", err)
	}
	if len(backups) != 1 {
		t.Errorf("idempotent reopen created extra backups: %v", backups)
	}
	if _, err := reopened.Binding(ctx, sessionKey); err != nil {
		t.Errorf("canonical binding after reopen: %v", err)
	}
}

func runtimePerm(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

func TestGatewayPrincipalRepository(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = store.Close() }()

	principal := testPrincipal('a', "telegram", "42")
	stored, err := store.UpsertGatewayPrincipal(ctx, principal)
	if err != nil {
		t.Fatalf("upsert principal: %v", err)
	}
	if stored.ID != principal.ID {
		t.Errorf("stored id = %q, want %q", stored.ID, principal.ID)
	}
	loaded, err := store.GatewayPrincipalByChannelExternalID(ctx, "telegram", "42")
	if err != nil {
		t.Fatalf("load principal: %v", err)
	}
	if loaded.DisplayName != "Alice" || loaded.Trust != model.GatewayTrustPaired ||
		len(loaded.Scopes) != 1 || loaded.Scopes[0] != "session:default" {
		t.Errorf("loaded principal = %+v", loaded)
	}

	// Replaying the same verified identity keeps the canonical id even when the
	// caller proposes a different one (idempotent resolution/redelivery).
	replay := principal
	replay.ID = testGatewayID("gwp_", 'b')
	replay.DisplayName = "Alice Updated"
	replay.LastSeenAt = testGatewayTime().Add(time.Minute)
	stored, err = store.UpsertGatewayPrincipal(ctx, replay)
	if err != nil {
		t.Fatalf("replay principal: %v", err)
	}
	if stored.ID != principal.ID {
		t.Errorf("replayed principal id = %q, want canonical %q", stored.ID, principal.ID)
	}
	if stored.DisplayName != "Alice Updated" {
		t.Errorf("display name was not refreshed: %q", stored.DisplayName)
	}

	// An identity cannot change kind.
	otherKind := replay
	otherKind.Kind = model.GatewayPrincipalService
	otherKind.Trust = model.GatewayTrustService
	if _, err := store.UpsertGatewayPrincipal(ctx, otherKind); !model.IsCode(err, model.CodeConflict) {
		t.Errorf("kind change error = %v, want conflict", err)
	}

	if err := store.SetGatewayPrincipalStatus(ctx, principal.ID, model.GatewayPrincipalRevoked); err != nil {
		t.Fatalf("revoke principal: %v", err)
	}
	reactivate := replay
	reactivate.Status = model.GatewayPrincipalActive
	if _, err := store.UpsertGatewayPrincipal(ctx, reactivate); !model.IsCode(err, model.CodeForbidden) {
		t.Errorf("reactivation error = %v, want forbidden", err)
	}

	pending := testPrincipal('c', "telegram", "43")
	if _, err := store.UpsertGatewayPrincipal(ctx, pending); err != nil {
		t.Fatalf("insert pending principal: %v", err)
	}
	if err := store.SetGatewayPrincipalStatus(ctx, pending.ID, model.GatewayPrincipalPending); err != nil {
		t.Fatalf("mark pending: %v", err)
	}
	approval := pending
	approval.Status = model.GatewayPrincipalActive
	if _, err := store.UpsertGatewayPrincipal(ctx, approval); !model.IsCode(err, model.CodeForbidden) {
		t.Errorf("pending activation error = %v, want forbidden", err)
	}

	if _, err := store.GatewayPrincipal(ctx, testGatewayID("gwp_", 'f')); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("missing principal error = %v, want not found", err)
	}
	if _, err := store.GatewayPrincipalByChannelExternalID(ctx, "telegram", "missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("missing identity error = %v, want not found", err)
	}
}

func TestGatewayBindingRepository(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = store.Close() }()

	principalA := testGatewayID("gwp_", 'a')
	principalB := testGatewayID("gwp_", 'b')
	binding := testBinding('a', principalA, "gw:telegram:private:100")
	created, err := store.UpsertGatewayBinding(ctx, binding, false)
	if err != nil {
		t.Fatalf("create binding: %v", err)
	}
	if created.ID != binding.ID {
		t.Errorf("binding id = %q, want %q", created.ID, binding.ID)
	}
	loaded, err := store.GatewayBindingByRoute(ctx, "telegram", "", "100", "")
	if err != nil {
		t.Fatalf("load binding: %v", err)
	}
	if loaded.SessionKey != binding.SessionKey || loaded.PrincipalID != principalA {
		t.Errorf("loaded binding = %+v", loaded)
	}

	// Same-principal touch preserves the canonical ID and does not add a
	// meaningful-change audit event.
	touch := loaded
	touch.LastSeenAt = testGatewayTime().Add(2 * time.Minute)
	touch.AgentProfile = "research"
	updated, err := store.UpsertGatewayBinding(ctx, touch, false)
	if err != nil {
		t.Fatalf("touch binding: %v", err)
	}
	if updated.ID != binding.ID || updated.AgentProfile != "research" {
		t.Errorf("updated binding = %+v", updated)
	}

	events, err := store.GatewayEvents(ctx, 100)
	if err != nil {
		t.Fatalf("list gateway events: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("binding events = %d, want created + updated (%+v)", len(events), events)
	}
	if events[0].Type != "gateway.binding.created" || events[1].Type != "gateway.binding.updated" {
		t.Errorf("event types = %q, %q", events[0].Type, events[1].Type)
	}

	// Cross-principal reuse requires explicit authorization.
	reassign := loaded
	reassign.PrincipalID = principalB
	if _, err := store.UpsertGatewayBinding(ctx, reassign, false); !model.IsCode(err, model.CodeForbidden) {
		t.Errorf("unauthorized reassign error = %v, want forbidden", err)
	}
	reassign.SessionKey = "gw:telegram:private:200"
	reassigned, err := store.UpsertGatewayBinding(ctx, reassign, true)
	if err != nil {
		t.Fatalf("authorized reassign: %v", err)
	}
	if reassigned.ID != binding.ID || reassigned.PrincipalID != principalB {
		t.Errorf("reassigned binding = %+v", reassigned)
	}
	events, err = store.GatewayEvents(ctx, 100)
	if err != nil {
		t.Fatalf("list gateway events after reassign: %v", err)
	}
	if len(events) != 3 || events[2].Type != "gateway.binding.reassigned" {
		t.Fatalf("reassign event = %+v", events)
	}
	if !strings.Contains(events[2].Summary, principalA) ||
		!strings.Contains(events[2].Summary, "previous_principal_id") {
		t.Errorf("reassign audit summary lacks the previous principal: %s", events[2].Summary)
	}

	// Revoked routes cannot be reactivated by ordinary resolution.
	if err := store.SetGatewayBindingStatus(ctx, binding.ID, model.GatewayBindingRevoked); err != nil {
		t.Fatalf("revoke binding: %v", err)
	}
	events, err = store.GatewayEvents(ctx, 100)
	if err != nil {
		t.Fatalf("list gateway events after revoke: %v", err)
	}
	if len(events) != 4 || events[3].Type != "gateway.binding.updated" ||
		!strings.Contains(events[3].Summary, model.GatewayBindingRevoked) {
		t.Errorf("status change audit = %+v", events)
	}
	reactivate := reassigned
	reactivate.Status = model.GatewayBindingActive
	if _, err := store.UpsertGatewayBinding(ctx, reactivate, false); !model.IsCode(err, model.CodeForbidden) {
		t.Errorf("revoked reactivation error = %v, want forbidden", err)
	}

	unified := testBinding('b', principalB, "cli:local:default")
	unified.PeerID = "200"
	unified.Mode = model.GatewayBindingUnified
	if _, err := store.UpsertGatewayBinding(ctx, unified, false); err != nil {
		t.Fatalf("create unified binding: %v", err)
	}
	active, err := store.ActiveUnifiedGatewayBinding(ctx, principalB)
	if err != nil {
		t.Fatalf("active unified binding: %v", err)
	}
	if active.ID != unified.ID || active.SessionKey != unified.SessionKey {
		t.Errorf("active unified binding = %+v", active)
	}
	if _, err := store.ActiveUnifiedGatewayBinding(ctx, principalA); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("unified lookup for other principal error = %v, want not found", err)
	}

	if _, err := store.GatewayBindingByRoute(ctx, "telegram", "", "missing", ""); !model.IsCode(err, model.CodeNotFound) {
		t.Errorf("missing binding error = %v, want not found", err)
	}
}

func TestGatewayBindingValidationRejectsUnsafeRecords(t *testing.T) {
	principalID := testGatewayID("gwp_", 'a')
	base := testBinding('a', principalID, "gw:telegram:private:100")
	tests := []struct {
		name   string
		mutate func(*model.GatewayBinding)
	}{
		{"bad id", func(b *model.GatewayBinding) { b.ID = "gwb_short" }},
		{"bad channel", func(b *model.GatewayBinding) { b.Channel = "Telegram!" }},
		{"empty peer", func(b *model.GatewayBinding) { b.PeerID = "" }},
		{"control char", func(b *model.GatewayBinding) { b.PeerID = "100\x00" }},
		{"bad principal", func(b *model.GatewayBinding) { b.PrincipalID = "user-1" }},
		{"empty key", func(b *model.GatewayBinding) { b.SessionKey = "" }},
		{"bad mode", func(b *model.GatewayBinding) { b.Mode = "shared" }},
		{"bad status", func(b *model.GatewayBinding) { b.Status = "deleted" }},
		{"non-utc", func(b *model.GatewayBinding) {
			b.CreatedAt = time.Now().In(time.FixedZone("offset", 3600))
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			binding := base
			test.mutate(&binding)
			if err := binding.Validate(); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}
