-- Schema version 10: enforce session binding aggregate integrity. SQLite
-- requires a table rebuild to add foreign keys to an existing table.
CREATE TABLE session_bindings_new (
    session_key       TEXT PRIMARY KEY,
    conversation_id   TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    active_session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    user_id           TEXT,
    updated_at        INTEGER NOT NULL
);

INSERT INTO session_bindings_new(session_key, conversation_id, active_session_id, user_id, updated_at)
SELECT session_key, conversation_id, active_session_id, user_id, updated_at
FROM session_bindings
WHERE conversation_id IN (SELECT id FROM conversations)
  AND active_session_id IN (SELECT id FROM sessions);

DROP TABLE session_bindings;
ALTER TABLE session_bindings_new RENAME TO session_bindings;
CREATE INDEX session_bindings_conversation_idx ON session_bindings(conversation_id);
CREATE INDEX session_bindings_active_session_idx ON session_bindings(active_session_id);
