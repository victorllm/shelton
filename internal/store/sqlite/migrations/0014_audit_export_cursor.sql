-- Schema version 14: asynchronous JSONL export cursor for canonical audit rows.
ALTER TABLE audit_events ADD COLUMN exported_at INTEGER;
CREATE INDEX audit_events_export_idx ON audit_events(exported_at, id);
