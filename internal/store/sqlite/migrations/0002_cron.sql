-- Schema version 2: cron jobs and run history (design.md §14). Timestamps are
-- Unix seconds (UTC); JSON payloads are stored as TEXT.

CREATE TABLE cron_jobs (
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL,
    schedule_kind TEXT NOT NULL,
    schedule_expr TEXT NOT NULL,
    timezone      TEXT,
    prompt        TEXT,
    skills        TEXT,
    workdir       TEXT,
    script        TEXT,
    delivery      TEXT,
    paused        INTEGER NOT NULL DEFAULT 0,
    next_run_at   INTEGER,
    last_run_at   INTEGER,
    last_status   TEXT,
    last_error    TEXT,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);

CREATE TABLE cron_runs (
    id         TEXT PRIMARY KEY,
    job_id     TEXT NOT NULL,
    session_id TEXT,
    started_at INTEGER NOT NULL,
    ended_at   INTEGER,
    status     TEXT NOT NULL,
    output     TEXT,
    error      TEXT
);

CREATE UNIQUE INDEX cron_jobs_name_idx ON cron_jobs(name);
CREATE INDEX cron_jobs_next_idx ON cron_jobs(next_run_at) WHERE paused = 0;
CREATE INDEX cron_runs_job_started_idx ON cron_runs(job_id, started_at);
CREATE INDEX cron_runs_status_idx ON cron_runs(status);
