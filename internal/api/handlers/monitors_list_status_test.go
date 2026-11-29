package handlers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/api/middleware"
	"github.com/YipYap-run/YipYap-FOSS/internal/auth"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
)

type listFixture struct {
	t     *testing.T
	s     *sqlite.SQLiteStore
	orgID string
	now   time.Time
}

func newListFixture(t *testing.T) *listFixture {
	t.Helper()
	s, err := sqlite.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	org := &domain.Org{ID: uuid.NewString(), Name: "Org", Slug: "o-" + uuid.NewString()[:8], Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}
	if err := s.Orgs().Create(context.Background(), org); err != nil {
		t.Fatal(err)
	}
	return &listFixture{t: t, s: s, orgID: org.ID, now: now}
}

func (f *listFixture) addMonitor(name string, typ domain.MonitorType, tweak func(*domain.Monitor)) *domain.Monitor {
	f.t.Helper()
	m := &domain.Monitor{ID: uuid.NewString(), OrgID: f.orgID, Name: name, Type: typ,
		Config: []byte(`{"url":"https://example.com"}`), IntervalSeconds: 60, TimeoutSeconds: 10, Enabled: true,
		CreatedAt: f.now, UpdatedAt: f.now}
	if tweak != nil {
		tweak(m)
	}
	if err := f.s.Monitors().Create(context.Background(), m); err != nil {
		f.t.Fatal(err)
	}
	return m
}

func (f *listFixture) setStatus(m *domain.Monitor, status domain.CheckStatus, latency int, recent string) {
	f.t.Helper()
	st := &domain.MonitorStatus{MonitorID: m.ID, OrgID: f.orgID, Status: status, LatencyMS: latency,
		LastCheckedAt: f.now.Add(-time.Minute), StatusSince: f.now.Add(-time.Hour), Recent: recent, UpdatedAt: f.now}
	if err := f.s.MonitorStatus().UpsertBatch(context.Background(), []*domain.MonitorStatus{st}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *listFixture) ctx() context.Context {
	return middleware.SetClaims(context.Background(), &auth.Claims{UserID: uuid.NewString(), OrgID: f.orgID, Role: "member"})
}

type listedMonitor struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Status       string   `json:"status"`
	LatencyMS    *int     `json:"latency_ms"`
	UptimePct    *float64 `json:"uptime_pct"`
	RecentChecks []struct {
		Status string `json:"status"`
	} `json:"recent_checks"`
}

func listMonitors(t *testing.T, s store.Store, ctx context.Context, query string) ([]listedMonitor, http.Header) {
	t.Helper()
	w := httptest.NewRecorder()
	handlers.NewMonitorHandler(s).List(w, httptest.NewRequest("GET", "/monitors?"+query, nil).WithContext(ctx))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /monitors?%s: status %d body=%s", query, w.Code, w.Body.String())
	}
	var out []listedMonitor
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out, w.Header()
}

type historyFreeChecks struct {
	store.CheckStore
}

func (historyFreeChecks) GetLatestByMonitors(context.Context, []string) (map[string]*domain.MonitorCheck, error) {
	panic("list must not read the latest check per monitor")
}

func (historyFreeChecks) ListRecentByMonitors(context.Context, []string, int) (map[string][]*domain.MonitorCheck, error) {
	panic("list must not read recent check history")
}

type statusOnlyStore struct {
	*sqlite.SQLiteStore
}

func (s statusOnlyStore) Checks() store.CheckStore {
	return historyFreeChecks{CheckStore: s.SQLiteStore.Checks()}
}

func TestListUsesStatusTableOnly(t *testing.T) {
	f := newListFixture(t)
	m := f.addMonitor("api", domain.MonitorHTTP, nil)
	f.addMonitor("fresh", domain.MonitorHTTP, nil)
	f.setStatus(m, domain.StatusDown, 42, strings.Repeat("duuug", 4))

	out, _ := listMonitors(t, statusOnlyStore{f.s}, f.ctx(), "limit=100")
	if len(out) != 2 {
		t.Fatalf("listed %d monitors, want 2", len(out))
	}
	got := out[0]
	if got.ID != m.ID || got.Status != "down" || got.LatencyMS == nil || *got.LatencyMS != 42 {
		t.Fatalf("monitor %+v, want down with latency 42", got)
	}
	if len(got.RecentChecks) != 20 || got.RecentChecks[0].Status != "down" || got.RecentChecks[4].Status != "degraded" || got.RecentChecks[1].Status != "up" {
		t.Fatalf("recent checks %+v", got.RecentChecks)
	}
	if got.UptimePct == nil || *got.UptimePct != 60 {
		t.Fatalf("uptime %v, want 60", got.UptimePct)
	}
	if out[1].Status != "unknown" || out[1].RecentChecks != nil || out[1].UptimePct != nil || out[1].LatencyMS != nil {
		t.Fatalf("monitor without status %+v, want unknown and no history", out[1])
	}
}

func TestListKeysetCursorWalksAll(t *testing.T) {
	f := newListFixture(t)
	for i := range 250 {
		f.addMonitor(fmt.Sprintf("m%03d", i%125), domain.MonitorHTTP, nil)
	}

	seen := map[string]bool{}
	var names []string
	cursor := ""
	pages := 0
	for {
		query := "limit=100"
		if cursor != "" {
			query += "&cursor=" + url.QueryEscape(cursor)
		}
		out, header := listMonitors(t, f.s, f.ctx(), query)
		pages++
		for _, m := range out {
			if seen[m.ID] {
				t.Fatalf("monitor %s listed twice", m.ID)
			}
			seen[m.ID] = true
			names = append(names, m.Name)
		}
		cursor = header.Get("X-Next-Cursor")
		if cursor == "" {
			if len(out) != 50 {
				t.Fatalf("last page has %d monitors, want 50", len(out))
			}
			break
		}
		if pages > 3 {
			t.Fatal("cursor never ran out")
		}
	}
	if pages != 3 || len(seen) != 250 {
		t.Fatalf("%d pages, %d monitors; want 3 and 250", pages, len(seen))
	}
	for i := 1; i < len(names); i++ {
		if names[i] < names[i-1] {
			t.Fatalf("names out of order at %d: %q after %q", i, names[i], names[i-1])
		}
	}

	w := httptest.NewRecorder()
	handlers.NewMonitorHandler(f.s).List(w, httptest.NewRequest("GET", "/monitors?cursor="+url.QueryEscape("not base64!"), nil).WithContext(f.ctx()))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad cursor: status %d, want 400", w.Code)
	}

	byOffset, _ := listMonitors(t, f.s, f.ctx(), "limit=10&offset=245")
	if len(byOffset) != 5 {
		t.Fatalf("offset page has %d monitors, want 5", len(byOffset))
	}
}

func TestListFiltersByQueryTypeStatus(t *testing.T) {
	f := newListFixture(t)
	ctx := context.Background()
	group := &domain.MonitorGroup{ID: uuid.NewString(), OrgID: f.orgID, Name: "g", CreatedAt: f.now, UpdatedAt: f.now}
	if err := f.s.MonitorGroups().Create(ctx, group); err != nil {
		t.Fatal(err)
	}
	apiUp := f.addMonitor("Billing API", domain.MonitorHTTP, func(m *domain.Monitor) { m.GroupID = group.ID })
	apiDown := f.addMonitor("auth api", domain.MonitorHTTP, nil)
	cron := f.addMonitor("nightly cron", domain.MonitorHeartbeat, nil)
	literal := f.addMonitor("100%_done", domain.MonitorHTTP, nil)
	f.setStatus(apiUp, domain.StatusUp, 1, "u")
	f.setStatus(apiDown, domain.StatusDown, 1, "d")

	ids := func(query string) string {
		out, _ := listMonitors(t, f.s, f.ctx(), query)
		var got []string
		for _, m := range out {
			got = append(got, m.ID)
		}
		return strings.Join(got, ",")
	}
	cases := []struct {
		query string
		want  []*domain.Monitor
	}{
		{"q=API", []*domain.Monitor{apiUp, apiDown}},
		{"q=" + url.QueryEscape("0%_"), []*domain.Monitor{literal}},
		{"q=" + url.QueryEscape("%"), []*domain.Monitor{literal}},
		{"type=heartbeat", []*domain.Monitor{cron}},
		{"status=up", []*domain.Monitor{apiUp}},
		{"status=down", []*domain.Monitor{apiDown}},
		{"status=unknown", []*domain.Monitor{literal, cron}},
		{"q=api&status=down", []*domain.Monitor{apiDown}},
		{"group_id=" + group.ID, []*domain.Monitor{apiUp}},
	}
	for _, c := range cases {
		var want []string
		for _, m := range c.want {
			want = append(want, m.ID)
		}
		if got := ids(c.query); got != strings.Join(want, ",") {
			t.Errorf("%s: got %s, want %s", c.query, got, strings.Join(want, ","))
		}
	}
}

func TestSummaryCounts(t *testing.T) {
	f := newListFixture(t)
	up := f.addMonitor("a", domain.MonitorHTTP, nil)
	down := f.addMonitor("b", domain.MonitorHTTP, nil)
	degraded := f.addMonitor("c", domain.MonitorHTTP, func(m *domain.Monitor) { m.Enabled = false })
	f.addMonitor("d", domain.MonitorHTTP, nil)
	f.addMonitor("e", domain.MonitorHTTP, func(m *domain.Monitor) { m.Enabled = false })
	f.setStatus(up, domain.StatusUp, 1, "u")
	f.setStatus(down, domain.StatusDown, 1, "d")
	f.setStatus(degraded, domain.StatusDegraded, 1, "g")
	pausedDown := f.addMonitor("f", domain.MonitorHTTP, func(m *domain.Monitor) { m.Enabled = false })
	f.setStatus(pausedDown, domain.StatusDown, 1, "d")

	otherOrg := &domain.Org{ID: uuid.NewString(), Name: "Other", Slug: "o-" + uuid.NewString()[:8], Plan: domain.PlanFree, CreatedAt: f.now, UpdatedAt: f.now}
	if err := f.s.Orgs().Create(context.Background(), otherOrg); err != nil {
		t.Fatal(err)
	}
	other := &listFixture{t: t, s: f.s, orgID: otherOrg.ID, now: f.now}
	other.setStatus(other.addMonitor("x", domain.MonitorHTTP, nil), domain.StatusUp, 1, "u")

	w := httptest.NewRecorder()
	handlers.NewMonitorHandler(f.s).Summary(w, httptest.NewRequest("GET", "/monitors/summary", nil).WithContext(f.ctx()))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	var got map[string]int
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"total": 6, "enabled": 3, "up": 1, "down": 1, "degraded": 0, "unknown": 1}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("summary %v, want %v", got, want)
	}
}

func TestGroupMembersBeyond500(t *testing.T) {
	f := newListFixture(t)
	ctx := context.Background()
	group := &domain.MonitorGroup{ID: uuid.NewString(), OrgID: f.orgID, Name: "big", CreatedAt: f.now, UpdatedAt: f.now}
	if err := f.s.MonitorGroups().Create(ctx, group); err != nil {
		t.Fatal(err)
	}
	for i := range 520 {
		f.addMonitor(fmt.Sprintf("a%03d", i), domain.MonitorHTTP, nil)
	}
	for i := range 510 {
		f.addMonitor(fmt.Sprintf("z%03d", i), domain.MonitorHTTP, func(m *domain.Monitor) { m.GroupID = group.ID })
	}

	r := chi.NewRouter()
	r.Get("/monitor-groups/{id}", handlers.NewMonitorGroupHandler(f.s).Get)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/monitor-groups/"+group.ID, nil).WithContext(f.ctx()))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	var got struct {
		Monitors []struct {
			GroupID string `json:"group_id"`
		} `json:"monitors"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Monitors) != 510 {
		t.Fatalf("group lists %d monitors, want 510", len(got.Monitors))
	}
	for _, m := range got.Monitors {
		if m.GroupID != group.ID {
			t.Fatalf("listed a monitor of group %q", m.GroupID)
		}
	}
}

func TestHeartbeatPingUpdatesStatus(t *testing.T) {
	f := newListFixture(t)
	hb := f.addMonitor("cron", domain.MonitorHeartbeat, func(m *domain.Monitor) {
		m.Config = []byte(`{}`)
		m.HeartbeatToken = "tok-" + uuid.NewString()
	})
	f.setStatus(hb, domain.StatusDown, 0, "dd")

	r := chi.NewRouter()
	r.Post("/heartbeat/{monitorID}", handlers.NewMonitorHandler(f.s).Heartbeat)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/heartbeat/"+hb.ID+"?token="+hb.HeartbeatToken, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("ping status %d body=%s", w.Code, w.Body.String())
	}

	out, _ := listMonitors(t, f.s, f.ctx(), "")
	if len(out) != 1 || out[0].Status != "up" {
		t.Fatalf("listed %+v, want the heartbeat up", out)
	}
	st, err := f.s.MonitorStatus().Get(context.Background(), hb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Recent != "udd" || st.LastPingAt == nil || st.StatusSince.Before(f.now) {
		t.Fatalf("status row %+v, want recent udd, a ping time and a fresh status_since", st)
	}
	latest, err := f.s.Checks().GetLatest(context.Background(), hb.ID)
	if err != nil || latest == nil || latest.Status != domain.StatusUp {
		t.Fatalf("latest check %+v (%v), want an up check row", latest, err)
	}

	fresh := f.addMonitor("cron2", domain.MonitorHeartbeat, func(m *domain.Monitor) {
		m.Config = []byte(`{}`)
		m.HeartbeatToken = "tok-" + uuid.NewString()
	})
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/heartbeat/"+fresh.ID+"?token="+fresh.HeartbeatToken, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("ping status %d body=%s", w.Code, w.Body.String())
	}
	st, err = f.s.MonitorStatus().Get(context.Background(), fresh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != domain.StatusUp || st.Recent != "u" {
		t.Fatalf("first ping status %+v, want up with recent u", st)
	}
}
