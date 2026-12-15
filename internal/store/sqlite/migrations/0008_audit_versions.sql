ALTER TABLE tool_audit ADD COLUMN config_revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tool_audit ADD COLUMN tool_snapshot_version INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tool_audit ADD COLUMN runtime_started_at INTEGER;
