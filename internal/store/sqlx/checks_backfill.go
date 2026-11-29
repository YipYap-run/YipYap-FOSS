package sqlx

import (
	"context"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

type BackfillCursor struct {
	MonitorID string    `json:"monitor_id"`
	CheckedAt time.Time `json:"checked_at"`
	ID        string    `json:"id"`
}

func (c BackfillCursor) IsZero() bool {
	return c.MonitorID == "" && c.CheckedAt.IsZero() && c.ID == ""
}

func (c BackfillCursor) Before(monitorID string, checkedAt time.Time, id string) bool {
	if monitorID != c.MonitorID {
		return monitorID > c.MonitorID
	}
	if !checkedAt.Equal(c.CheckedAt) {
		return checkedAt.After(c.CheckedAt)
	}
	return id > c.ID
}

const backfillMonitorPage = 200

func (s *CheckStore) ListChecksAfter(ctx context.Context, after BackfillCursor, since time.Time, limit int) ([]*domain.MonitorCheck, error) {
	if s.yugabyte {
		return s.listChecksPerMonitor(ctx, after, since, limit)
	}
	query := `SELECT ` + checkCols + ` FROM monitor_checks WHERE 1 = 1`
	var args []any
	if !since.IsZero() {
		query += ` AND checked_at >= ?`
		args = append(args, s.d.TimeArg(since.UTC()))
	}
	if !after.IsZero() {
		query += ` AND (monitor_id, checked_at, id) > (?, ?, ?)`
		args = append(args, after.MonitorID, s.d.TimeArg(after.CheckedAt.UTC()), after.ID)
	}
	query += ` ORDER BY monitor_id, checked_at, id LIMIT ?`
	args = append(args, limit)
	return s.queryChecks(ctx, query, args)
}

func (s *CheckStore) listChecksPerMonitor(ctx context.Context, after BackfillCursor, since time.Time, limit int) ([]*domain.MonitorCheck, error) {
	var out []*domain.MonitorCheck
	if after.MonitorID != "" {
		rest, err := s.monitorChecksAfter(ctx, after, since, limit)
		if err != nil {
			return nil, err
		}
		out = rest
	}
	lastMonitorID := after.MonitorID
	for len(out) < limit {
		monitorIDs, err := s.monitorIDsWithChecksAfter(ctx, lastMonitorID, since, backfillMonitorPage)
		if err != nil {
			return nil, err
		}
		if len(monitorIDs) == 0 {
			break
		}
		for _, monitorID := range monitorIDs {
			if len(out) >= limit {
				break
			}
			checks, err := s.monitorChecksAfter(ctx, BackfillCursor{MonitorID: monitorID}, since, limit-len(out))
			if err != nil {
				return nil, err
			}
			out = append(out, checks...)
			lastMonitorID = monitorID
		}
	}
	return out, nil
}

func (s *CheckStore) monitorChecksAfter(ctx context.Context, after BackfillCursor, since time.Time, limit int) ([]*domain.MonitorCheck, error) {
	query := `SELECT ` + checkCols + ` FROM monitor_checks WHERE monitor_id = ?`
	args := []any{after.MonitorID}
	if !since.IsZero() {
		query += ` AND checked_at >= ?`
		args = append(args, s.d.TimeArg(since.UTC()))
	}
	if !after.CheckedAt.IsZero() || after.ID != "" {
		query += ` AND (checked_at, id) > (?, ?)`
		args = append(args, s.d.TimeArg(after.CheckedAt.UTC()), after.ID)
	}
	query += ` ORDER BY checked_at, id LIMIT ?`
	args = append(args, limit)
	return s.queryChecks(ctx, query, args)
}

func (s *CheckStore) monitorIDsWithChecksAfter(ctx context.Context, afterID string, since time.Time, limit int) ([]string, error) {
	exists := `SELECT 1 FROM monitor_checks c WHERE c.monitor_id = m.id`
	args := []any{afterID}
	if !since.IsZero() {
		exists += ` AND c.checked_at >= ?`
		args = append(args, s.d.TimeArg(since.UTC()))
	}
	args = append(args, limit)
	rows, err := s.q.QueryContext(ctx,
		`SELECT m.id FROM monitors m WHERE m.id > ? AND EXISTS (`+exists+`) ORDER BY m.id LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *CheckStore) queryChecks(ctx context.Context, query string, args []any) ([]*domain.MonitorCheck, error) {
	rows, err := s.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []*domain.MonitorCheck
	for rows.Next() {
		c, err := scanCheck(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *CheckStore) MonitorOrgIDs(ctx context.Context, monitorIDs []string) (map[string]string, error) {
	orgs := make(map[string]string, len(monitorIDs))
	for start := 0; start < len(monitorIDs); start += deleteBatchChunk {
		chunk := monitorIDs[start:min(start+deleteBatchChunk, len(monitorIDs))]
		rows, err := s.q.QueryContext(ctx,
			`SELECT id, org_id FROM monitors WHERE id IN (`+placeholders(len(chunk))+`)`,
			stringArgs(chunk)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, orgID string
			if err := rows.Scan(&id, &orgID); err != nil {
				_ = rows.Close()
				return nil, err
			}
			orgs[id] = orgID
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return orgs, nil
}
