package checkpersist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

const (
	StatusSeededKey     = "monitor_status_seeded"
	StatusSeedCursorKey = "monitor_status_seed_cursor"
	seedPageSize        = 500
	seedRetryBase       = time.Second
	seedRetryCeiling    = 30 * time.Second
	seedLookback        = 1095 * 24 * time.Hour
)

var errSeedTxWithoutJobState = errors.New("monitor status seed: transaction store has no job state")

type SeedLock interface {
	TryAcquire(ctx context.Context) (bool, error)
	Renew(ctx context.Context) error
	Release(ctx context.Context)
}

type seedCursor struct {
	UpdatedAt time.Time `json:"updated_at"`
	ID        string    `json:"id"`
}

func WaitForSeededStatuses(ctx context.Context, db store.Store, lock SeedLock) error {
	delay := seedRetryBase
	for {
		done, err := seedOnce(ctx, db, lock)
		if done {
			return nil
		}
		if err != nil {
			slog.Error("seed monitor status, retrying", "retry_in", delay, "error", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, seedRetryCeiling)
	}
}

func seedOnce(ctx context.Context, db store.Store, lock SeedLock) (bool, error) {
	seeded, err := statusesSeeded(ctx, db)
	if err != nil || seeded {
		return seeded, err
	}
	if lock == nil {
		err := SeedStatuses(ctx, db, nil)
		return err == nil, err
	}
	held, err := lock.TryAcquire(ctx)
	if err != nil || !held {
		return false, err
	}
	defer lock.Release(context.WithoutCancel(ctx))
	if err := SeedStatuses(ctx, db, lock.Renew); err != nil {
		return false, err
	}
	return true, nil
}

func statusesSeeded(ctx context.Context, db store.Store) (bool, error) {
	stateProvider, ok := db.(store.JobStateProvider)
	if !ok {
		return true, nil
	}
	if _, ok := db.(store.MonitorStatusProvider); !ok {
		return true, nil
	}
	_, err := stateProvider.JobState().Get(ctx, StatusSeededKey)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return false, fmt.Errorf("read %s: %w", StatusSeededKey, err)
}

func SeedStatuses(ctx context.Context, db store.Store, keepAlive func(context.Context) error) error {
	seeded, err := statusesSeeded(ctx, db)
	if err != nil || seeded {
		return err
	}
	state := db.(store.JobStateProvider).JobState()
	seeder := statusSeeder{db: db, statuses: db.(store.MonitorStatusProvider).MonitorStatus(), state: state, now: time.Now().UTC(), keepAlive: keepAlive}
	n, err := seeder.run(ctx)
	if err != nil {
		return err
	}
	slog.Info("monitor status seeded from check history", "monitors", n)
	return markSeeded(ctx, db, seeder.now)
}

func markSeeded(ctx context.Context, db store.Store, at time.Time) error {
	return db.Tx(ctx, func(tx store.Store) error {
		provider, ok := tx.(store.JobStateProvider)
		if !ok {
			return errSeedTxWithoutJobState
		}
		state := provider.JobState()
		if err := clearSeedCursor(ctx, state); err != nil {
			return err
		}
		return state.Set(ctx, StatusSeededKey, at.Format(time.RFC3339))
	})
}

func clearSeedCursor(ctx context.Context, state store.JobStateStore) error {
	if lister, ok := state.(store.JobStateLister); ok {
		return lister.Delete(ctx, StatusSeedCursorKey)
	}
	return state.Set(ctx, StatusSeedCursorKey, "")
}

type statusSeeder struct {
	db        store.Store
	statuses  store.MonitorStatusStore
	state     store.JobStateStore
	now       time.Time
	keepAlive func(context.Context) error
}

func (s statusSeeder) run(ctx context.Context) (int, error) {
	cursor, err := s.loadCursor(ctx)
	if err != nil {
		return 0, err
	}
	seeded := 0
	for {
		if s.keepAlive != nil {
			if err := s.keepAlive(ctx); err != nil {
				return seeded, fmt.Errorf("seed lease lost: %w", err)
			}
		}
		page, err := s.db.Monitors().ListChangedSince(ctx, cursor.UpdatedAt, cursor.ID, seedPageSize)
		if err != nil {
			return seeded, fmt.Errorf("list monitors after %q: %w", cursor.ID, err)
		}
		if len(page) == 0 {
			return seeded, nil
		}
		n, err := s.seedPage(ctx, page)
		if err != nil {
			return seeded, err
		}
		seeded += n
		last := page[len(page)-1]
		cursor = seedCursor{UpdatedAt: last.UpdatedAt, ID: last.ID}
		if err := s.saveCursor(ctx, cursor); err != nil {
			return seeded, err
		}
	}
}

func (s statusSeeder) loadCursor(ctx context.Context) (seedCursor, error) {
	var cursor seedCursor
	raw, err := s.state.Get(ctx, StatusSeedCursorKey)
	if errors.Is(err, store.ErrNotFound) || (err == nil && raw == "") {
		return cursor, nil
	}
	if err != nil {
		return cursor, fmt.Errorf("read %s: %w", StatusSeedCursorKey, err)
	}
	if err := json.Unmarshal([]byte(raw), &cursor); err != nil {
		slog.Warn("monitor status seed cursor unreadable, starting over", "error", err)
		return seedCursor{}, nil
	}
	return cursor, nil
}

func (s statusSeeder) saveCursor(ctx context.Context, cursor seedCursor) error {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return err
	}
	if err := s.state.Set(ctx, StatusSeedCursorKey, string(raw)); err != nil {
		return fmt.Errorf("save %s: %w", StatusSeedCursorKey, err)
	}
	return nil
}

func (s statusSeeder) seedPage(ctx context.Context, monitors []*domain.Monitor) (int, error) {
	ids := make([]string, len(monitors))
	for i, m := range monitors {
		ids[i] = m.ID
	}
	recent, err := s.db.Checks().ListRecentByMonitors(ctx, ids, recentLen)
	if err != nil {
		return 0, fmt.Errorf("recent checks: %w", err)
	}
	longRuns, err := s.longRunStarts(ctx, recent)
	if err != nil {
		return 0, err
	}
	var statuses []*domain.MonitorStatus
	for _, m := range monitors {
		checks := recent[m.ID]
		if len(checks) == 0 {
			continue
		}
		statuses = append(statuses, s.statusOf(ctx, m, checks, longRuns))
	}
	if len(statuses) == 0 {
		return 0, nil
	}
	if err := s.statuses.UpsertBatch(ctx, statuses); err != nil {
		return 0, fmt.Errorf("seed monitor status: %w", err)
	}
	return len(statuses), nil
}

func (s statusSeeder) longRunStarts(ctx context.Context, recent map[string][]*domain.MonitorCheck) (map[string]time.Time, error) {
	uniform := map[string]domain.CheckStatus{}
	for id, checks := range recent {
		if len(checks) == recentLen && sameStatus(checks) {
			uniform[id] = checks[0].Status
		}
	}
	if len(uniform) == 0 {
		return nil, nil
	}
	batcher, ok := s.db.Checks().(store.StatusSinceBatcher)
	if !ok {
		return nil, nil
	}
	starts, err := batcher.StatusSinceBatch(ctx, uniform, s.now.Add(-seedLookback))
	if err != nil {
		return nil, fmt.Errorf("status since: %w", err)
	}
	return starts, nil
}

func sameStatus(checks []*domain.MonitorCheck) bool {
	for _, c := range checks {
		if c.Status != checks[0].Status {
			return false
		}
	}
	return true
}

func (s statusSeeder) statusOf(ctx context.Context, m *domain.Monitor, newestFirst []*domain.MonitorCheck, longRuns map[string]time.Time) *domain.MonitorStatus {
	latest := newestFirst[0]
	st := &domain.MonitorStatus{
		MonitorID:     m.ID,
		OrgID:         m.OrgID,
		Status:        latest.Status,
		LatencyMS:     latest.LatencyMS,
		StatusCode:    latest.StatusCode,
		Error:         latest.Error,
		LastCheckedAt: latest.CheckedAt.UTC().Truncate(statusTimePrecision),
		StatusSince:   statusSince(newestFirst, longRuns[m.ID]),
		UpdatedAt:     s.now,
	}
	for i := len(newestFirst) - 1; i >= 0; i-- {
		st.Recent = PrependRecent(st.Recent, newestFirst[i].Status)
	}
	if m.Type == domain.MonitorHeartbeat {
		st.LastPingAt = s.lastPing(ctx, m.ID)
	}
	return st
}

func statusSince(newestFirst []*domain.MonitorCheck, longRunStart time.Time) time.Time {
	status := newestFirst[0].Status
	since := newestFirst[0].CheckedAt
	for _, c := range newestFirst {
		if c.Status != status {
			return since.UTC().Truncate(statusTimePrecision)
		}
		since = c.CheckedAt
	}
	if !longRunStart.IsZero() && longRunStart.Before(since) {
		since = longRunStart
	}
	return since.UTC().Truncate(statusTimePrecision)
}

func (s statusSeeder) lastPing(ctx context.Context, monitorID string) *time.Time {
	ping, err := s.db.Checks().GetLatestHeartbeatPing(ctx, monitorID)
	if err != nil || ping == nil {
		return nil
	}
	at := ping.CheckedAt.UTC().Truncate(statusTimePrecision)
	return &at
}
