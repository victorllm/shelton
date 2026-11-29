-- Schema version 3: delegated child tasks (design.md §15). A batch is the set
-- of jobs sharing batch_id; task_index preserves the parent's input order.
-- Timestamps are Unix seconds (UTC).

CREATE TABLE subagent_jobs (
    id                     TEXT PRIMARY KEY,
    parent_conversation_id TEXT NOT NULL REFERENCES conversations(id),
    batch_id               TEXT NOT NULL,
    task_index             INTEGER NOT NULL DEFAULT 0,
    child_conversation_id  TEXT REFERENCES conversations(id),
    goal                   TEXT NOT NULL,
    context                TEXT,
    status                 TEXT NOT NULL,
    result                 TEXT,
    created_at             INTEGER NOT NULL,
    completed_at           INTEGER,
    delivered_at           INTEGER
);

CREATE INDEX subagent_jobs_status_idx ON subagent_jobs(status);
CREATE INDEX subagent_jobs_parent_idx ON subagent_jobs(parent_conversation_id, delivered_at);
CREATE INDEX subagent_jobs_batch_idx ON subagent_jobs(batch_id, task_index);
