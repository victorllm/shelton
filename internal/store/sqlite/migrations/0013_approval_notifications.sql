-- Schema version 13: durable approval prompt notifications for external channels.
CREATE TABLE approval_notifications (
    approval_id TEXT PRIMARY KEY,
    session_id  TEXT NOT NULL,
    state       TEXT NOT NULL DEFAULT 'pending',
    created_at  INTEGER NOT NULL,
    sent_at     INTEGER,
    done_at     INTEGER
);
CREATE INDEX approval_notifications_state_idx ON approval_notifications(state, created_at);
