CREATE TABLE IF NOT EXISTS monitor_status (
    monitor_id      TEXT    PRIMARY KEY REFERENCES monitors(id) ON DELETE CASCADE,
    org_id          TEXT    NOT NULL,
    status          TEXT    NOT NULL,
    latency_ms      INTEGER NOT NULL DEFAULT 0,
    status_code     INTEGER NOT NULL DEFAULT 0,
    error           TEXT    NOT NULL DEFAULT '',
    last_checked_at TEXT    NOT NULL,
    status_since    TEXT    NOT NULL,
    recent          TEXT    NOT NULL DEFAULT '',
    last_ping_at    TEXT,
    updated_at      TEXT    NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_monitor_status_org_status ON monitor_status (org_id, status);
