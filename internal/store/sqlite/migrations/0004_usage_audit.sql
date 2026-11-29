-- Schema version 4: per-call usage accounting and audit records
-- (design.md §9.3, §19). Timestamps are Unix seconds (UTC).

-- One row per model call, including compaction summaries. Session totals stay
-- in sessions; this table supports day/week/month and per-model aggregation.
CREATE TABLE usage_events (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id   TEXT NOT NULL REFERENCES sessions(id),
    provider     TEXT NOT NULL DEFAULT '',
    model        TEXT NOT NULL DEFAULT '',
    input_tokens INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    reasoning_tokens INTEGER NOT NULL DEFAULT 0,
    cost_usd     REAL NOT NULL DEFAULT 0,
    latency_ms   INTEGER NOT NULL DEFAULT 0,
    created_at   INTEGER NOT NULL
);

CREATE INDEX usage_events_created_idx ON usage_events(created_at);
CREATE INDEX usage_events_session_idx ON usage_events(session_id, created_at);
CREATE INDEX usage_events_model_idx ON usage_events(model, created_at);

-- Approval requests and their final decision. tool_call_id is recorded so a
-- decision can be joined back to tool_audit.approval_id and the turn events.
CREATE TABLE approvals (
    id             TEXT PRIMARY KEY,
    session_id     TEXT,
    turn_id        TEXT,
    tool_call_id   TEXT,
    tool_name      TEXT,
    command        TEXT,
    risk           TEXT,
    decision       TEXT,
    created_at     INTEGER,
    resolved_at    INTEGER
);

CREATE INDEX approvals_session_idx ON approvals(session_id, created_at);
CREATE INDEX approvals_created_idx ON approvals(created_at);

-- One row per executed tool call. Arguments and results are redacted,
-- truncated summaries; full payloads stay in messages/artifacts.
CREATE TABLE tool_audit (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id     TEXT,
    turn_id        TEXT,
    tool_call_id   TEXT,
    tool_name      TEXT,
    args_redacted  TEXT,
    result_summary TEXT,
    status         TEXT,
    duration_ms    INTEGER,
    approval_id    TEXT,
    created_at     INTEGER
);

CREATE INDEX tool_audit_session_idx ON tool_audit(session_id, created_at);
CREATE INDEX tool_audit_call_idx ON tool_audit(tool_call_id);
