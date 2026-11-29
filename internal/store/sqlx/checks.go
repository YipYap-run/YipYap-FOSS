package sqlx

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

const checkCols = `id, monitor_id, status, latency_ms, status_code, error, metadata, tls_expiry_at, checked_at`

// CheckStore implements store.CheckStore across SQL backends.
type CheckStore struct {
	q        Queryable
	db       *sql.DB
	yugabyte bool
	d        Dialect
}

// NewCheckStore returns a CheckStore bound to q. db and yugabyte enable
// follower-read transactions on YugabyteDB (nil db disables them).
func NewCheckStore(q Queryable, db *sql.DB, yugabyte bool, d Dialect) *CheckStore {
	return &CheckStore{q: q, db: db, yugabyte: yugabyte, d: d}
}

const createBatchChunk = 500

const checkColCount = 9

func (s *CheckStore) Create(ctx context.Context, c *domain.MonitorCheck) error {
	_, err := s.q.ExecContext(ctx,
		`INSERT INTO monitor_checks (`+checkCols+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.checkArgs(c)...,
	)
	return err
}

func (s *CheckStore) CreateBatch(ctx context.Context, checks []*domain.MonitorCheck) error {
	rowPlaceholders := "(" + strings.TrimSuffix(strings.Repeat("?, ", checkColCount), ", ") + ")"
	for start := 0; start < len(checks); start += createBatchChunk {
		chunk := checks[start:min(start+createBatchChunk, len(checks))]
		args := make([]any, 0, len(chunk)*checkColCount)
		for _, c := range chunk {
			args = append(args, s.checkArgs(c)...)
		}
		query := `INSERT INTO monitor_checks (` + checkCols + `) VALUES ` +
			strings.TrimSuffix(strings.Repeat(rowPlaceholders+", ", len(chunk)), ", ") +
			` ON CONFLICT (id) DO NOTHING`
		if _, err := s.q.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

func (s *CheckStore) checkArgs(c *domain.MonitorCheck) []any {
	id := c.ID
	if id == "" {
		id = domain.CheckID(c.MonitorID, c.CheckedAt)
	}
	return []any{
		id, c.MonitorID, string(c.Status), c.LatencyMS, c.StatusCode, c.Error, c.Metadata,
		s.d.OptionalTimeArg(c.TLSExpiry),
		s.d.TimeArg(c.CheckedAt),
	}
}

func (s *CheckStore) ListByMonitor(ctx context.Context, monitorID string, filter store.CheckFilter) ([]*domain.MonitorCheck, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}

	query := `SELECT ` + checkCols + ` FROM monitor_checks WHERE monitor_id = ?`
	args := []any{monitorID}

	if filter.Since != nil {
		query += " AND checked_at >= ?"
		args = append(args, s.d.TimeArg(filter.Since.UTC()))
	}
	if filter.Until != nil {
		query += " AND checked_at <= ?"
		args = append(args, s.d.TimeArg(filter.Until.UTC()))
	}
	if filter.Status != "" {
		query += " AND status = ?"
		args = append(args, filter.Status)
	}

	query += " ORDER BY checked_at DESC LIMIT ? OFFSET ?"
	args = append(args, limit, filter.Offset)

	q := s.q
	if s.yugabyte && s.db != nil {
		tx, err := FollowerReadTx(ctx, s.db)
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Commit() }()
		q = RebindingQueryable{Q: tx}
	}

	rows, err := q.QueryContext(ctx, query, args...)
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

func (s *CheckStore) GetLatest(ctx context.Context, monitorID string) (*domain.MonitorCheck, error) {
	c, err := scanCheck(s.q.QueryRowContext(ctx,
		`SELECT `+checkCols+` FROM monitor_checks WHERE monitor_id = ? ORDER BY checked_at DESC LIMIT 1`, monitorID))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, store.ErrNoChecks
		}
		return nil, err
	}
	return c, nil
}

func (s *CheckStore) GetLatestHeartbeatPing(ctx context.Context, monitorID string) (*domain.MonitorCheck, error) {
	c, err := scanCheck(s.q.QueryRowContext(ctx,
		`SELECT `+checkCols+`
		 FROM monitor_checks
		 WHERE monitor_id = ? AND status = 'up' AND metadata LIKE '%source_ip%'
		 ORDER BY checked_at DESC LIMIT 1`,
		monitorID))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return c, nil
}

func (s *CheckStore) GetLatestByStatus(ctx context.Context, monitorID string, status domain.CheckStatus) (*domain.MonitorCheck, error) {
	c, err := scanCheck(s.q.QueryRowContext(ctx,
		`SELECT `+checkCols+` FROM monitor_checks WHERE monitor_id = ? AND status = ? ORDER BY checked_at DESC LIMIT 1`,
		monitorID, string(status)))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return c, nil
}

func (s *CheckStore) GetLatestByMonitors(ctx context.Context, monitorIDs []string) (map[string]*domain.MonitorCheck, error) {
	if len(monitorIDs) == 0 {
		return map[string]*domain.MonitorCheck{}, nil
	}

	placeholders := strings.Repeat("?,", len(monitorIDs))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, len(monitorIDs))
	for i, id := range monitorIDs {
		args[i] = id
	}

	query := `SELECT mc.id, mc.monitor_id, mc.status, mc.latency_ms, mc.status_code, mc.error, mc.metadata, mc.tls_expiry_at, mc.checked_at
		FROM monitor_checks mc
		INNER JOIN (
			SELECT monitor_id, MAX(checked_at) AS max_checked_at
			FROM monitor_checks
			WHERE monitor_id IN (` + placeholders + `)
			GROUP BY monitor_id
		) latest ON mc.monitor_id = latest.monitor_id AND mc.checked_at = latest.max_checked_at`

	rows, err := s.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]*domain.MonitorCheck, len(monitorIDs))
	for rows.Next() {
		c, err := scanCheck(rows)
		if err != nil {
			return nil, err
		}
		out[c.MonitorID] = c
	}
	return out, rows.Err()
}

// recentChecksChunk caps how many monitors go into one UNION ALL statement,
// well under SQLite's 500-term compound select limit.
const recentChecksChunk = 100

// ListRecentByMonitors returns the newest perMonitor checks of each monitor.
// Each monitor gets its own ORDER BY ... LIMIT branch of one UNION ALL, so
// every branch reads only its newest rows from the (monitor_id, checked_at)
// index instead of ranking a monitor's whole history.
func (s *CheckStore) ListRecentByMonitors(ctx context.Context, monitorIDs []string, perMonitor int) (map[string][]*domain.MonitorCheck, error) {
	out := make(map[string][]*domain.MonitorCheck, len(monitorIDs))
	if len(monitorIDs) == 0 || perMonitor <= 0 {
		return out, nil
	}

	q := s.q
	if s.yugabyte && s.db != nil {
		tx, err := FollowerReadTx(ctx, s.db)
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Commit() }()
		q = RebindingQueryable{Q: tx}
	}

	for start := 0; start < len(monitorIDs); start += recentChecksChunk {
		end := min(start+recentChecksChunk, len(monitorIDs))
		var b strings.Builder
		args := make([]any, 0, 2*(end-start))
		for i, id := range monitorIDs[start:end] {
			if i > 0 {
				b.WriteString(" UNION ALL ")
			}
			fmt.Fprintf(&b, "SELECT * FROM (SELECT %s FROM monitor_checks WHERE monitor_id = ? ORDER BY checked_at DESC LIMIT ?) r%d", checkCols, i)
			args = append(args, id, perMonitor)
		}
		if err := s.collectRecent(ctx, q, b.String(), args, out); err != nil {
			return nil, err
		}
	}
	// UNION ALL does not promise branch order; restore newest first.
	for id, checks := range out {
		sort.SliceStable(checks, func(i, j int) bool { return checks[i].CheckedAt.After(checks[j].CheckedAt) })
		out[id] = checks
	}
	return out, nil
}

func (s *CheckStore) collectRecent(ctx context.Context, q Queryable, query string, args []any, out map[string][]*domain.MonitorCheck) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		c, err := scanCheck(rows)
		if err != nil {
			return err
		}
		out[c.MonitorID] = append(out[c.MonitorID], c)
	}
	return rows.Err()
}

func (s *CheckStore) GetStatusSince(ctx context.Context, monitorID string, status domain.CheckStatus) (*time.Time, error) {
	var checkedAt Time
	err := s.q.QueryRowContext(ctx,
		`SELECT checked_at FROM monitor_checks
		 WHERE monitor_id = ? AND status = ? AND checked_at > COALESCE(
		   (SELECT MAX(checked_at) FROM monitor_checks WHERE monitor_id = ? AND status != ?),
		   '0001-01-01'
		 )
		 ORDER BY checked_at ASC LIMIT 1`, monitorID, string(status), monitorID, string(status)).Scan(&checkedAt)
	if err != nil {
		return nil, err
	}
	return checkedAt.TimePtr(), nil
}

func (s *CheckStore) CreateRollup(ctx context.Context, r *domain.MonitorRollup) error {
	_, err := s.q.ExecContext(ctx,
		`INSERT INTO monitor_rollups (monitor_id, period, period_start, uptime_pct, avg_latency_ms, p95_latency_ms, p99_latency_ms, check_count, failure_count)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.MonitorID, r.Period, s.d.TimeArg(r.PeriodStart),
		r.UptimePct, r.AvgLatencyMS, r.P95LatencyMS, r.P99LatencyMS,
		r.CheckCount, r.FailureCount)
	return err
}

const rollupUpsertColumns = `monitor_id, period, period_start, uptime_pct, avg_latency_ms, p95_latency_ms, p99_latency_ms, check_count, failure_count`

const rollupUpsertConflict = ` ON CONFLICT (monitor_id, period, period_start) DO UPDATE SET
		   uptime_pct = excluded.uptime_pct,
		   avg_latency_ms = excluded.avg_latency_ms,
		   p95_latency_ms = excluded.p95_latency_ms,
		   p99_latency_ms = excluded.p99_latency_ms,
		   check_count = excluded.check_count,
		   failure_count = excluded.failure_count`

const rollupUpsertChunk = 500

func (s *CheckStore) UpsertRollup(ctx context.Context, r *domain.MonitorRollup) error {
	return s.UpsertRollups(ctx, []*domain.MonitorRollup{r})
}

func (s *CheckStore) UpsertRollups(ctx context.Context, rollups []*domain.MonitorRollup) error {
	for chunk := range slices.Chunk(lastRollupPerKey(rollups), rollupUpsertChunk) {
		row := "(" + placeholders(9) + ")"
		args := make([]any, 0, len(chunk)*9)
		for _, r := range chunk {
			args = append(args, r.MonitorID, r.Period, s.d.TimeArg(r.PeriodStart),
				r.UptimePct, r.AvgLatencyMS, r.P95LatencyMS, r.P99LatencyMS,
				r.CheckCount, r.FailureCount)
		}
		query := `INSERT INTO monitor_rollups (` + rollupUpsertColumns + `) VALUES ` +
			strings.TrimSuffix(strings.Repeat(row+", ", len(chunk)), ", ") + rollupUpsertConflict
		if _, err := s.q.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

type rollupKey struct {
	monitorID, period string
	start             time.Time
}

func lastRollupPerKey(rollups []*domain.MonitorRollup) []*domain.MonitorRollup {
	position := make(map[rollupKey]int, len(rollups))
	out := make([]*domain.MonitorRollup, 0, len(rollups))
	for _, r := range rollups {
		key := rollupKey{monitorID: r.MonitorID, period: r.Period, start: r.PeriodStart.UTC()}
		if i, seen := position[key]; seen {
			out[i] = r
			continue
		}
		position[key] = len(out)
		out = append(out, r)
	}
	return out
}

func (s *CheckStore) GetRollups(ctx context.Context, monitorID, period string) ([]*domain.MonitorRollup, error) {
	q := s.q
	if s.yugabyte && s.db != nil {
		tx, err := FollowerReadTx(ctx, s.db)
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Commit() }()
		q = RebindingQueryable{Q: tx}
	}

	rows, err := q.QueryContext(ctx,
		`SELECT monitor_id, period, period_start, uptime_pct, avg_latency_ms, p95_latency_ms, p99_latency_ms, check_count, failure_count
		 FROM monitor_rollups WHERE monitor_id = ? AND period = ? ORDER BY period_start ASC`,
		monitorID, period)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []*domain.MonitorRollup
	for rows.Next() {
		r, err := scanRollup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

const rollupBatchChunk = 500

func (s *CheckStore) GetRollupsBatch(ctx context.Context, monitorIDs []string, period string) (map[string][]*domain.MonitorRollup, error) {
	out := make(map[string][]*domain.MonitorRollup, len(monitorIDs))
	if len(monitorIDs) == 0 {
		return out, nil
	}

	q := s.q
	if s.yugabyte && s.db != nil {
		tx, err := FollowerReadTx(ctx, s.db)
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Commit() }()
		q = RebindingQueryable{Q: tx}
	}

	for start := 0; start < len(monitorIDs); start += rollupBatchChunk {
		chunk := monitorIDs[start:min(start+rollupBatchChunk, len(monitorIDs))]
		if err := s.appendRollups(ctx, q, chunk, period, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *CheckStore) appendRollups(ctx context.Context, q Queryable, monitorIDs []string, period string, out map[string][]*domain.MonitorRollup) error {
	args := make([]any, 0, len(monitorIDs)+1)
	args = append(args, period)
	for _, id := range monitorIDs {
		args = append(args, id)
	}
	rows, err := q.QueryContext(ctx,
		`SELECT monitor_id, period, period_start, uptime_pct, avg_latency_ms, p95_latency_ms, p99_latency_ms, check_count, failure_count
		 FROM monitor_rollups WHERE period = ? AND monitor_id IN (?`+strings.Repeat(", ?", len(monitorIDs)-1)+`)
		 ORDER BY monitor_id, period_start ASC`,
		args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		r, err := scanRollup(rows)
		if err != nil {
			return err
		}
		out[r.MonitorID] = append(out[r.MonitorID], r)
	}
	return rows.Err()
}

func scanRollup(rows Scanner) (*domain.MonitorRollup, error) {
	var r domain.MonitorRollup
	var periodStart Time
	if err := rows.Scan(&r.MonitorID, &r.Period, &periodStart, &r.UptimePct, &r.AvgLatencyMS, &r.P95LatencyMS, &r.P99LatencyMS, &r.CheckCount, &r.FailureCount); err != nil {
		return nil, err
	}
	r.PeriodStart = periodStart.T
	return &r, nil
}

func (s *CheckStore) CountByMonitor(ctx context.Context, monitorID string, filter store.CheckFilter) (int64, error) {
	query := `SELECT COUNT(*) FROM monitor_checks WHERE monitor_id = ?`
	args := []any{monitorID}

	if filter.Since != nil {
		query += " AND checked_at >= ?"
		args = append(args, s.d.TimeArg(filter.Since.UTC()))
	}
	if filter.Until != nil {
		query += " AND checked_at <= ?"
		args = append(args, s.d.TimeArg(filter.Until.UTC()))
	}
	if filter.Status != "" {
		query += " AND status = ?"
		args = append(args, filter.Status)
	}

	q := s.q
	if s.yugabyte && s.db != nil {
		tx, err := FollowerReadTx(ctx, s.db)
		if err != nil {
			return 0, err
		}
		defer func() { _ = tx.Commit() }()
		q = RebindingQueryable{Q: tx}
	}

	var count int64
	err := q.QueryRowContext(ctx, query, args...).Scan(&count)
	return count, err
}

func (s *CheckStore) PruneBefore(ctx context.Context, monitorID string, before time.Time) (int64, error) {
	res, err := s.q.ExecContext(ctx,
		`DELETE FROM monitor_checks WHERE monitor_id = ? AND checked_at < ?`,
		monitorID, s.d.TimeArg(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

const deleteBatchChunk = 500

func (s *CheckStore) DeleteOlderThanBatch(ctx context.Context, monitorIDs []string, cutoff time.Time) (int64, error) {
	var deleted int64
	for start := 0; start < len(monitorIDs); start += deleteBatchChunk {
		chunk := monitorIDs[start:min(start+deleteBatchChunk, len(monitorIDs))]
		args := append(stringArgs(chunk), s.d.TimeArg(cutoff))
		res, err := s.q.ExecContext(ctx,
			`DELETE FROM monitor_checks WHERE monitor_id IN (`+placeholders(len(chunk))+`) AND checked_at < ?`, args...)
		if err != nil {
			return deleted, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return deleted, err
		}
		deleted += n
	}
	return deleted, nil
}

func stringArgs(values []string) []any {
	args := make([]any, len(values), len(values)+1)
	for i, v := range values {
		args[i] = v
	}
	return args
}

func (s *CheckStore) readQueryable(ctx context.Context) (Queryable, func(), error) {
	if !s.yugabyte || s.db == nil {
		return s.q, func() {}, nil
	}
	tx, err := FollowerReadTx(ctx, s.db)
	if err != nil {
		return nil, nil, err
	}
	return RebindingQueryable{Q: tx}, func() { _ = tx.Commit() }, nil
}

func (s *CheckStore) AggregateRollups(ctx context.Context, monitorIDs []string, period string, start, end time.Time) ([]*domain.MonitorRollup, error) {
	q, done, err := s.readQueryable(ctx)
	if err != nil {
		return nil, err
	}
	defer done()

	var out []*domain.MonitorRollup
	for from := 0; from < len(monitorIDs); from += rollupBatchChunk {
		chunk := monitorIDs[from:min(from+rollupBatchChunk, len(monitorIDs))]
		rollups, err := s.aggregateChunk(ctx, q, chunk, period, start, end)
		if err != nil {
			return nil, err
		}
		out = append(out, rollups...)
	}
	return out, nil
}

func (s *CheckStore) aggregateChunk(ctx context.Context, q Queryable, monitorIDs []string, period string, start, end time.Time) ([]*domain.MonitorRollup, error) {
	percentiles := `0, 0`
	if s.d.NativePercentile {
		percentiles = `percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms),
		        percentile_cont(0.99) WITHIN GROUP (ORDER BY latency_ms)`
	}
	args := append(stringArgs(monitorIDs), s.d.TimeArg(start.UTC()), s.d.TimeArg(end.UTC()))
	rows, err := q.QueryContext(ctx,
		`SELECT monitor_id, COUNT(*), SUM(CASE WHEN status = 'up' THEN 1 ELSE 0 END), AVG(latency_ms), `+percentiles+`
		 FROM monitor_checks
		 WHERE monitor_id IN (`+placeholders(len(monitorIDs))+`) AND checked_at >= ? AND checked_at < ?
		 GROUP BY monitor_id ORDER BY monitor_id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []*domain.MonitorRollup
	for rows.Next() {
		var r domain.MonitorRollup
		var upCount int
		if err := rows.Scan(&r.MonitorID, &r.CheckCount, &upCount, &r.AvgLatencyMS, &r.P95LatencyMS, &r.P99LatencyMS); err != nil {
			return nil, err
		}
		r.Period = period
		r.PeriodStart = start.UTC()
		r.FailureCount = r.CheckCount - upCount
		r.UptimePct = float64(upCount) / float64(r.CheckCount) * 100
		out = append(out, &r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !s.d.NativePercentile {
		if err := s.fillNearestRankPercentiles(ctx, q, monitorIDs, start, end, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *CheckStore) fillNearestRankPercentiles(ctx context.Context, q Queryable, monitorIDs []string, start, end time.Time, rollups []*domain.MonitorRollup) error {
	args := append(stringArgs(monitorIDs), s.d.TimeArg(start.UTC()), s.d.TimeArg(end.UTC()))
	rows, err := q.QueryContext(ctx,
		`SELECT monitor_id, latency_ms FROM monitor_checks
		 WHERE monitor_id IN (`+placeholders(len(monitorIDs))+`) AND checked_at >= ? AND checked_at < ?
		 ORDER BY monitor_id, latency_ms`, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	latencies := make(map[string][]int, len(rollups))
	for rows.Next() {
		var monitorID string
		var latency int
		if err := rows.Scan(&monitorID, &latency); err != nil {
			return err
		}
		latencies[monitorID] = append(latencies[monitorID], latency)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range rollups {
		r.P95LatencyMS = nearestRank(latencies[r.MonitorID], 0.95)
		r.P99LatencyMS = nearestRank(latencies[r.MonitorID], 0.99)
	}
	return nil
}

func nearestRank(sorted []int, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := min(max(int(math.Ceil(p*float64(len(sorted))))-1, 0), len(sorted)-1)
	return float64(sorted[rank])
}

func (s *CheckStore) RollupDaily(ctx context.Context, monitorIDs []string, day time.Time) ([]*domain.MonitorRollup, error) {
	q, done, err := s.readQueryable(ctx)
	if err != nil {
		return nil, err
	}
	defer done()

	dayStart := day.UTC().Truncate(24 * time.Hour)
	var out []*domain.MonitorRollup
	for from := 0; from < len(monitorIDs); from += rollupBatchChunk {
		chunk := monitorIDs[from:min(from+rollupBatchChunk, len(monitorIDs))]
		rollups, err := s.dailyChunk(ctx, q, chunk, dayStart)
		if err != nil {
			return nil, err
		}
		out = append(out, rollups...)
	}
	return out, nil
}

func (s *CheckStore) dailyChunk(ctx context.Context, q Queryable, monitorIDs []string, dayStart time.Time) ([]*domain.MonitorRollup, error) {
	args := append(stringArgs(monitorIDs), s.d.TimeArg(dayStart), s.d.TimeArg(dayStart.Add(24*time.Hour)))
	rows, err := q.QueryContext(ctx,
		`SELECT monitor_id, SUM(check_count), SUM(failure_count),
		        SUM(avg_latency_ms * check_count), MAX(p95_latency_ms), MAX(p99_latency_ms)
		 FROM monitor_rollups
		 WHERE period = 'hourly' AND monitor_id IN (`+placeholders(len(monitorIDs))+`)
		   AND period_start >= ? AND period_start < ?
		 GROUP BY monitor_id HAVING SUM(check_count) > 0 ORDER BY monitor_id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []*domain.MonitorRollup
	for rows.Next() {
		var r domain.MonitorRollup
		var latencyWeight float64
		if err := rows.Scan(&r.MonitorID, &r.CheckCount, &r.FailureCount, &latencyWeight, &r.P95LatencyMS, &r.P99LatencyMS); err != nil {
			return nil, err
		}
		r.Period = "daily"
		r.PeriodStart = dayStart
		r.UptimePct = float64(r.CheckCount-r.FailureCount) / float64(r.CheckCount) * 100
		r.AvgLatencyMS = latencyWeight / float64(r.CheckCount)
		out = append(out, &r)
	}
	return out, rows.Err()
}

func (s *CheckStore) OrgCheckStats(ctx context.Context, orgID string, since time.Time) (int64, *time.Time, *time.Time, error) {
	q, done, err := s.readQueryable(ctx)
	if err != nil {
		return 0, nil, nil, err
	}
	defer done()

	var total int64
	var oldest, newest Time
	err = q.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(r.check_count), 0), MIN(r.period_start)
		 FROM monitor_rollups r JOIN monitors m ON m.id = r.monitor_id
		 WHERE m.org_id = ? AND r.period = 'hourly' AND r.period_start >= ?`, orgID, s.d.TimeArg(since.UTC())).Scan(&total, &oldest)
	if err != nil {
		return 0, nil, nil, err
	}
	err = q.QueryRowContext(ctx,
		`SELECT MAX(last_checked_at) FROM monitor_status WHERE org_id = ?`, orgID).Scan(&newest)
	if err != nil {
		return 0, nil, nil, err
	}
	return total, oldest.TimePtr(), newest.TimePtr(), nil
}

func scanCheck(r Scanner) (*domain.MonitorCheck, error) {
	var c domain.MonitorCheck
	var status string
	var tlsExpiry, checkedAt Time
	if err := r.Scan(&c.ID, &c.MonitorID, &status, &c.LatencyMS, &c.StatusCode, &c.Error, &c.Metadata, &tlsExpiry, &checkedAt); err != nil {
		return nil, err
	}
	c.Status = domain.CheckStatus(status)
	c.CheckedAt = checkedAt.T
	c.TLSExpiry = tlsExpiry.TimePtr()
	return &c, nil
}

var checkStatuses = []domain.CheckStatus{domain.StatusUp, domain.StatusDown, domain.StatusDegraded}

func otherStatuses(status domain.CheckStatus) []domain.CheckStatus {
	others := make([]domain.CheckStatus, 0, len(checkStatuses))
	for _, st := range checkStatuses {
		if st != status {
			others = append(others, st)
		}
	}
	return others
}

func statusSinceBatchQuery(pairs int) string {
	values := strings.TrimSuffix(strings.Repeat("(?, ?), ", pairs), ", ")
	return `SELECT runs.monitor_id, (SELECT c.checked_at FROM monitor_checks c
		WHERE c.monitor_id = runs.monitor_id AND c.checked_at > runs.last_other
		ORDER BY c.checked_at ASC LIMIT 1)
		FROM (SELECT v.column1 AS monitor_id, MAX(COALESCE((SELECT MAX(o.checked_at) FROM monitor_checks o
			WHERE o.monitor_id = v.column1 AND o.status = v.column2 AND o.checked_at >= ?), ?)) AS last_other
			FROM (VALUES ` + values + `) AS v GROUP BY v.column1) AS runs`
}

func (s *CheckStore) StatusSinceBatch(ctx context.Context, latest map[string]domain.CheckStatus, notBefore time.Time) (map[string]time.Time, error) {
	out := make(map[string]time.Time, len(latest))
	if len(latest) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(latest))
	for id := range latest {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	args := []any{s.d.TimeArg(notBefore), s.d.TimeArg(notBefore.Add(-time.Millisecond))}
	pairs := 0
	for _, id := range ids {
		for _, other := range otherStatuses(latest[id]) {
			args = append(args, id, string(other))
			pairs++
		}
	}
	rows, err := s.q.QueryContext(ctx, statusSinceBatchQuery(pairs), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var since Time
		if err := rows.Scan(&id, &since); err != nil {
			return nil, err
		}
		if !since.T.IsZero() {
			out[id] = since.T
		}
	}
	return out, rows.Err()
}
