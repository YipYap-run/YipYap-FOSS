package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
)

type noLatestChecks struct {
	store.CheckStore
}

func (noLatestChecks) GetLatest(context.Context, string) (*domain.MonitorCheck, error) {
	panic("current status must come from monitor_status, not the check history")
}

func (noLatestChecks) GetStatusSince(context.Context, string, domain.CheckStatus) (*time.Time, error) {
	panic("status since must come from monitor_status, not the check history")
}

type statusReaderStore struct {
	*sqlite.SQLiteStore
}

func (s statusReaderStore) Checks() store.CheckStore {
	return noLatestChecks{CheckStore: s.SQLiteStore.Checks()}
}

func TestMonitorDetailReadsMonitorStatus(t *testing.T) {
	f := newListFixture(t)
	m := f.addMonitor("api", domain.MonitorHTTP, nil)
	st := &domain.MonitorStatus{MonitorID: m.ID, OrgID: f.orgID, Status: domain.StatusDown, Error: "timeout",
		LastCheckedAt: f.now.Add(-time.Minute), StatusSince: f.now.Add(-time.Hour), Recent: "d", UpdatedAt: f.now}
	if err := f.s.MonitorStatus().UpsertBatch(context.Background(), []*domain.MonitorStatus{st}); err != nil {
		t.Fatal(err)
	}

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", m.ID)
	ctx := context.WithValue(f.ctx(), chi.RouteCtxKey, rctx)
	w := httptest.NewRecorder()
	handlers.NewMonitorHandler(statusReaderStore{f.s}).Get(w, httptest.NewRequest("GET", "/monitors/"+m.ID, nil).WithContext(ctx))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	var got struct {
		Status      string     `json:"status"`
		LastError   string     `json:"last_error"`
		StatusSince *time.Time `json:"status_since"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "down" || got.LastError != "timeout" || got.StatusSince == nil || !got.StatusSince.Equal(st.StatusSince) {
		t.Fatalf("detail %+v, want down since %v with the stored error", got, st.StatusSince)
	}
}

func TestAlertResolveGuardReadsMonitorStatus(t *testing.T) {
	s, alert, user := setupAlertHandlerTest(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	st := &domain.MonitorStatus{MonitorID: alert.MonitorID, OrgID: alert.OrgID, Status: domain.StatusDown,
		LastCheckedAt: now, StatusSince: now, Recent: "d", UpdatedAt: now}
	if err := s.MonitorStatus().UpsertBatch(context.Background(), []*domain.MonitorStatus{st}); err != nil {
		t.Fatal(err)
	}
	h := handlers.NewAlertHandler(statusReaderStore{s})
	b := decodeConflict(t, doAlertAction(t, h, "resolve", alert, user.ID))
	if b.Code != "monitor_still_down" {
		t.Fatalf("body %+v, want the monitor_status down guard", b)
	}
}
