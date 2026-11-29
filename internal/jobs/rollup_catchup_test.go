package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

func jobStateOf(t *testing.T, s store.Store) store.JobStateStore {
	t.Helper()
	p, ok := s.(store.JobStateProvider)
	if !ok {
		t.Fatal("store has no job state")
	}
	return p.JobState()
}

func TestRollupCatchesUpMissedHours(t *testing.T) {
	s := newRollupTestStore(t)
	ctx := context.Background()
	monitorID := seedRollupOrgMonitor(t, s)

	lastDone := time.Date(2026, 5, 24, 1, 0, 0, 0, time.UTC)
	if err := jobStateOf(t, s).Set(ctx, rollupLastHourKey, lastDone.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	for h := 2; h <= 6; h++ {
		seedCheckAt(t, s, monitorID, time.Date(2026, 5, 24, h, 10, 0, 0, time.UTC))
	}

	asOf := time.Date(2026, 5, 24, 7, 5, 0, 0, time.UTC)
	if err := runRollupsAsOf(ctx, s, asOf); err != nil {
		t.Fatal(err)
	}

	rollups, err := s.Checks().GetRollups(ctx, monitorID, "hourly")
	if err != nil {
		t.Fatal(err)
	}
	if len(rollups) != 5 {
		t.Fatalf("hourly rollups = %d, want 5 missed hours", len(rollups))
	}
	state, err := jobStateOf(t, s).Get(ctx, rollupLastHourKey)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 5, 24, 6, 0, 0, 0, time.UTC).Format(time.RFC3339)
	if state != want {
		t.Fatalf("state = %s, want %s", state, want)
	}
}

func TestRollupCatchUpIsCappedAt48Hours(t *testing.T) {
	s := newRollupTestStore(t)
	ctx := context.Background()
	monitorID := seedRollupOrgMonitor(t, s)

	lastDone := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	if err := jobStateOf(t, s).Set(ctx, rollupLastHourKey, lastDone.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	for h := 1; h <= 100; h++ {
		seedCheckAt(t, s, monitorID, lastDone.Add(time.Duration(h)*time.Hour).Add(time.Minute))
	}
	asOf := time.Date(2026, 5, 10, 12, 5, 0, 0, time.UTC)

	if err := runRollupsAsOf(ctx, s, asOf); err != nil {
		t.Fatal(err)
	}
	rollups, err := s.Checks().GetRollups(ctx, monitorID, "hourly")
	if err != nil {
		t.Fatal(err)
	}
	if len(rollups) != 48 {
		t.Fatalf("hourly rollups = %d, want 48", len(rollups))
	}
	if want := lastDone.Add(time.Hour); !rollups[0].PeriodStart.Equal(want) {
		t.Fatalf("first rolled hour = %v, want oldest %v", rollups[0].PeriodStart, want)
	}
	wantLast := lastDone.Add(48 * time.Hour)
	if !rollups[47].PeriodStart.Equal(wantLast) {
		t.Fatalf("last rolled hour = %v, want %v", rollups[47].PeriodStart, wantLast)
	}
	state, err := jobStateOf(t, s).Get(ctx, rollupLastHourKey)
	if err != nil {
		t.Fatal(err)
	}
	if state != wantLast.Format(time.RFC3339) {
		t.Fatalf("state = %s, want %s", state, wantLast.Format(time.RFC3339))
	}

	if err := runRollupsAsOf(ctx, s, asOf); err != nil {
		t.Fatal(err)
	}
	rollups, err = s.Checks().GetRollups(ctx, monitorID, "hourly")
	if err != nil {
		t.Fatal(err)
	}
	if len(rollups) != 96 {
		t.Fatalf("hourly rollups after second run = %d, want 96", len(rollups))
	}
}

func TestLateCheckCountedOnNextRun(t *testing.T) {
	s := newRollupTestStore(t)
	ctx := context.Background()
	monitorID := seedRollupOrgMonitor(t, s)
	dayStart := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	seedCheckAt(t, s, monitorID, dayStart.Add(22*time.Hour+10*time.Minute))

	if err := runRollupsAsOf(ctx, s, dayStart.Add(24*time.Hour+5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	seedCheckAt(t, s, monitorID, dayStart.Add(22*time.Hour+40*time.Minute))
	if err := runRollupsAsOf(ctx, s, dayStart.Add(25*time.Hour+5*time.Minute)); err != nil {
		t.Fatal(err)
	}

	hourly, err := s.Checks().GetRollups(ctx, monitorID, "hourly")
	if err != nil {
		t.Fatal(err)
	}
	if len(hourly) != 1 || hourly[0].CheckCount != 2 {
		t.Fatalf("hourly rollups after late check: %+v", hourly)
	}
	daily, err := s.Checks().GetRollups(ctx, monitorID, "daily")
	if err != nil {
		t.Fatal(err)
	}
	if len(daily) != 1 || daily[0].CheckCount != 2 {
		t.Fatalf("daily rollups after late check: %+v", daily)
	}
}

func TestDailyRollupFromHourly(t *testing.T) {
	s := newRollupTestStore(t)
	ctx := context.Background()
	monitorID := seedRollupOrgMonitor(t, s)

	dayStart := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	if err := jobStateOf(t, s).Set(ctx, rollupLastHourKey, dayStart.Add(-time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	statuses := []domain.CheckStatus{domain.StatusUp, domain.StatusDown, domain.StatusUp, domain.StatusUp}
	for i, st := range statuses {
		c := &domain.MonitorCheck{MonitorID: monitorID, Status: st, LatencyMS: (i + 1) * 10, CheckedAt: dayStart.Add(time.Duration(i*5) * time.Hour)}
		if err := s.Checks().Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}

	asOf := time.Date(2026, 5, 24, 0, 5, 0, 0, time.UTC)
	if err := runRollupsAsOf(ctx, s, asOf); err != nil {
		t.Fatal(err)
	}

	daily, err := s.Checks().GetRollups(ctx, monitorID, "daily")
	if err != nil {
		t.Fatal(err)
	}
	if len(daily) != 1 {
		t.Fatalf("daily rollups = %d, want 1", len(daily))
	}
	d := daily[0]
	if !d.PeriodStart.Equal(dayStart) || d.CheckCount != 4 || d.FailureCount != 1 || d.UptimePct != 75 || d.AvgLatencyMS != 25 {
		t.Fatalf("unexpected daily rollup: %+v", d)
	}
}
