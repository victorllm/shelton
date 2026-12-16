-- Schema version 15: bind approval notifications to the canonical approval row.
CREATE TABLE approval_notifications_new (
    approval_id TEXT PRIMARY KEY REFERENCES approvals(id) ON DELETE CASCADE,
    session_id  TEXT NOT NULL,
    state       TEXT NOT NULL DEFAULT 'pending',
    created_at  INTEGER NOT NULL,
    sent_at     INTEGER,
    done_at     INTEGER
);
INSERT INTO approval_notifications_new(approval_id, session_id, state, created_at, sent_at, done_at)
SELECT approval_id, session_id, state, created_at, sent_at, done_at FROM approval_notifications;
DROP TABLE approval_notifications;
ALTER TABLE approval_notifications_new RENAME TO approval_notifications;
CREATE INDEX approval_notifications_state_idx ON approval_notifications(state, created_at);
