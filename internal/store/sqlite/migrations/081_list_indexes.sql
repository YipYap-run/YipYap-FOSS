CREATE INDEX IF NOT EXISTS idx_monitors_org_name ON monitors (org_id ASC, name ASC, id ASC);
CREATE INDEX IF NOT EXISTS idx_monitors_group ON monitors (group_id);
CREATE INDEX IF NOT EXISTS idx_monitors_service ON monitors (service_id);
CREATE INDEX IF NOT EXISTS idx_monitors_updated ON monitors (updated_at ASC, id ASC);
CREATE INDEX IF NOT EXISTS idx_alerts_org_started ON alerts (org_id ASC, started_at DESC, id ASC);
CREATE INDEX IF NOT EXISTS idx_alerts_org_status_started ON alerts (org_id ASC, status ASC, started_at DESC, id ASC);
