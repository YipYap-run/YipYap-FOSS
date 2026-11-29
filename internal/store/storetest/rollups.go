package storetest

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

func testUpsertRollupsBatchesAndUpdates(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	first, second := f.NewMonitor(t, org.ID), f.NewMonitor(t, org.ID)
	hour := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	rollup := func(monitorID string, checks int) *domain.MonitorRollup {
		return &domain.MonitorRollup{MonitorID: monitorID, Period: "hourly", PeriodStart: hour, UptimePct: 100, CheckCount: checks}
	}
	if err := s.Checks().UpsertRollups(ctx, []*domain.MonitorRollup{rollup(first.ID, 1), rollup(second.ID, 2)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Checks().UpsertRollups(ctx, []*domain.MonitorRollup{rollup(first.ID, 3), rollup(first.ID, 4)}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Checks().GetRollupsBatch(ctx, []string{first.ID, second.ID}, "hourly")
	if err != nil {
		t.Fatal(err)
	}
	if len(got[first.ID]) != 1 || got[first.ID][0].CheckCount != 4 {
		t.Fatalf("first monitor rollups %+v, want one row updated to the last value 4", got[first.ID])
	}
	if len(got[second.ID]) != 1 || got[second.ID][0].CheckCount != 2 {
		t.Fatalf("second monitor rollups %+v, want its own row kept", got[second.ID])
	}
	if err := s.Checks().UpsertRollups(ctx, nil); err != nil {
		t.Fatalf("empty batch: %v", err)
	}
}

func testListIDsActiveBetweenSkipsIdlePausedMonitors(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	from := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	pause := func(withCheckAt *time.Time) string {
		m := f.NewMonitor(t, org.ID)
		m.Enabled = false
		if err := s.Monitors().Update(ctx, m); err != nil {
			t.Fatal(err)
		}
		if withCheckAt != nil {
			if err := s.Checks().CreateBatch(ctx, []*domain.MonitorCheck{{MonitorID: m.ID, Status: domain.StatusUp, CheckedAt: *withCheckAt}}); err != nil {
				t.Fatal(err)
			}
		}
		return m.ID
	}
	inWindow := from.Add(30 * time.Minute)
	beforeWindow := from.Add(-time.Hour)
	pausedWithChecks := pause(&inWindow)
	pausedIdle := pause(nil)
	pausedOldChecks := pause(&beforeWindow)
	active := f.NewMonitor(t, org.ID).ID

	var seen []string
	after := ""
	for {
		page, err := s.Monitors().ListIDsActiveBetween(ctx, after, from, from.Add(time.Hour), 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		if !slices.IsSorted(page) || page[0] <= after {
			t.Fatalf("page %v after %q is not an ascending keyset page", page, after)
		}
		seen = append(seen, page...)
		after = page[len(page)-1]
	}
	if !slices.Contains(seen, pausedWithChecks) || !slices.Contains(seen, active) {
		t.Fatalf("listed %v, want the active monitor and the paused one with checks in the window", seen)
	}
	if slices.Contains(seen, pausedIdle) || slices.Contains(seen, pausedOldChecks) {
		t.Fatalf("listed %v, want no paused monitor without checks in the window", seen)
	}
}
