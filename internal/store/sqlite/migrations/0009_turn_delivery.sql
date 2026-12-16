-- Schema version 9: durable correlation between incoming external messages,
-- session turns and outbound replies. A delivery is created before the inbox
-- item is acknowledged so losing an in-memory event cannot lose the reply.
CREATE TABLE turn_deliveries (
    id TEXT PRIMARY KEY,
    queue_message_id TEXT NOT NULL UNIQUE,
    session_key TEXT NOT NULL,
    conversation_id TEXT NOT NULL DEFAULT '',
    target TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL,
    terminal_status TEXT NOT NULL DEFAULT '',
    result_message_ids TEXT NOT NULL DEFAULT '[]',
    error_code TEXT NOT NULL DEFAULT '',
    error_summary TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 0,
    lease_owner TEXT NOT NULL DEFAULT '',
    lease_until INTEGER,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    dispatched_at INTEGER,
    result_at INTEGER,
    outbox_at INTEGER,
    delivered_at INTEGER
);

CREATE INDEX turn_deliveries_state_idx ON turn_deliveries(state, created_at, id);
CREATE INDEX turn_deliveries_session_idx ON turn_deliveries(session_key, created_at);
