package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

func (f *listFixture) label(m *domain.Monitor, labels map[string]string) {
	f.t.Helper()
	if err := f.s.Monitors().SetLabels(context.Background(), m.ID, labels); err != nil {
		f.t.Fatal(err)
	}
}

func (f *listFixture) addGroup(name string) *domain.MonitorGroup {
	f.t.Helper()
	g := &domain.MonitorGroup{ID: uuid.NewString(), OrgID: f.orgID, Name: name, CreatedAt: f.now, UpdatedAt: f.now}
	if err := f.s.MonitorGroups().Create(context.Background(), g); err != nil {
		f.t.Fatal(err)
	}
	return g
}

func (f *listFixture) listedIDs(query string) string {
	f.t.Helper()
	out, _ := listMonitors(f.t, f.s, f.ctx(), query)
	got := make([]string, 0, len(out))
	for _, m := range out {
		got = append(got, m.ID)
	}
	return strings.Join(got, ",")
}

func joinIDs(ms ...*domain.Monitor) string {
	ids := make([]string, 0, len(ms))
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	return strings.Join(ids, ",")
}

func TestListFiltersByLabel(t *testing.T) {
	f := newListFixture(t)
	prodAPI := f.addMonitor("a", domain.MonitorHTTP, nil)
	prodWeb := f.addMonitor("b", domain.MonitorHTTP, nil)
	critical := f.addMonitor("c", domain.MonitorHTTP, nil)
	f.addMonitor("d", domain.MonitorHTTP, nil)
	f.label(prodAPI, map[string]string{"env": "prod", "team": "api"})
	f.label(prodWeb, map[string]string{"env": "prod", "team": "web:edge"})
	f.label(critical, map[string]string{"critical": ""})

	cases := []struct {
		query string
		want  string
	}{
		{"label=env:prod", joinIDs(prodAPI, prodWeb)},
		{"label=env:prod&label=team:api", joinIDs(prodAPI)},
		{"label=" + url.QueryEscape("team:web:edge"), joinIDs(prodWeb)},
		{"label=critical", joinIDs(critical)},
		{"label=env:prod&q=b", joinIDs(prodWeb)},
		{"label=env:dev", ""},
	}
	for _, c := range cases {
		if got := f.listedIDs(c.query); got != c.want {
			t.Errorf("%s: got %s, want %s", c.query, got, c.want)
		}
	}

	first, header := listMonitors(t, f.s, f.ctx(), "label=env:prod&limit=1")
	cursor := header.Get("X-Next-Cursor")
	if len(first) != 1 || first[0].ID != prodAPI.ID || cursor == "" {
		t.Fatalf("first labelled page %v cursor %q", first, cursor)
	}
	if got := f.listedIDs("label=env:prod&limit=1&cursor=" + url.QueryEscape(cursor)); got != prodWeb.ID {
		t.Fatalf("second labelled page %s", got)
	}
}

func TestListRejectsBadLabelFilters(t *testing.T) {
	f := newListFixture(t)
	queries := []string{
		"label=" + url.QueryEscape(":prod"),
		"label=" + strings.Repeat("a:b&label=", 20) + "a:b",
		"label=env:prod&label=env:dev",
		"group_id=none&label=env:prod&label=env:dev",
		"limit=1&label=env&label=env:prod",
	}
	for _, q := range queries {
		w := httptest.NewRecorder()
		handlers.NewMonitorHandler(f.s).List(w, httptest.NewRequest("GET", "/monitors?"+q, nil).WithContext(f.ctx()))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", q, w.Code)
		}
	}
}

func TestListFiltersUngroupedMonitors(t *testing.T) {
	f := newListFixture(t)
	g := f.addGroup("g")
	f.addMonitor("a", domain.MonitorHTTP, func(m *domain.Monitor) { m.GroupID = g.ID })
	loose := f.addMonitor("b", domain.MonitorHTTP, nil)
	if got := f.listedIDs("group_id=none"); got != loose.ID {
		t.Fatalf("ungrouped: %s", got)
	}
}

func TestMonitorGroupListCarriesCounts(t *testing.T) {
	f := newListFixture(t)
	g1 := f.addGroup("g1")
	g2 := f.addGroup("g2")
	f.addMonitor("a", domain.MonitorHTTP, func(m *domain.Monitor) { m.GroupID = g1.ID })
	f.addMonitor("b", domain.MonitorHTTP, func(m *domain.Monitor) { m.GroupID = g1.ID })
	f.addMonitor("c", domain.MonitorHTTP, nil)

	w := httptest.NewRecorder()
	handlers.NewMonitorGroupHandler(f.s).List(w, httptest.NewRequest("GET", "/monitor-groups", nil).WithContext(f.ctx()))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	var groups []struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		MonitorCount int    `json:"monitor_count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &groups); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, g := range groups {
		counts[g.ID] = g.MonitorCount
	}
	if len(groups) != 2 || counts[g1.ID] != 2 || counts[g2.ID] != 0 {
		t.Fatalf("groups %+v", groups)
	}
	if got := w.Header().Get("X-Ungrouped-Count"); got != "1" {
		t.Fatalf("X-Ungrouped-Count %q, want 1", got)
	}
}
