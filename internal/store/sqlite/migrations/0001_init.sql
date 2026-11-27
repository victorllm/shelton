-- Schema version 1: conversations, session segments, messages and full-text
-- search. Timestamps are Unix seconds (UTC). JSON payloads are stored as TEXT.

CREATE TABLE conversations (
    id                     TEXT PRIMARY KEY,
    kind                   TEXT NOT NULL,
    title                  TEXT,
    parent_conversation_id TEXT REFERENCES conversations(id),
    created_at             INTEGER NOT NULL,
    updated_at             INTEGER NOT NULL,
    metadata               TEXT
);

CREATE TABLE sessions (
    id                  TEXT PRIMARY KEY,
    conversation_id     TEXT NOT NULL REFERENCES conversations(id),
    parent_session_id   TEXT REFERENCES sessions(id),
    source              TEXT NOT NULL,
    model               TEXT,
    model_config        TEXT,
    prompt_snapshot     TEXT,
    status              TEXT NOT NULL,
    started_at          INTEGER NOT NULL,
    ended_at            INTEGER,
    end_reason          TEXT,
    message_count       INTEGER DEFAULT 0,
    tool_call_count     INTEGER DEFAULT 0,
    input_tokens        INTEGER DEFAULT 0,
    output_tokens       INTEGER DEFAULT 0,
    cache_read_tokens   INTEGER DEFAULT 0,
    cache_write_tokens  INTEGER DEFAULT 0,
    reasoning_tokens    INTEGER DEFAULT 0,
    cost_usd            REAL DEFAULT 0,
    metadata            TEXT
);

CREATE TABLE session_bindings (
    session_key       TEXT PRIMARY KEY,
    conversation_id   TEXT NOT NULL,
    active_session_id TEXT NOT NULL,
    user_id           TEXT,
    updated_at        INTEGER NOT NULL
);

CREATE TABLE messages (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id TEXT NOT NULL REFERENCES conversations(id),
    session_id      TEXT NOT NULL REFERENCES sessions(id),
    seq             INTEGER NOT NULL,
    role            TEXT NOT NULL,
    content         TEXT,
    tool_call_id    TEXT,
    tool_calls      TEXT,
    tool_name       TEXT,
    reasoning       TEXT,
    extras          TEXT,
    token_count     INTEGER,
    finish_reason   TEXT,
    created_at      INTEGER NOT NULL,
    UNIQUE(session_id, seq)
);

CREATE INDEX messages_conversation_created_idx ON messages(conversation_id, created_at);
CREATE INDEX sessions_conversation_idx ON sessions(conversation_id);
CREATE INDEX sessions_parent_idx ON sessions(parent_session_id);

CREATE VIRTUAL TABLE messages_fts USING fts5(
    content,
    tool_name,
    tool_calls,
    content='messages',
    content_rowid='id'
);

CREATE VIRTUAL TABLE messages_fts_trigram USING fts5(
    content,
    tokenize='trigram'
);

CREATE TRIGGER messages_ai AFTER INSERT ON messages BEGIN
    INSERT INTO messages_fts(rowid, content, tool_name, tool_calls)
    VALUES (new.id, new.content, new.tool_name, new.tool_calls);
    INSERT INTO messages_fts_trigram(rowid, content)
    VALUES (new.id, COALESCE(new.content, ''));
END;

CREATE TRIGGER messages_ad AFTER DELETE ON messages BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, content, tool_name, tool_calls)
    VALUES ('delete', old.id, old.content, old.tool_name, old.tool_calls);
    DELETE FROM messages_fts_trigram WHERE rowid = old.id;
END;

CREATE TRIGGER messages_au AFTER UPDATE ON messages BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, content, tool_name, tool_calls)
    VALUES ('delete', old.id, old.content, old.tool_name, old.tool_calls);
    INSERT INTO messages_fts(rowid, content, tool_name, tool_calls)
    VALUES (new.id, new.content, new.tool_name, new.tool_calls);
    DELETE FROM messages_fts_trigram WHERE rowid = old.id;
    INSERT INTO messages_fts_trigram(rowid, content)
    VALUES (new.id, COALESCE(new.content, ''));
END;

-- Backfill FTS tables from any messages that already exist. On a fresh
-- database this is a no-op; it keeps the migration safe to replay.
INSERT INTO messages_fts(messages_fts) VALUES('rebuild');

INSERT INTO messages_fts_trigram(rowid, content)
    SELECT id, COALESCE(content, '') FROM messages;

CREATE TABLE state_meta (
    key   TEXT PRIMARY KEY,
    value TEXT
);
