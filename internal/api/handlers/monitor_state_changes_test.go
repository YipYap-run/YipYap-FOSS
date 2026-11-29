package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

type changeLog struct {
	mu      sync.Mutex
	updated []string
}

func (l *changeLog) record(kind handlers.MonitorChangeKind, monitorID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if kind == handlers.MonitorUpdated {
		l.updated = append(l.updated, monitorID)
	}
}

func (l *changeLog) monitors() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := slices.Clone(l.updated)
	slices.Sort(out)
	return out
}

func TestMonitorStateEditPushesEveryMonitorUsingIt(t *testing.T) {
	f := newListFixture(t)
	ctx := context.Background()
	state := &domain.MonitorState{ID: uuid.NewString(), OrgID: f.orgID, Name: "Slow", Slug: "slow", HealthClass: "degraded", Severity: "warning", Color: "#ffaa00", CreatedAt: f.now}
	if err := f.s.MonitorStates().Create(ctx, state); err != nil {
		t.Fatal(err)
	}
	var users []string
	for _, name := range []string{"api", "web"} {
		m := f.addMonitor(name, domain.MonitorHTTP, nil)
		users = append(users, m.ID)
		rules := []*domain.MonitorMatchRule{{ID: uuid.NewString(), MonitorID: m.ID, BodyMatch: "slow", BodyMatchMode: "contains", StateID: state.ID}}
		if err := f.s.MonitorMatchRules().ReplaceForMonitor(ctx, m.ID, rules); err != nil {
			t.Fatal(err)
		}
	}
	f.addMonitor("unrelated", domain.MonitorHTTP, nil)
	slices.Sort(users)

	changes := &changeLog{}
	h := handlers.NewMonitorStateHandler(f.s)
	h.SetOnChange(changes.record)
	r := chi.NewRouter()
	r.Patch("/monitor-states/{id}", h.Update)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("PATCH", "/monitor-states/"+state.ID, strings.NewReader(`{"health_class":"unhealthy"}`)).WithContext(f.ctx()))
	if w.Code != http.StatusOK {
		t.Fatalf("update status %d body=%s", w.Code, w.Body.String())
	}
	if got := changes.monitors(); !slices.Equal(got, users) {
		t.Fatalf("pushed changes for %v, want the monitors using the state %v", got, users)
	}
}
