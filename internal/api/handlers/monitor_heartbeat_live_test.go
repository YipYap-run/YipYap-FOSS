package handlers_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/checkpersist"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
)

type transitionLog struct {
	mu   sync.Mutex
	seen []checkpersist.Transition
}

func (l *transitionLog) Transitioned(_ context.Context, t checkpersist.Transition) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen = append(l.seen, t)
}

func pingHeartbeat(t *testing.T, h *handlers.MonitorHandler, m *domain.Monitor) int {
	t.Helper()
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("monitorID", m.ID)
	r := httptest.NewRequest("POST", "/heartbeat/"+m.ID+"?token="+m.HeartbeatToken, nil)
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	h.Heartbeat(w, r)
	return w.Code
}

func heartbeatMonitor(f *listFixture) *domain.Monitor {
	return f.addMonitor("cron", domain.MonitorHeartbeat, func(m *domain.Monitor) {
		m.Config = []byte(`{"grace_period_seconds":60}`)
		m.HeartbeatToken = "tok-123"
	})
}

func TestHeartbeatRecoverySendsLiveTransition(t *testing.T) {
	f := newListFixture(t)
	m := heartbeatMonitor(f)
	f.setStatus(m, domain.StatusDown, 0, "d")
	live := &transitionLog{}
	h := handlers.NewMonitorHandler(f.s)
	h.SetStatusSink(live)

	if code := pingHeartbeat(t, h, m); code != http.StatusOK {
		t.Fatalf("ping status %d", code)
	}
	if len(live.seen) != 1 || live.seen[0].From != domain.StatusDown || live.seen[0].To != domain.StatusUp || live.seen[0].Status.Status != domain.StatusUp {
		t.Fatalf("live transitions %+v, want one down to up", live.seen)
	}
	if code := pingHeartbeat(t, h, m); code != http.StatusOK {
		t.Fatalf("second ping status %d", code)
	}
	if len(live.seen) != 1 {
		t.Fatalf("ping while up sent %d transitions, want still 1", len(live.seen))
	}
}

type failingStatusStore struct {
	*sqlite.SQLiteStore
}

type rejectingStatuses struct {
	store.MonitorStatusStore
}

func (rejectingStatuses) TouchPing(context.Context, string, string, time.Time) error {
	return errors.New("status table unavailable")
}

func (s failingStatusStore) MonitorStatus() store.MonitorStatusStore {
	return rejectingStatuses{MonitorStatusStore: s.SQLiteStore.MonitorStatus()}
}

func TestHeartbeatStatusFailureRecordsNothing(t *testing.T) {
	f := newListFixture(t)
	m := heartbeatMonitor(f)
	h := handlers.NewMonitorHandler(failingStatusStore{f.s})
	if code := pingHeartbeat(t, h, m); code != http.StatusInternalServerError {
		t.Fatalf("ping with a status failure answered %d, want 500 so the client retries", code)
	}
	n, err := f.s.Checks().CountByMonitor(context.Background(), m.ID, store.CheckFilter{})
	if err != nil || n != 0 {
		t.Fatalf("recorded %d pings (%v), want none before the status is stored", n, err)
	}
}

type refusingChecks struct {
	store.CheckStore
}

func (refusingChecks) Create(context.Context, *domain.MonitorCheck) error {
	return errors.New("history store unavailable")
}

type historyDownStore struct {
	*sqlite.SQLiteStore
}

func (s historyDownStore) Checks() store.CheckStore {
	return refusingChecks{CheckStore: s.SQLiteStore.Checks()}
}

func TestHeartbeatHistoryFailureStillRecordsPing(t *testing.T) {
	f := newListFixture(t)
	m := heartbeatMonitor(f)
	f.setStatus(m, domain.StatusDown, 0, "d")
	h := handlers.NewMonitorHandler(historyDownStore{f.s})
	if code := pingHeartbeat(t, h, m); code != http.StatusOK {
		t.Fatalf("ping with history down answered %d, want 200", code)
	}
	st, err := f.s.MonitorStatus().Get(context.Background(), m.ID)
	if err != nil || st.Status != domain.StatusUp || st.LastPingAt == nil {
		t.Fatalf("status %+v %v, want up with the ping time while history is down", st, err)
	}
}
