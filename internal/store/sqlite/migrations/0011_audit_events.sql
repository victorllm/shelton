-- Schema version 11: canonical SQLite audit projection for dashboard and
-- operational events. JSONL remains an export of these rows.
CREATE TABLE audit_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    created_at INTEGER NOT NULL,
    type TEXT NOT NULL,
    payload TEXT NOT NULL
);
CREATE INDEX audit_events_created_idx ON audit_events(created_at, id);
