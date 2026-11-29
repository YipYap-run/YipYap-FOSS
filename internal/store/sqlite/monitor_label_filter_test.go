package sqlite

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

func labelledMonitor(t *testing.T, s *SQLiteStore, orgID, name string, labels map[string]string, groupID string) *domain.Monitor {
	t.Helper()
	ctx := context.Background()
	m := createMonitorAt(t, s, orgID, uuid.NewString(), time.Now().UTC().Truncate(time.Millisecond), true)
	m.Name = name
	m.GroupID = groupID
	if err := s.Monitors().Update(ctx, m); err != nil {
		t.Fatal(err)
	}
	if len(labels) > 0 {
		if err := s.Monitors().SetLabels(ctx, m.ID, labels); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func filteredIDs(t *testing.T, s *SQLiteStore, orgID string, f store.MonitorFilter) string {
	t.Helper()
	ms, err := s.Monitors().ListByOrg(context.Background(), orgID, f)
	if err != nil {
		t.Fatal(err)
	}
	ids := monitorIDs(ms)
	slices.Sort(ids)
	return fmt.Sprint(ids)
}

func sortedIDs(ms ...*domain.Monitor) string {
	ids := monitorIDs(ms)
	slices.Sort(ids)
	return fmt.Sprint(ids)
}

func TestListFiltersByLabels(t *testing.T) {
	s := setupTestDB(t)
	org := createTestOrg(t, s)
	other := createTestOrg(t, s)
	prodAPI := labelledMonitor(t, s, org.ID, "a", map[string]string{"env": "prod", "team": "api"}, "")
	prodWeb := labelledMonitor(t, s, org.ID, "b", map[string]string{"env": "prod", "team": "web"}, "")
	staging := labelledMonitor(t, s, org.ID, "c", map[string]string{"env": "staging", "critical": ""}, "")
	labelledMonitor(t, s, org.ID, "d", nil, "")
	labelledMonitor(t, s, other.ID, "e", map[string]string{"env": "prod"}, "")

	cases := []struct {
		name   string
		labels map[string]string
		want   string
	}{
		{"one label", map[string]string{"env": "prod"}, sortedIDs(prodAPI, prodWeb)},
		{"labels are ANDed", map[string]string{"env": "prod", "team": "web"}, sortedIDs(prodWeb)},
		{"bare key matches an empty value", map[string]string{"critical": ""}, sortedIDs(staging)},
		{"no match", map[string]string{"env": "prod", "critical": ""}, sortedIDs()},
		{"value must match", map[string]string{"env": "dev"}, sortedIDs()},
	}
	for _, c := range cases {
		if got := filteredIDs(t, s, org.ID, store.MonitorFilter{Labels: c.labels}); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}

	var walked []*domain.Monitor
	cursor := ""
	for {
		page, err := s.Monitors().ListByOrg(context.Background(), org.ID, store.MonitorFilter{
			ListParams: store.ListParams{Limit: 1}, Labels: map[string]string{"env": "prod"}, Cursor: cursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		walked = append(walked, page...)
		if len(page) < 1 {
			break
		}
		cursor = store.EncodeMonitorCursor(page[0].Name, page[0].ID)
	}
	if got := fmt.Sprint(monitorIDs(walked)); got != fmt.Sprint([]string{prodAPI.ID, prodWeb.ID}) {
		t.Fatalf("keyset walk with labels %s", got)
	}
}

func TestListFiltersUngrouped(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	now := time.Now().UTC().Truncate(time.Millisecond)
	group := &domain.MonitorGroup{ID: uuid.NewString(), OrgID: org.ID, Name: "g", CreatedAt: now, UpdatedAt: now}
	if err := s.MonitorGroups().Create(ctx, group); err != nil {
		t.Fatal(err)
	}
	grouped := labelledMonitor(t, s, org.ID, "a", nil, group.ID)
	loose := labelledMonitor(t, s, org.ID, "b", nil, "")

	if got := filteredIDs(t, s, org.ID, store.MonitorFilter{GroupID: store.NoMonitorGroup}); got != sortedIDs(loose) {
		t.Fatalf("ungrouped: %s", got)
	}
	if got := filteredIDs(t, s, org.ID, store.MonitorFilter{GroupID: group.ID}); got != sortedIDs(grouped) {
		t.Fatalf("grouped: %s", got)
	}
}

func TestCountMonitorsByGroup(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	other := createTestOrg(t, s)
	now := time.Now().UTC().Truncate(time.Millisecond)
	g1 := &domain.MonitorGroup{ID: uuid.NewString(), OrgID: org.ID, Name: "g1", CreatedAt: now, UpdatedAt: now}
	g2 := &domain.MonitorGroup{ID: uuid.NewString(), OrgID: org.ID, Name: "g2", CreatedAt: now, UpdatedAt: now}
	for _, g := range []*domain.MonitorGroup{g1, g2} {
		if err := s.MonitorGroups().Create(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	labelledMonitor(t, s, org.ID, "a", nil, g1.ID)
	labelledMonitor(t, s, org.ID, "b", nil, g1.ID)
	labelledMonitor(t, s, org.ID, "c", nil, "")
	labelledMonitor(t, s, other.ID, "d", nil, "")

	counts, err := s.MonitorGroups().CountMonitors(ctx, org.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{g1.ID: 2, "": 1}
	if fmt.Sprint(counts) != fmt.Sprint(want) {
		t.Fatalf("counts %v, want %v", counts, want)
	}
}
