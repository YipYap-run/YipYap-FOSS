package sqlx

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

// MonitorStore implements store.MonitorStore across SQL backends.
type MonitorStore struct {
	q        Queryable
	db       *sql.DB
	yugabyte bool
	d        Dialect
}

// NewMonitorStore returns a MonitorStore bound to q. db and yugabyte enable
// follower-read transactions on YugabyteDB (nil db disables them).
func NewMonitorStore(q Queryable, db *sql.DB, yugabyte bool, d Dialect) *MonitorStore {
	return &MonitorStore{q: q, db: db, yugabyte: yugabyte, d: d}
}

func (s *MonitorStore) Create(ctx context.Context, m *domain.Monitor) error {
	downSev := string(m.DownSeverity)
	if downSev == "" {
		downSev = string(domain.SeverityCritical)
	}
	degSev := string(m.DegradedSeverity)
	if degSev == "" {
		degSev = string(domain.SeverityWarning)
	}
	_, err := s.q.ExecContext(ctx,
		`INSERT INTO monitors (id, org_id, name, type, config, interval_seconds, timeout_seconds, latency_warning_ms, latency_critical_ms, down_severity, degraded_severity, escalation_policy_id, heartbeat_token, integration_key, runbook_url, service_id, group_id, description, auto_resolve, muted, enabled, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.OrgID, m.Name, string(m.Type),
		string(m.Config), m.IntervalSeconds, m.TimeoutSeconds,
		m.LatencyWarningMS, m.LatencyCriticalMS, downSev, degSev,
		m.EscalationPolicyID, m.HeartbeatToken,
		NullString(m.IntegrationKey), NullString(m.RunbookURL), NullString(m.ServiceID), NullString(m.GroupID),
		m.Description, s.d.BoolArg(m.AutoResolve), s.d.BoolArg(m.Muted), s.d.BoolArg(m.Enabled),
		s.d.TimeArg(m.CreatedAt),
		s.d.TimeArg(m.UpdatedAt),
	)
	return err
}

func (s *MonitorStore) GetByID(ctx context.Context, id string) (*domain.Monitor, error) {
	return s.scanMonitor(ctx,
		`SELECT id, org_id, name, type, config, interval_seconds, timeout_seconds, latency_warning_ms, latency_critical_ms, down_severity, degraded_severity, escalation_policy_id, heartbeat_token, integration_key, runbook_url, service_id, group_id, description, auto_resolve, muted, enabled, created_at, updated_at
		 FROM monitors WHERE id = ?`, id)
}

func (s *MonitorStore) GetByIntegrationKey(ctx context.Context, key string) (*domain.Monitor, error) {
	return s.scanMonitor(ctx,
		`SELECT id, org_id, name, type, config, interval_seconds, timeout_seconds, latency_warning_ms, latency_critical_ms, down_severity, degraded_severity, escalation_policy_id, heartbeat_token, integration_key, runbook_url, service_id, group_id, description, auto_resolve, muted, enabled, created_at, updated_at
		 FROM monitors WHERE integration_key = ?`, key)
}

func (s *MonitorStore) scanMonitor(ctx context.Context, query string, args ...any) (*domain.Monitor, error) {
	m, err := scanMonitorRow(s.q.QueryRowContext(ctx, query, args...))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("monitor %w", store.ErrNotFound)
		}
		return nil, err
	}
	return m, nil
}

func (s *MonitorStore) ListByOrg(ctx context.Context, orgID string, filter store.MonitorFilter) ([]*domain.Monitor, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}

	where, args, err := s.monitorListConditions(orgID, filter)
	if err != nil {
		return nil, err
	}
	query := `SELECT id, org_id, name, type, config, interval_seconds, timeout_seconds, latency_warning_ms, latency_critical_ms, down_severity, degraded_severity, escalation_policy_id, heartbeat_token, integration_key, runbook_url, service_id, group_id, description, auto_resolve, muted, enabled, created_at, updated_at
		 FROM monitors WHERE ` + strings.Join(where, " AND ") + ` ORDER BY name, id LIMIT ?`
	args = append(args, limit)
	if filter.Cursor == "" {
		query += " OFFSET ?"
		args = append(args, filter.Offset)
	}

	q, done, err := s.readQueryable(ctx)
	if err != nil {
		return nil, err
	}
	defer done()

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []*domain.Monitor
	for rows.Next() {
		m, err := scanMonitorRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *MonitorStore) monitorListConditions(orgID string, filter store.MonitorFilter) ([]string, []any, error) {
	where := []string{"org_id = ?"}
	args := []any{orgID}
	add := func(cond string, condArgs ...any) {
		where = append(where, cond)
		args = append(args, condArgs...)
	}
	if filter.Type != "" {
		add("type = ?", filter.Type)
	}
	if filter.Enabled != nil {
		add("enabled = ?", s.d.BoolArg(*filter.Enabled))
	}
	switch filter.GroupID {
	case "":
	case store.NoMonitorGroup:
		add("(group_id IS NULL OR group_id = '')")
	default:
		add("group_id = ?", filter.GroupID)
	}
	for _, key := range slices.Sorted(maps.Keys(filter.Labels)) {
		add("EXISTS (SELECT 1 FROM monitor_labels ml WHERE ml.monitor_id = monitors.id AND ml.key = ? AND ml.value = ?)", key, filter.Labels[key])
	}
	if filter.ServiceID != "" {
		add("service_id = ?", filter.ServiceID)
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		add(`LOWER(name) LIKE ? ESCAPE '!'`, "%"+strings.ToLower(escapeLike(q))+"%")
	}
	switch filter.Status {
	case "":
	case string(store.UnknownMonitorStatus):
		add("NOT EXISTS (SELECT 1 FROM monitor_status ms WHERE ms.monitor_id = monitors.id)")
	default:
		add("EXISTS (SELECT 1 FROM monitor_status ms WHERE ms.monitor_id = monitors.id AND ms.status = ?)", filter.Status)
	}
	if filter.Cursor != "" {
		after, err := store.DecodeMonitorCursor(filter.Cursor)
		if err != nil {
			return nil, nil, err
		}
		add("(name, id) > (?, ?)", after.Name, after.ID)
	}
	return where, args, nil
}

func (s *MonitorStore) readQueryable(ctx context.Context) (Queryable, func(), error) {
	if !s.yugabyte || s.db == nil {
		return s.q, func() {}, nil
	}
	tx, err := FollowerReadTx(ctx, s.db)
	if err != nil {
		return nil, nil, err
	}
	return RebindingQueryable{Q: tx}, func() { _ = tx.Commit() }, nil
}

func (s *MonitorStore) CountByOrg(ctx context.Context, orgID string) (total, enabled int, err error) {
	err = s.q.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN enabled = ? THEN 1 ELSE 0 END), 0) FROM monitors WHERE org_id = ?`,
		s.d.BoolArg(true), orgID).Scan(&total, &enabled)
	return total, enabled, err
}

func (s *MonitorStore) CountEnabledByStatus(ctx context.Context, orgID string) (map[domain.CheckStatus]int, error) {
	rows, err := s.q.QueryContext(ctx,
		`SELECT ms.status, COUNT(*)
		 FROM monitors m LEFT JOIN monitor_status ms ON ms.monitor_id = m.id
		 WHERE m.org_id = ? AND m.enabled = ?
		 GROUP BY ms.status`,
		orgID, s.d.BoolArg(true))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[domain.CheckStatus]int)
	for rows.Next() {
		var status sql.NullString
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, err
		}
		out[statusOrUnknown(status)] = count
	}
	return out, rows.Err()
}

func statusOrUnknown(status sql.NullString) domain.CheckStatus {
	if !status.Valid {
		return store.UnknownMonitorStatus
	}
	return domain.CheckStatus(status.String)
}

func (s *MonitorStore) Update(ctx context.Context, m *domain.Monitor) error {
	res, err := s.update(ctx, m, "")
	if err != nil {
		return err
	}
	return ExpectOneRow(res)
}

func (s *MonitorStore) RestoreIfUnchanged(ctx context.Context, previous, written *domain.Monitor) (bool, error) {
	var guard strings.Builder
	var guardArgs []any
	for _, col := range s.updatedColumns(written) {
		if col.nullable {
			guard.WriteString(" AND (" + col.name + " = ? OR (" + col.name + " IS NULL AND CAST(? AS TEXT) IS NULL))")
			guardArgs = append(guardArgs, col.value, col.value)
			continue
		}
		guard.WriteString(" AND " + col.name + " = ?")
		guardArgs = append(guardArgs, col.value)
	}
	return affectedOne(s.update(ctx, previous, guard.String(), guardArgs...))
}

type monitorColumn struct {
	name     string
	value    any
	nullable bool
}

func (s *MonitorStore) updatedColumns(m *domain.Monitor) []monitorColumn {
	downSev := string(m.DownSeverity)
	if downSev == "" {
		downSev = string(domain.SeverityCritical)
	}
	degSev := string(m.DegradedSeverity)
	if degSev == "" {
		degSev = string(domain.SeverityWarning)
	}
	return []monitorColumn{
		{name: "name", value: m.Name},
		{name: "type", value: string(m.Type)},
		{name: "config", value: string(m.Config)},
		{name: "interval_seconds", value: m.IntervalSeconds},
		{name: "timeout_seconds", value: m.TimeoutSeconds},
		{name: "latency_warning_ms", value: m.LatencyWarningMS},
		{name: "latency_critical_ms", value: m.LatencyCriticalMS},
		{name: "down_severity", value: downSev},
		{name: "degraded_severity", value: degSev},
		{name: "escalation_policy_id", value: m.EscalationPolicyID},
		{name: "integration_key", value: NullString(m.IntegrationKey), nullable: true},
		{name: "runbook_url", value: NullString(m.RunbookURL), nullable: true},
		{name: "service_id", value: NullString(m.ServiceID), nullable: true},
		{name: "group_id", value: NullString(m.GroupID), nullable: true},
		{name: "description", value: m.Description},
		{name: "auto_resolve", value: s.d.BoolArg(m.AutoResolve)},
		{name: "muted", value: s.d.BoolArg(m.Muted)},
		{name: "enabled", value: s.d.BoolArg(m.Enabled)},
		{name: "updated_at", value: s.d.TimeArg(m.UpdatedAt)},
	}
}

func (s *MonitorStore) update(ctx context.Context, m *domain.Monitor, condition string, conditionArgs ...any) (sql.Result, error) {
	cols := s.updatedColumns(m)
	sets := make([]string, len(cols))
	args := make([]any, 0, len(cols)+1+len(conditionArgs))
	for i, col := range cols {
		sets[i] = col.name + " = ?"
		args = append(args, col.value)
	}
	args = append(append(args, m.ID), conditionArgs...)
	return s.q.ExecContext(ctx, `UPDATE monitors SET `+strings.Join(sets, ", ")+` WHERE id = ?`+condition, args...)
}

func (s *MonitorStore) GetNamesByIDs(ctx context.Context, orgID string, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return map[string]string{}, nil
	}
	placeholders := make([]byte, 0, len(ids)*2)
	args := make([]any, 0, len(ids)+1)
	args = append(args, orgID)
	for i, id := range ids {
		if i > 0 {
			placeholders = append(placeholders, ',')
		}
		placeholders = append(placeholders, '?')
		args = append(args, id)
	}

	rows, err := s.q.QueryContext(ctx,
		`SELECT id, name FROM monitors WHERE org_id = ? AND id IN (`+string(placeholders)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]string, len(ids))
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

func (s *MonitorStore) ListAllEnabled(ctx context.Context) ([]*domain.Monitor, error) {
	rows, err := s.q.QueryContext(ctx,
		`SELECT id, org_id, name, type, config, interval_seconds, timeout_seconds, latency_warning_ms, latency_critical_ms, down_severity, degraded_severity, escalation_policy_id, heartbeat_token, integration_key, runbook_url, service_id, group_id, description, auto_resolve, muted, enabled, created_at, updated_at
		 FROM monitors WHERE enabled = ? ORDER BY name`, s.d.BoolArg(true))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []*domain.Monitor
	for rows.Next() {
		m, err := scanMonitorRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

const monitorColumns = `id, org_id, name, type, config, interval_seconds, timeout_seconds, latency_warning_ms, latency_critical_ms, down_severity, degraded_severity, escalation_policy_id, heartbeat_token, integration_key, runbook_url, service_id, group_id, description, auto_resolve, muted, enabled, created_at, updated_at`

func (s *MonitorStore) ListEnabledPage(ctx context.Context, afterID string, limit int) ([]*domain.Monitor, error) {
	return s.queryMonitors(ctx,
		`SELECT `+monitorColumns+` FROM monitors WHERE enabled = ? AND id > ? ORDER BY id LIMIT ?`,
		s.d.BoolArg(true), afterID, limit)
}

func (s *MonitorStore) ListChangedSince(ctx context.Context, since time.Time, afterID string, limit int) ([]*domain.Monitor, error) {
	sinceArg := s.d.TimeArg(since)
	return s.queryMonitors(ctx,
		`SELECT `+monitorColumns+` FROM monitors
		 WHERE (updated_at, id) > (?, ?)
		 ORDER BY updated_at, id LIMIT ?`,
		sinceArg, afterID, limit)
}

func (s *MonitorStore) ListIDsActiveBetween(ctx context.Context, afterID string, from, to time.Time, limit int) ([]string, error) {
	return s.queryIDs(ctx,
		`SELECT m.id FROM monitors m WHERE m.id > ? AND (m.enabled = ? OR EXISTS (
			SELECT 1 FROM monitor_checks c WHERE c.monitor_id = m.id AND c.checked_at >= ? AND c.checked_at < ?))
		 ORDER BY m.id LIMIT ?`,
		afterID, s.d.BoolArg(true), s.d.TimeArg(from.UTC()), s.d.TimeArg(to.UTC()), limit)
}

func (s *MonitorStore) ListIDsByOrg(ctx context.Context, orgID, afterID string, limit int) ([]string, error) {
	return s.queryIDs(ctx, `SELECT id FROM monitors WHERE org_id = ? AND id > ? ORDER BY id LIMIT ?`, orgID, afterID, limit)
}

func (s *MonitorStore) queryIDs(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *MonitorStore) queryMonitors(ctx context.Context, query string, args ...any) ([]*domain.Monitor, error) {
	rows, err := s.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []*domain.Monitor
	for rows.Next() {
		m, err := scanMonitorRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *MonitorStore) Delete(ctx context.Context, id string) error {
	// alerts.monitor_id lacks ON DELETE CASCADE, so the monitor's alerts must
	// be removed first (mirrors org.Delete's ordering). alert_events and
	// alert_escalation_state cascade from the alert delete; the alert children
	// below reference alert_id or monitor_id without a foreign key, so they are
	// cleaned up explicitly to avoid orphaned rows.
	if err := afterMonitorDelete.readyFor(s.q); err != nil {
		return err
	}
	runDeleteExtras(ctx, s.q, monitorAlertCleanup, "monitor", id)
	runDeleteExtras(ctx, s.q, monitorDeleteExtras, "monitor", id)
	err := InTx(ctx, s.q, func(q Queryable) error {
		if _, err := q.ExecContext(ctx, `DELETE FROM alerts WHERE monitor_id = ?`, id); err != nil {
			return err
		}
		res, err := q.ExecContext(ctx, `DELETE FROM monitors WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if err := ExpectOneRow(res); err != nil {
			return err
		}
		return monitorDeleteRecorders.record(ctx, q, s.d, id)
	})
	if err != nil {
		return err
	}
	return runDeleteHooksAfterCommit(ctx, s.q, &afterMonitorDelete, id)
}

func (s *MonitorStore) SetLabels(ctx context.Context, monitorID string, labels map[string]string) error {
	if _, err := s.q.ExecContext(ctx, `DELETE FROM monitor_labels WHERE monitor_id = ?`, monitorID); err != nil {
		return err
	}
	for k, v := range labels {
		if _, err := s.q.ExecContext(ctx,
			`INSERT INTO monitor_labels (monitor_id, key, value) VALUES (?, ?, ?)`,
			monitorID, k, v); err != nil {
			return err
		}
	}
	return nil
}

func (s *MonitorStore) GetLabels(ctx context.Context, monitorID string) (map[string]string, error) {
	rows, err := s.q.QueryContext(ctx,
		`SELECT key, value FROM monitor_labels WHERE monitor_id = ?`, monitorID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	labels := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		labels[k] = v
	}
	return labels, rows.Err()
}

func (s *MonitorStore) GetLabelsByMonitors(ctx context.Context, monitorIDs []string) (map[string]map[string]string, error) {
	out := make(map[string]map[string]string)
	if len(monitorIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(monitorIDs))
	for i, id := range monitorIDs {
		args[i] = id
	}
	rows, err := s.q.QueryContext(ctx,
		`SELECT monitor_id, key, value FROM monitor_labels WHERE monitor_id IN (?`+strings.Repeat(", ?", len(monitorIDs)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, k, v string
		if err := rows.Scan(&id, &k, &v); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = make(map[string]string)
		}
		out[id][k] = v
	}
	return out, rows.Err()
}

func (s *MonitorStore) DeleteLabel(ctx context.Context, monitorID, key string) error {
	_, err := s.q.ExecContext(ctx,
		`DELETE FROM monitor_labels WHERE monitor_id = ? AND key = ?`, monitorID, key)
	return err
}

func (s *MonitorStore) ListDistinctLabels(ctx context.Context, orgID string, limit int) ([]store.MonitorLabel, error) {
	rows, err := s.q.QueryContext(ctx,
		`SELECT DISTINCT l.key, l.value FROM monitor_labels l
		 JOIN monitors m ON m.id = l.monitor_id
		 WHERE m.org_id = ?
		 ORDER BY l.key, l.value LIMIT ?`, orgID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []store.MonitorLabel{}
	for rows.Next() {
		var l store.MonitorLabel
		if err := rows.Scan(&l.Key, &l.Value); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func scanMonitorRow(r Scanner) (*domain.Monitor, error) {
	var m domain.Monitor
	var monType, config, downSev, degSev string
	var autoResolve, muted, enabled Bool
	var createdAt, updatedAt Time
	var heartbeatToken, integrationKey, runbookURL, serviceID, groupID sql.NullString
	err := r.Scan(&m.ID, &m.OrgID, &m.Name, &monType, &config, &m.IntervalSeconds, &m.TimeoutSeconds, &m.LatencyWarningMS, &m.LatencyCriticalMS, &downSev, &degSev, &m.EscalationPolicyID, &heartbeatToken, &integrationKey, &runbookURL, &serviceID, &groupID, &m.Description, &autoResolve, &muted, &enabled, &createdAt, &updatedAt)
	if err != nil {
		return nil, err
	}
	m.Type = domain.MonitorType(monType)
	// A monitor saved without a config has an empty column. An empty
	// RawMessage fails to marshal, which turned GET into a 200 with no body.
	if config != "" {
		m.Config = json.RawMessage(config)
	}
	m.DownSeverity = domain.Severity(downSev)
	m.DegradedSeverity = domain.Severity(degSev)
	m.HeartbeatToken = heartbeatToken.String
	m.IntegrationKey = integrationKey.String
	m.RunbookURL = runbookURL.String
	m.ServiceID = serviceID.String
	m.GroupID = groupID.String
	m.AutoResolve = bool(autoResolve)
	m.Muted = bool(muted)
	m.Enabled = bool(enabled)
	m.CreatedAt = createdAt.T
	m.UpdatedAt = updatedAt.T
	return &m, nil
}
