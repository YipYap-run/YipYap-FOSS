CREATE TABLE IF NOT EXISTS check_regions (
    code       TEXT    PRIMARY KEY,
    name       TEXT    NOT NULL,
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT    NOT NULL
);

CREATE TABLE IF NOT EXISTS monitor_regions (
    monitor_id  TEXT    PRIMARY KEY REFERENCES monitors(id) ON DELETE CASCADE,
    regions     TEXT    NOT NULL DEFAULT '[]',
    down_quorum INTEGER NOT NULL DEFAULT 0,
    updated_at  TEXT    NOT NULL
);

CREATE TABLE IF NOT EXISTS monitor_region_status (
    monitor_id      TEXT    NOT NULL REFERENCES monitors(id) ON DELETE CASCADE,
    region          TEXT    NOT NULL,
    status          TEXT    NOT NULL,
    latency_ms      INTEGER NOT NULL DEFAULT 0,
    error           TEXT    NOT NULL DEFAULT '',
    last_checked_at TEXT    NOT NULL,
    PRIMARY KEY (monitor_id, region)
);

CREATE TABLE IF NOT EXISTS platform_settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
