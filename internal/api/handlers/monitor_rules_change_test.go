package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/api/middleware"
	"github.com/YipYap-run/YipYap-FOSS/internal/auth"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
)

func TestReplaceRulesNotifiesMonitorChange(t *testing.T) {
	st, err := sqlite.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	org := &domain.Org{ID: uuid.NewString(), Name: "Org", Slug: "org-" + uuid.NewString()[:8], Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}
	if err := st.Orgs().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	mon := &domain.Monitor{ID: uuid.NewString(), OrgID: org.ID, Name: "m", Type: domain.MonitorHTTP, Config: json.RawMessage(`{"url":"https://example.com"}`), IntervalSeconds: 60, TimeoutSeconds: 10, Enabled: true, CreatedAt: now, UpdatedAt: now}
	if err := st.Monitors().Create(ctx, mon); err != nil {
		t.Fatal(err)
	}
	state := &domain.MonitorState{ID: uuid.NewString(), OrgID: org.ID, Name: "Teapot", Slug: "teapot", HealthClass: "degraded", CreatedAt: now}
	if err := st.MonitorStates().Create(ctx, state); err != nil {
		t.Fatal(err)
	}

	h := handlers.NewMonitorStateHandler(st)
	var gotKind handlers.MonitorChangeKind = -1
	var gotID string
	h.SetOnChange(func(kind handlers.MonitorChangeKind, id string) {
		gotKind, gotID = kind, id
	})

	body := `[{"status_code":418,"state_id":"` + state.ID + `"}]`
	req := httptest.NewRequest(http.MethodPut, "/monitors/"+mon.ID+"/match-rules", strings.NewReader(body))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", mon.ID)
	reqCtx := context.WithValue(req.Context(), chi.RouteCtxKey, rctx)
	reqCtx = middleware.SetClaims(reqCtx, &auth.Claims{OrgID: org.ID, Role: "owner"})
	rec := httptest.NewRecorder()
	h.ReplaceRules(rec, req.WithContext(reqCtx))

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if gotKind != handlers.MonitorUpdated || gotID != mon.ID {
		t.Fatalf("change callback got kind %v id %q, want MonitorUpdated for %s", gotKind, gotID, mon.ID)
	}
}
