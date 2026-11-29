package sqlite

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

func seedLatencyChecks(t *testing.T, s *SQLiteStore, monitorID string, hour time.Time, latencies []int, downIndex int) {
	t.Helper()
	for i, latency := range latencies {
		status := domain.StatusUp
		if i == downIndex {
			status = domain.StatusDown
		}
		c := &domain.MonitorCheck{
			ID:        uuid.NewString(),
			MonitorID: monitorID,
			Status:    status,
			LatencyMS: latency,
			CheckedAt: hour.Add(time.Duration(i+1) * time.Minute),
		}
		if err := s.Checks().Create(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
}

func rollupTestHour() time.Time {
	return time.Date(2100+int(uuid.New().ID()%800), 3, 4, 5, 0, 0, 0, time.UTC)
}

func TestAggregateRollupsGroupsByMonitor(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	first := createTestMonitor(t, s, org.ID)
	second := createTestMonitor(t, s, org.ID)
	hour := rollupTestHour()

	seedLatencyChecks(t, s, first.ID, hour, []int{10, 20, 30, 40, 50, 60, 70, 80, 90, 100}, 9)
	seedLatencyChecks(t, s, second.ID, hour, []int{7}, -1)
	boundary := &domain.MonitorCheck{ID: uuid.NewString(), MonitorID: first.ID, Status: domain.StatusUp, LatencyMS: 9999, CheckedAt: hour.Add(time.Hour)}
	if err := s.Checks().Create(ctx, boundary); err != nil {
		t.Fatal(err)
	}

	got, err := s.Checks().AggregateRollups(ctx, []string{first.ID, second.ID}, "hourly", hour, hour.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	byMonitor := map[string]*domain.MonitorRollup{}
	for _, r := range got {
		byMonitor[r.MonitorID] = r
	}
	if len(byMonitor) != 2 {
		t.Fatalf("rollups = %d, want 2", len(byMonitor))
	}
	r := byMonitor[first.ID]
	if r.Period != "hourly" || !r.PeriodStart.Equal(hour) || r.CheckCount != 10 || r.FailureCount != 1 || r.UptimePct != 90 || r.AvgLatencyMS != 55 {
		t.Fatalf("unexpected rollup: %+v", r)
	}
	if math.Abs(r.P95LatencyMS-100) > 1e-6 || math.Abs(r.P99LatencyMS-100) > 1e-6 {
		t.Fatalf("p95/p99 = %v/%v, want 100/100", r.P95LatencyMS, r.P99LatencyMS)
	}
	single := byMonitor[second.ID]
	if single.CheckCount != 1 || single.P95LatencyMS != 7 || single.P99LatencyMS != 7 {
		t.Fatalf("unexpected single-check rollup: %+v", single)
	}
}

func TestAggregateRollupsEmptyWindow(t *testing.T) {
	s := setupTestDB(t)
	org := createTestOrg(t, s)
	mon := createTestMonitor(t, s, org.ID)
	hour := rollupTestHour()

	got, err := s.Checks().AggregateRollups(context.Background(), []string{mon.ID}, "hourly", hour, hour.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("rollups = %d, want none", len(got))
	}
}

func TestRollupDailyCombinesHourly(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	mon := createTestMonitor(t, s, org.ID)
	day := rollupTestHour().Truncate(24 * time.Hour)

	hourly := []*domain.MonitorRollup{
		{MonitorID: mon.ID, Period: "hourly", PeriodStart: day.Add(time.Hour), UptimePct: 100, AvgLatencyMS: 10, P95LatencyMS: 20, P99LatencyMS: 30, CheckCount: 30, FailureCount: 0},
		{MonitorID: mon.ID, Period: "hourly", PeriodStart: day.Add(2 * time.Hour), UptimePct: 90, AvgLatencyMS: 50, P95LatencyMS: 80, P99LatencyMS: 90, CheckCount: 10, FailureCount: 1},
		{MonitorID: mon.ID, Period: "hourly", PeriodStart: day.Add(24 * time.Hour), UptimePct: 0, AvgLatencyMS: 999, P95LatencyMS: 999, P99LatencyMS: 999, CheckCount: 5, FailureCount: 5},
	}
	for _, r := range hourly {
		if err := s.Checks().UpsertRollup(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.Checks().RollupDaily(ctx, []string{mon.ID}, day)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("daily rollups = %d, want 1", len(got))
	}
	d := got[0]
	if d.Period != "daily" || !d.PeriodStart.Equal(day) || d.CheckCount != 40 || d.FailureCount != 1 || d.UptimePct != 97.5 || d.AvgLatencyMS != 20 || d.P95LatencyMS != 80 || d.P99LatencyMS != 90 {
		t.Fatalf("unexpected daily rollup: %+v", d)
	}
}

func TestDeleteOlderThanBatchSpansMonitors(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	first := createTestMonitor(t, s, org.ID)
	second := createTestMonitor(t, s, org.ID)
	untouched := createTestMonitor(t, s, org.ID)
	cutoff := rollupTestHour()

	for _, id := range []string{first.ID, second.ID, untouched.ID} {
		seedLatencyChecks(t, s, id, cutoff.Add(-2*time.Hour), []int{1, 2}, -1)
		seedLatencyChecks(t, s, id, cutoff, []int{3}, -1)
	}

	deleted, err := s.Checks().DeleteOlderThanBatch(ctx, []string{first.ID, second.ID}, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 4 {
		t.Fatalf("deleted = %d, want 4", deleted)
	}
	for id, want := range map[string]int64{first.ID: 1, second.ID: 1, untouched.ID: 3} {
		n, err := s.Checks().CountByMonitor(ctx, id, store.CheckFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Fatalf("monitor %s has %d checks, want %d", id, n, want)
		}
	}
}

func TestOrgCheckStatsUsesRollupsAndStatus(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	mon := createTestMonitor(t, s, org.ID)
	other := createTestMonitor(t, s, createTestOrg(t, s).ID)
	start := rollupTestHour()

	total, oldest, newest, err := s.Checks().OrgCheckStats(ctx, org.ID, start.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || oldest != nil || newest != nil {
		t.Fatalf("empty org stats = %d %v %v", total, oldest, newest)
	}

	rollups := []*domain.MonitorRollup{
		{MonitorID: mon.ID, Period: "hourly", PeriodStart: start, CheckCount: 60},
		{MonitorID: mon.ID, Period: "hourly", PeriodStart: start.Add(time.Hour), CheckCount: 40},
		{MonitorID: mon.ID, Period: "daily", PeriodStart: start.Truncate(24 * time.Hour), CheckCount: 100},
		{MonitorID: other.ID, Period: "hourly", PeriodStart: start.Add(-time.Hour), CheckCount: 7},
		{MonitorID: mon.ID, Period: "hourly", PeriodStart: start.Add(-48 * time.Hour), CheckCount: 1000},
	}
	for _, r := range rollups {
		if err := s.Checks().UpsertRollup(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	checkedAt := start.Add(3 * time.Hour)
	status := &domain.MonitorStatus{MonitorID: mon.ID, OrgID: org.ID, Status: domain.StatusUp, LastCheckedAt: checkedAt, StatusSince: start, UpdatedAt: checkedAt}
	if err := s.MonitorStatus().UpsertBatch(ctx, []*domain.MonitorStatus{status}); err != nil {
		t.Fatal(err)
	}

	total, oldest, newest, err = s.Checks().OrgCheckStats(ctx, org.ID, start.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if total != 100 {
		t.Fatalf("total = %d, want 100", total)
	}
	if oldest == nil || !oldest.Equal(start) {
		t.Fatalf("oldest = %v, want %v", oldest, start)
	}
	if newest == nil || !newest.Equal(checkedAt) {
		t.Fatalf("newest = %v, want %v", newest, checkedAt)
	}
}

func TestOrgListPageWalksEveryOrg(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	created := map[string]bool{}
	for i := 0; i < 5; i++ {
		created[createTestOrg(t, s).ID] = true
	}

	after := ""
	for {
		page, err := s.Orgs().ListPage(ctx, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, o := range page {
			delete(created, o.ID)
		}
		after = page[len(page)-1].ID
	}
	if len(created) != 0 {
		t.Fatalf("orgs missing from pages: %v", created)
	}
}
