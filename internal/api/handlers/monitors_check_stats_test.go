package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

func TestCheckStatsCountsAllMonitors(t *testing.T) {
	f := newListFixture(t)
	ctx := context.Background()
	const monitorCount = 1500
	var first *domain.Monitor
	for i := 0; i < monitorCount; i++ {
		m := f.addMonitor("stats", domain.MonitorHTTP, nil)
		if first == nil {
			first = m
		}
	}
	oldest := f.now.Add(-48 * time.Hour).Truncate(time.Hour)
	rollups := []*domain.MonitorRollup{
		{MonitorID: first.ID, Period: "hourly", PeriodStart: oldest, CheckCount: 60},
		{MonitorID: first.ID, Period: "hourly", PeriodStart: oldest.Add(time.Hour), CheckCount: 40},
	}
	for _, r := range rollups {
		if err := f.s.Checks().UpsertRollup(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	f.setStatus(first, domain.StatusUp, 10, "u")

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/monitors/check-stats", nil).WithContext(f.ctx())
	handlers.NewMonitorHandler(f.s).CheckStats(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var got struct {
		MonitorCount int        `json:"monitor_count"`
		TotalChecks  int64      `json:"total_checks"`
		Oldest       *time.Time `json:"oldest"`
		Newest       *time.Time `json:"newest"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.MonitorCount != monitorCount {
		t.Fatalf("monitor_count = %d, want %d", got.MonitorCount, monitorCount)
	}
	if got.TotalChecks != 100 {
		t.Fatalf("total_checks = %d, want 100", got.TotalChecks)
	}
	if got.Oldest == nil || !got.Oldest.Equal(oldest) {
		t.Fatalf("oldest = %v, want %v", got.Oldest, oldest)
	}
	if got.Newest == nil || !got.Newest.Equal(f.now.Add(-time.Minute)) {
		t.Fatalf("newest = %v, want %v", got.Newest, f.now.Add(-time.Minute))
	}
}

func TestCheckStatsBoundedByRetention(t *testing.T) {
	f := newListFixture(t)
	ctx := context.Background()
	m := f.addMonitor("bounded", domain.MonitorHTTP, nil)
	ancient := f.now.AddDate(0, 0, -400).Truncate(time.Hour)
	recent := f.now.Add(-2 * time.Hour).Truncate(time.Hour)
	for _, r := range []*domain.MonitorRollup{
		{MonitorID: m.ID, Period: "hourly", PeriodStart: ancient, CheckCount: 5000},
		{MonitorID: m.ID, Period: "hourly", PeriodStart: recent, CheckCount: 30},
	} {
		if err := f.s.Checks().UpsertRollup(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/monitors/check-stats", nil).WithContext(f.ctx())
	handlers.NewMonitorHandler(f.s).CheckStats(w, r)
	var got struct {
		TotalChecks int64      `json:"total_checks"`
		Oldest      *time.Time `json:"oldest"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.TotalChecks != 30 {
		t.Fatalf("total_checks = %d, want 30 (retained window only)", got.TotalChecks)
	}
	if got.Oldest == nil || !got.Oldest.Equal(recent) {
		t.Fatalf("oldest = %v, want %v", got.Oldest, recent)
	}
}
