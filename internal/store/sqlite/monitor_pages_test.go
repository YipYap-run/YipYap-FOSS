package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

func createMonitorAt(t *testing.T, s *SQLiteStore, orgID, id string, updatedAt time.Time, enabled bool) *domain.Monitor {
	t.Helper()
	m := &domain.Monitor{
		ID:              id,
		OrgID:           orgID,
		Name:            "Paged " + id,
		Type:            domain.MonitorHTTP,
		Config:          json.RawMessage(`{"url":"https://example.com"}`),
		IntervalSeconds: 60,
		TimeoutSeconds:  10,
		Enabled:         enabled,
		CreatedAt:       updatedAt,
		UpdatedAt:       updatedAt,
	}
	if err := s.Monitors().Create(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	return m
}

func monitorIDs(ms []*domain.Monitor) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.ID
	}
	return out
}

func TestListEnabledPageKeysetOnID(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	now := time.Now().UTC().Truncate(time.Second)
	var want []string
	for i := range 7 {
		id := fmt.Sprintf("m-%02d", i)
		enabled := i != 3
		createMonitorAt(t, s, org.ID, id, now, enabled)
		if enabled {
			want = append(want, id)
		}
	}

	var got []string
	after := ""
	for {
		page, err := s.Monitors().ListEnabledPage(ctx, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		if len(page) > 2 {
			t.Fatalf("page of %d, want at most 2", len(page))
		}
		got = append(got, monitorIDs(page)...)
		after = page[len(page)-1].ID
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestListChangedSinceKeyset(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	base := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)

	createMonitorAt(t, s, org.ID, "old", base.Add(-time.Hour), true)
	createMonitorAt(t, s, org.ID, "b", base, true)
	createMonitorAt(t, s, org.ID, "a", base, false)
	createMonitorAt(t, s, org.ID, "c", base, true)
	createMonitorAt(t, s, org.ID, "z", base.Add(time.Second), true)
	createMonitorAt(t, s, org.ID, "y", base.Add(2*time.Second), false)

	var got []string
	since, after := base, ""
	for {
		page, err := s.Monitors().ListChangedSince(ctx, since, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		got = append(got, monitorIDs(page)...)
		last := page[len(page)-1]
		since, after = last.UpdatedAt, last.ID
	}
	want := []string{"a", "b", "c", "z", "y"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestListByMonitorsGroupsRulesInPosition(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	m1 := createTestMonitor(t, s, org.ID)
	m2 := createTestMonitor(t, s, org.ID)
	m3 := createTestMonitor(t, s, org.ID)

	st := &domain.MonitorState{ID: uuid.NewString(), OrgID: org.ID, Name: "Teapot", Slug: "teapot", HealthClass: "degraded"}
	if err := s.MonitorStates().Create(ctx, st); err != nil {
		t.Fatal(err)
	}
	rule := func(monitorID string, pos, code int) *domain.MonitorMatchRule {
		return &domain.MonitorMatchRule{ID: uuid.NewString(), MonitorID: monitorID, Position: pos, StatusCode: &code, StateID: st.ID}
	}
	if err := s.MonitorMatchRules().ReplaceForMonitor(ctx, m1.ID, []*domain.MonitorMatchRule{rule(m1.ID, 1, 418), rule(m1.ID, 0, 500)}); err != nil {
		t.Fatal(err)
	}
	if err := s.MonitorMatchRules().ReplaceForMonitor(ctx, m2.ID, []*domain.MonitorMatchRule{rule(m2.ID, 0, 302)}); err != nil {
		t.Fatal(err)
	}

	got, err := s.MonitorMatchRules().ListByMonitors(ctx, []string{m1.ID, m2.ID, m3.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got rules for %d monitors, want 2", len(got))
	}
	if r := got[m1.ID]; len(r) != 2 || *r[0].StatusCode != 500 || *r[1].StatusCode != 418 || r[0].HealthClass != "degraded" {
		t.Fatalf("m1 rules wrong: %+v", r)
	}
	if r := got[m2.ID]; len(r) != 1 || *r[0].StatusCode != 302 {
		t.Fatalf("m2 rules wrong: %+v", r)
	}
	empty, err := s.MonitorMatchRules().ListByMonitors(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty ids: %v %v", empty, err)
	}
}

func TestReplaceMatchRulesBumpsMonitorUpdatedAt(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	old := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	m := createMonitorAt(t, s, org.ID, uuid.NewString(), old, true)

	if err := s.MonitorMatchRules().ReplaceForMonitor(ctx, m.ID, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.Monitors().GetByID(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.UpdatedAt.After(old) {
		t.Fatalf("updated_at %v not bumped past %v", got.UpdatedAt, old)
	}
}

func TestListByMonitorsChunksLargeIDSets(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	m := createTestMonitor(t, s, org.ID)
	st := &domain.MonitorState{ID: uuid.NewString(), OrgID: org.ID, Name: "X", Slug: "x", HealthClass: "healthy"}
	if err := s.MonitorStates().Create(ctx, st); err != nil {
		t.Fatal(err)
	}
	code := 200
	if err := s.MonitorMatchRules().ReplaceForMonitor(ctx, m.ID, []*domain.MonitorMatchRule{{ID: uuid.NewString(), MonitorID: m.ID, StatusCode: &code, StateID: st.ID}}); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, 2500)
	for i := range 2499 {
		ids = append(ids, fmt.Sprintf("missing-%d", i))
	}
	ids = append(ids, m.ID)
	sort.Strings(ids)
	got, err := s.MonitorMatchRules().ListByMonitors(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[m.ID]) != 1 {
		t.Fatalf("got %v", got)
	}
}

func TestListIDsByOrgKeyset(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	other := createTestOrg(t, s)
	now := time.Now().UTC().Truncate(time.Second)
	want := []string{"o-1", "o-2", "o-3", "o-4", "o-5"}
	for i, id := range want {
		createMonitorAt(t, s, org.ID, id, now, i != 2)
	}
	createMonitorAt(t, s, other.ID, "o-0", now, true)

	var got []string
	after := ""
	for {
		page, err := s.Monitors().ListIDsByOrg(ctx, org.ID, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		got = append(got, page...)
		after = page[len(page)-1]
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
