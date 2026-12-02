-- Schema version 5: v1.1 gateway control plane (design.md §26.18.6).
-- Additive only: canonical conversation/session/message tables are untouched.
-- Timestamps are Unix seconds (UTC); JSON payloads are TEXT. Gateway tables use
-- logical references instead of foreign keys so canonical data can be deleted
-- or migrated independently.

-- Authenticated actors. A principal is first upserted after its channel proof
-- has been verified; pairing codes and secrets are never stored here.
CREATE TABLE gateway_principals (
    principal_id TEXT PRIMARY KEY,
    kind         TEXT NOT NULL,
    channel      TEXT NOT NULL,
    external_id  TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    trust        TEXT NOT NULL,
    scopes       TEXT NOT NULL DEFAULT '[]',
    status       TEXT NOT NULL,
    created_at   INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL
);

CREATE UNIQUE INDEX gateway_principals_identity_idx
    ON gateway_principals(channel, external_id);

-- Route identity to stable session key. session_bindings remains the canonical
-- session_key -> active_session_id mapping.
CREATE TABLE gateway_bindings (
    binding_id    TEXT PRIMARY KEY,
    channel       TEXT NOT NULL,
    account_id    TEXT NOT NULL DEFAULT '',
    peer_id       TEXT NOT NULL,
    thread_id     TEXT NOT NULL DEFAULT '',
    principal_id  TEXT NOT NULL,
    session_key   TEXT NOT NULL,
    agent_profile TEXT NOT NULL,
    workspace     TEXT NOT NULL DEFAULT '',
    binding_mode  TEXT NOT NULL,
    status        TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    last_seen_at  INTEGER NOT NULL
);

CREATE UNIQUE INDEX gateway_bindings_route_idx
    ON gateway_bindings(channel, account_id, peer_id, thread_id);
CREATE INDEX gateway_bindings_session_idx ON gateway_bindings(session_key);
CREATE INDEX gateway_bindings_principal_idx ON gateway_bindings(principal_id);

-- Durable inbound queue. One row per inbound event; idempotency_key is the
-- dedupe key and terminal states are immutable.
CREATE TABLE gateway_inbox (
    id              TEXT PRIMARY KEY,
    event_id        TEXT NOT NULL,
    idempotency_key TEXT NOT NULL UNIQUE,
    direction       TEXT NOT NULL,
    kind            TEXT NOT NULL,
    channel         TEXT NOT NULL,
    principal_id    TEXT NOT NULL DEFAULT '',
    binding_id      TEXT NOT NULL DEFAULT '',
    session_key     TEXT NOT NULL DEFAULT '',
    envelope        TEXT NOT NULL,
    status          TEXT NOT NULL,
    priority        INTEGER NOT NULL DEFAULT 0,
    lease_owner     TEXT NOT NULL DEFAULT '',
    lease_until     INTEGER NOT NULL DEFAULT 0,
    attempts        INTEGER NOT NULL DEFAULT 0,
    max_attempts    INTEGER NOT NULL DEFAULT 8,
    error_code      TEXT NOT NULL DEFAULT '',
    error_summary   TEXT NOT NULL DEFAULT '',
    received_at     INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    completed_at    INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX gateway_inbox_queue_idx
    ON gateway_inbox(status, priority, received_at);
CREATE INDEX gateway_inbox_lease_idx ON gateway_inbox(lease_until);

-- Durable outbound queue. payload and receipt are JSON; next_attempt_at drives
-- bounded retry scheduling.
CREATE TABLE gateway_outbox (
    id              TEXT PRIMARY KEY,
    idempotency_key TEXT NOT NULL UNIQUE,
    event_id        TEXT NOT NULL,
    channel         TEXT NOT NULL,
    account_id      TEXT NOT NULL DEFAULT '',
    peer_id         TEXT NOT NULL,
    thread_id       TEXT NOT NULL DEFAULT '',
    binding_id      TEXT NOT NULL DEFAULT '',
    session_key     TEXT NOT NULL DEFAULT '',
    payload         TEXT NOT NULL,
    status          TEXT NOT NULL,
    priority        INTEGER NOT NULL DEFAULT 0,
    lease_owner     TEXT NOT NULL DEFAULT '',
    lease_until     INTEGER NOT NULL DEFAULT 0,
    attempts        INTEGER NOT NULL DEFAULT 0,
    max_attempts    INTEGER NOT NULL DEFAULT 8,
    next_attempt_at INTEGER NOT NULL DEFAULT 0,
    receipt         TEXT NOT NULL DEFAULT '{}',
    error_code      TEXT NOT NULL DEFAULT '',
    error_summary   TEXT NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    sent_at         INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX gateway_outbox_dispatch_idx
    ON gateway_outbox(status, next_attempt_at);
CREATE INDEX gateway_outbox_target_idx ON gateway_outbox(channel, peer_id);

-- Bounded observability projection. Not canonical; rows may be pruned.
CREATE TABLE gateway_events (
    seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id     TEXT NOT NULL,
    type         TEXT NOT NULL,
    channel      TEXT NOT NULL DEFAULT '',
    principal_id TEXT NOT NULL DEFAULT '',
    session_key  TEXT NOT NULL DEFAULT '',
    inbox_id     TEXT NOT NULL DEFAULT '',
    outbox_id    TEXT NOT NULL DEFAULT '',
    summary      TEXT NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL
);

CREATE INDEX gateway_events_created_idx ON gateway_events(created_at);
CREATE INDEX gateway_events_session_idx ON gateway_events(session_key, seq);
