CREATE TABLE runs (
    id            TEXT PRIMARY KEY,
    created_at    TEXT NOT NULL,
    started_at    TEXT,
    finished_at   TEXT,
    status        TEXT NOT NULL CHECK (status IN ('queued', 'running', 'waiting', 'succeeded', 'failed', 'canceled')),
    workflow      TEXT NOT NULL,
    workflow_yaml TEXT NOT NULL DEFAULT '',
    task_json     TEXT NOT NULL,
    repo          TEXT NOT NULL,
    base          TEXT NOT NULL,
    branch        TEXT NOT NULL,
    worktree      TEXT NOT NULL DEFAULT '',
    budget_usd    REAL NOT NULL DEFAULT 0,
    cost_usd      REAL NOT NULL DEFAULT 0,
    error         TEXT NOT NULL DEFAULT '',
    experiment    TEXT
);

CREATE INDEX runs_status_created ON runs (status, created_at);

CREATE TABLE steps (
    id                 TEXT PRIMARY KEY,
    run_id             TEXT NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    idx                INTEGER NOT NULL,
    name               TEXT NOT NULL,
    kind               TEXT NOT NULL CHECK (kind IN ('agent', 'command', 'ask')),
    attempt            INTEGER NOT NULL DEFAULT 1,
    status             TEXT NOT NULL CHECK (status IN ('running', 'waiting', 'succeeded', 'failed')),
    started_at         TEXT NOT NULL,
    finished_at        TEXT,
    input_json         TEXT NOT NULL DEFAULT '{}',
    output_json        TEXT,
    session_id         TEXT,
    cost_usd           REAL NOT NULL DEFAULT 0,
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    num_turns          INTEGER NOT NULL DEFAULT 0,
    duration_ms        INTEGER NOT NULL DEFAULT 0,
    subtype            TEXT NOT NULL DEFAULT '',
    error              TEXT NOT NULL DEFAULT '',
    UNIQUE (run_id, idx, attempt)
);

CREATE INDEX steps_run ON steps (run_id, idx, attempt);

CREATE TABLE events (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id  TEXT NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    step_id TEXT REFERENCES steps (id) ON DELETE CASCADE,
    ts      TEXT NOT NULL,
    kind    TEXT NOT NULL,
    payload TEXT NOT NULL
);

CREATE INDEX events_run ON events (run_id, id);

CREATE TABLE questions (
    id          TEXT PRIMARY KEY,
    run_id      TEXT NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    step_id     TEXT REFERENCES steps (id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('ask', 'permission')),
    created_at  TEXT NOT NULL,
    notified_at TEXT,
    answered_at TEXT,
    timeout_at  TEXT NOT NULL,
    prompt_json TEXT NOT NULL,
    answer_json TEXT
);

CREATE INDEX questions_open ON questions (created_at) WHERE answered_at IS NULL;
