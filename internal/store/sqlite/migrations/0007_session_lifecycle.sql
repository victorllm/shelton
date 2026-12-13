-- Session lifecycle: archive and fork metadata. Old segments stay immutable;
-- a resumed conversation gets a new active segment in the same conversation.
ALTER TABLE conversations ADD COLUMN archived_at INTEGER;
ALTER TABLE conversations ADD COLUMN archive_reason TEXT;
ALTER TABLE conversations ADD COLUMN forked_from_conversation_id TEXT REFERENCES conversations(id);
CREATE INDEX conversations_archived_idx ON conversations(archived_at);
CREATE INDEX sessions_conversation_status_idx ON sessions(conversation_id, status);
