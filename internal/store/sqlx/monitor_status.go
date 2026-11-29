package sqlx

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

const (
	monitorStatusCols      = `monitor_id, org_id, status, latency_ms, status_code, error, last_checked_at, status_since, recent, last_ping_at, updated_at`
	monitorStatusColCount  = 11
	monitorStatusBatchSize = 500
	monitorStatusInChunk   = 500
)

type MonitorStatusStore struct {
	q Queryable
	d Dialect
}

func NewMonitorStatusStore(q Queryable, d Dialect) *MonitorStatusStore {
	return &MonitorStatusStore{q: q, d: d}
}

func (s *MonitorStatusStore) UpsertBatch(ctx context.Context, statuses []*domain.MonitorStatus) error {
	return s.upsertBatch(ctx, statuses, ">")
}

func (s *MonitorStatusStore) UpsertBatchAllowingSameTime(ctx context.Context, statuses []*domain.MonitorStatus) error {
	return s.upsertBatch(ctx, statuses, ">=")
}

func (s *MonitorStatusStore) upsertBatch(ctx context.Context, statuses []*domain.MonitorStatus, newerThan string) error {
	rowPlaceholders := "(" + strings.TrimSuffix(strings.Repeat("?, ", monitorStatusColCount), ", ") + ")"
	for start := 0; start < len(statuses); start += monitorStatusBatchSize {
		chunk := statuses[start:min(start+monitorStatusBatchSize, len(statuses))]
		args := make([]any, 0, len(chunk)*monitorStatusColCount)
		for _, m := range chunk {
			args = append(args, s.statusArgs(m)...)
		}
		query := `INSERT INTO monitor_status (` + monitorStatusCols + `) VALUES ` +
			strings.TrimSuffix(strings.Repeat(rowPlaceholders+", ", len(chunk)), ", ") +
			` ON CONFLICT (monitor_id) DO UPDATE SET
			   org_id = excluded.org_id,
			   status = excluded.status,
			   latency_ms = excluded.latency_ms,
			   status_code = excluded.status_code,
			   error = excluded.error,
			   last_checked_at = excluded.last_checked_at,
			   status_since = excluded.status_since,
			   recent = excluded.recent,
			   last_ping_at = CASE
			     WHEN monitor_status.last_ping_at IS NULL THEN excluded.last_ping_at
			     WHEN excluded.last_ping_at IS NULL THEN monitor_status.last_ping_at
			     WHEN excluded.last_ping_at > monitor_status.last_ping_at THEN excluded.last_ping_at
			     ELSE monitor_status.last_ping_at
			   END,
			   updated_at = excluded.updated_at
			 WHERE excluded.last_checked_at ` + newerThan + ` monitor_status.last_checked_at`
		if _, err := s.q.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

func (s *MonitorStatusStore) statusArgs(m *domain.MonitorStatus) []any {
	return []any{
		m.MonitorID, m.OrgID, string(m.Status), m.LatencyMS, m.StatusCode, m.Error,
		s.d.MillisTimeArg(m.LastCheckedAt), s.d.MillisTimeArg(m.StatusSince), m.Recent,
		s.d.MillisOptionalTimeArg(m.LastPingAt), s.d.MillisTimeArg(m.UpdatedAt),
	}
}

func (s *MonitorStatusStore) GetByMonitors(ctx context.Context, monitorIDs []string) (map[string]*domain.MonitorStatus, error) {
	out := make(map[string]*domain.MonitorStatus, len(monitorIDs))
	for start := 0; start < len(monitorIDs); start += monitorStatusInChunk {
		chunk := monitorIDs[start:min(start+monitorStatusInChunk, len(monitorIDs))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		rows, err := s.q.QueryContext(ctx,
			`SELECT `+monitorStatusCols+` FROM monitor_status WHERE monitor_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, err
		}
		err = collectStatuses(rows, out)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func collectStatuses(rows *sql.Rows, out map[string]*domain.MonitorStatus) error {
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		m, err := scanMonitorStatus(rows)
		if err != nil {
			return err
		}
		out[m.MonitorID] = m
	}
	return rows.Err()
}

func (s *MonitorStatusStore) Get(ctx context.Context, monitorID string) (*domain.MonitorStatus, error) {
	m, err := scanMonitorStatus(s.q.QueryRowContext(ctx,
		`SELECT `+monitorStatusCols+` FROM monitor_status WHERE monitor_id = ?`, monitorID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	return m, err
}

func (s *MonitorStatusStore) CountByStatus(ctx context.Context, orgID string) (map[domain.CheckStatus]int, error) {
	rows, err := s.q.QueryContext(ctx,
		`SELECT status, COUNT(*) FROM monitor_status WHERE org_id = ? GROUP BY status`, orgID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[domain.CheckStatus]int)
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, err
		}
		out[domain.CheckStatus(status)] = count
	}
	return out, rows.Err()
}

func (s *MonitorStatusStore) TouchPing(ctx context.Context, monitorID, orgID string, at time.Time) error {
	_, err := s.q.ExecContext(ctx,
		`INSERT INTO monitor_status (`+monitorStatusCols+`)
		 VALUES (?, ?, ?, 0, 0, '', ?, ?, '', ?, ?)
		 ON CONFLICT (monitor_id) DO UPDATE SET
		   last_ping_at = excluded.last_ping_at,
		   updated_at = excluded.updated_at
		 WHERE monitor_status.last_ping_at IS NULL OR excluded.last_ping_at > monitor_status.last_ping_at`,
		monitorID, orgID, string(domain.StatusUp),
		s.d.MillisTimeArg(at), s.d.MillisTimeArg(at), s.d.MillisTimeArg(at), s.d.MillisTimeArg(time.Now().UTC()))
	return err
}

func scanMonitorStatus(r Scanner) (*domain.MonitorStatus, error) {
	var m domain.MonitorStatus
	var status string
	var lastChecked, statusSince, lastPing, updated Time
	if err := r.Scan(&m.MonitorID, &m.OrgID, &status, &m.LatencyMS, &m.StatusCode, &m.Error,
		&lastChecked, &statusSince, &m.Recent, &lastPing, &updated); err != nil {
		return nil, err
	}
	m.Status = domain.CheckStatus(status)
	m.LastCheckedAt = lastChecked.T
	m.StatusSince = statusSince.T
	m.LastPingAt = lastPing.TimePtr()
	m.UpdatedAt = updated.T
	return &m, nil
}
