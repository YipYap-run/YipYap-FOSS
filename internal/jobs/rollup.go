package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

const (
	rollupLastHourKey   = "rollup_last_hour"
	rollupInterval      = time.Hour
	rollupMaxCatchUp    = 48
	rollupMonitorPage   = 500
	rollupHourlyPeriod  = "hourly"
	lastHourOfDay       = 23
	rollupTrailingHours = 6
)

func StartRollupAggregator(ctx context.Context, s store.Store, opts ...Option) {
	if resolveOptions(opts).disabled {
		return
	}
	go func() {
		ticker := time.NewTicker(rollupInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := runRollupsAsOf(ctx, s, time.Now().UTC()); err != nil {
					slog.Error("rollup aggregator: run failed", "error", err)
				}
			}
		}
	}()
	slog.Info("rollup aggregator started", "interval", rollupInterval.String())
}

func runRollupsAsOf(ctx context.Context, s store.Store, asOf time.Time) error {
	provider, ok := s.(store.JobStateProvider)
	if !ok {
		return errors.New("rollup aggregator: store has no job state")
	}
	state := provider.JobState()
	lastHour := asOf.UTC().Truncate(time.Hour).Add(-time.Hour)
	done, err := lastRolledHour(ctx, state)
	if err != nil {
		return err
	}
	first, last := rollupWindow(done, lastHour)
	if err := rollupRange(ctx, s, first, last); err != nil {
		return fmt.Errorf("rollup %s to %s: %w", first.Format(time.RFC3339), last.Format(time.RFC3339), err)
	}
	if done != nil && !last.After(*done) {
		return nil
	}
	return state.Set(ctx, rollupLastHourKey, last.Format(time.RFC3339))
}

func lastRolledHour(ctx context.Context, state store.JobStateStore) (*time.Time, error) {
	value, err := state.Get(ctx, rollupLastHourKey)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	done, err := time.Parse(time.RFC3339, value)
	if err != nil {
		slog.Warn("rollup aggregator: ignoring unparseable state", "key", rollupLastHourKey, "value", value, "error", err)
		return nil, nil
	}
	done = done.UTC()
	return &done, nil
}

func rollupWindow(done *time.Time, lastHour time.Time) (first, last time.Time) {
	first = lastHour.Add(-(rollupTrailingHours - 1) * time.Hour)
	if done != nil && done.Add(time.Hour).Before(first) {
		first = done.Add(time.Hour)
	}
	last = first.Add((rollupMaxCatchUp - 1) * time.Hour)
	if last.After(lastHour) {
		last = lastHour
	}
	return first, last
}

func rollupRange(ctx context.Context, s store.Store, first, last time.Time) error {
	from := first
	if days := completedDays(first, last); len(days) > 0 && days[0].Before(from) {
		from = days[0]
	}
	until := last.Add(time.Hour)
	after := ""
	for {
		ids, err := s.Monitors().ListIDsActiveBetween(ctx, after, from, until, rollupMonitorPage)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		after = ids[len(ids)-1]
		if err := rollupMonitors(ctx, s, ids, first, last); err != nil {
			return err
		}
	}
}

func rollupMonitors(ctx context.Context, s store.Store, ids []string, first, last time.Time) error {
	for hour := first; !hour.After(last); hour = hour.Add(time.Hour) {
		if err := ctx.Err(); err != nil {
			return err
		}
		hourly, err := s.Checks().AggregateRollups(ctx, ids, rollupHourlyPeriod, hour, hour.Add(time.Hour))
		if err != nil {
			return err
		}
		if err := upsertRollups(ctx, s, hourly); err != nil {
			return err
		}
	}
	for _, day := range completedDays(first, last) {
		daily, err := s.Checks().RollupDaily(ctx, ids, day)
		if err != nil {
			return err
		}
		if err := upsertRollups(ctx, s, daily); err != nil {
			return err
		}
	}
	return nil
}

func completedDays(first, last time.Time) []time.Time {
	var days []time.Time
	for day := first.Truncate(24 * time.Hour); !day.After(last); day = day.Add(24 * time.Hour) {
		if !day.Add(lastHourOfDay * time.Hour).After(last) {
			days = append(days, day)
		}
	}
	return days
}

func upsertRollups(ctx context.Context, s store.Store, rollups []*domain.MonitorRollup) error {
	if len(rollups) == 0 {
		return nil
	}
	return s.Checks().UpsertRollups(ctx, rollups)
}
