CREATE TABLE session_queue (
    id TEXT PRIMARY KEY,
    session_key TEXT NOT NULL,
    conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    text TEXT NOT NULL DEFAULT '',
    attachments TEXT NOT NULL DEFAULT '[]',
    source TEXT NOT NULL DEFAULT 'local',
    state TEXT NOT NULL,
    priority INTEGER NOT NULL DEFAULT 50,
    created_at INTEGER NOT NULL,
    dispatched_at INTEGER,
    completed_at INTEGER,
    attempts INTEGER NOT NULL DEFAULT 0,
    error_code TEXT NOT NULL DEFAULT '',
    error_summary TEXT NOT NULL DEFAULT ''
);

CREATE INDEX idx_session_queue_pending
    ON session_queue(session_key, state, priority DESC, created_at ASC, id ASC);

CREATE INDEX idx_session_queue_state
    ON session_queue(state, created_at ASC);
