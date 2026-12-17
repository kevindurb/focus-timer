CREATE TABLE users (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    issuer     TEXT NOT NULL,
    subject    TEXT NOT NULL,
    email      TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    UNIQUE (issuer, subject)
);

CREATE TABLE todoist_accounts (
    user_id         INTEGER PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    token_enc       BLOB NOT NULL,
    scope           TEXT NOT NULL DEFAULT '',
    connected_at    INTEGER NOT NULL,
    disconnected_at INTEGER
);

CREATE TABLE sessions (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id             INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    task_id             TEXT NOT NULL DEFAULT '',
    task_title          TEXT NOT NULL DEFAULT '',
    note                TEXT NOT NULL DEFAULT '',
    started_at          INTEGER NOT NULL,
    planned_s           INTEGER NOT NULL,
    ended_at            INTEGER,
    outcome             TEXT,
    writeback_state     TEXT NOT NULL DEFAULT 'none',
    writeback_attempts  INTEGER NOT NULL DEFAULT 0,
    writeback_next_at   INTEGER
);

CREATE UNIQUE INDEX one_active_session ON sessions (user_id) WHERE ended_at IS NULL;
CREATE INDEX sessions_by_user ON sessions (user_id, started_at DESC);

CREATE TABLE push_subscriptions (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    endpoint   TEXT NOT NULL UNIQUE,
    p256dh     TEXT NOT NULL,
    auth       TEXT NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);

CREATE INDEX push_subscriptions_by_user ON push_subscriptions (user_id);
