package api_test

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/YipYap-run/YipYap-FOSS/internal/api"
)

type summaryRecorder struct {
	mu   sync.Mutex
	orgs []string
}

func (r *summaryRecorder) SummaryChanged(orgID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.orgs = append(r.orgs, orgID)
}

func (r *summaryRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.orgs)
}

func TestMonitorChangesRefreshTheSummary(t *testing.T) {
	rec := &summaryRecorder{}
	f := newSmokeFixtureWith(t, func(o *api.ServerOptions) { o.MonitorSummaries = rec })

	code, body := f.do(endpointCase{method: http.MethodPost, path: "/api/v1/monitors", authMode: authSession,
		body: map[string]any{"name": "summary", "type": "heartbeat", "config": map[string]any{}, "interval_seconds": 300}})
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	if rec.count() != 1 {
		t.Fatalf("summary notices after create = %d, want 1", rec.count())
	}
	id := decodeID(t, body)
	for _, step := range []endpointCase{
		{method: http.MethodPost, path: "/api/v1/monitors/" + id + "/pause", authMode: authSession},
		{method: http.MethodPost, path: "/api/v1/monitors/" + id + "/resume", authMode: authSession},
		{method: http.MethodDelete, path: "/api/v1/monitors/" + id, authMode: authSession},
	} {
		if code, body := f.do(step); code >= 300 {
			t.Fatalf("%s %s: %d %s", step.method, step.path, code, body)
		}
	}
	if rec.count() != 4 {
		t.Fatalf("summary notices = %d, want 4", rec.count())
	}
	if code, _ := f.do(endpointCase{method: http.MethodDelete, path: "/api/v1/monitors/" + id, authMode: authSession}); code != http.StatusNotFound {
		t.Fatalf("second delete: %d", code)
	}
	if rec.count() != 4 {
		t.Fatalf("a failed delete sent a summary notice")
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, org := range rec.orgs {
		if org == "" || org != rec.orgs[0] {
			t.Fatalf("summary notices for orgs %v", rec.orgs)
		}
	}
}

func decodeID(t *testing.T, body string) string {
	t.Helper()
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.ID == "" {
		t.Fatalf("no id in %s: %v", body, err)
	}
	return out.ID
}

func TestPatchRefreshesTheSummaryOnlyWhenEnabledIsSent(t *testing.T) {
	rec := &summaryRecorder{}
	f := newSmokeFixtureWith(t, func(o *api.ServerOptions) { o.MonitorSummaries = rec })
	code, body := f.do(endpointCase{method: http.MethodPost, path: "/api/v1/monitors", authMode: authSession,
		body: map[string]any{"name": "patched", "type": "heartbeat", "config": map[string]any{}, "interval_seconds": 300}})
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	id := decodeID(t, body)
	before := rec.count()

	if code, body := f.do(endpointCase{method: http.MethodPatch, path: "/api/v1/monitors/" + id, authMode: authSession,
		body: map[string]any{"name": "renamed"}}); code != http.StatusOK {
		t.Fatalf("rename: %d %s", code, body)
	}
	if rec.count() != before {
		t.Fatalf("a rename sent a summary notice")
	}
	if code, body := f.do(endpointCase{method: http.MethodPatch, path: "/api/v1/monitors/" + id, authMode: authSession,
		body: map[string]any{"enabled": false}}); code != http.StatusOK {
		t.Fatalf("disable: %d %s", code, body)
	}
	if rec.count() != before+1 {
		t.Fatalf("summary notices after disabling = %d, want %d", rec.count(), before+1)
	}
	if code, _ := f.do(endpointCase{method: http.MethodPatch, path: "/api/v1/monitors/" + nonExistentULID, authMode: authSession,
		body: map[string]any{"enabled": true}}); code != http.StatusNotFound {
		t.Fatalf("patch of a missing monitor: %d", code)
	}
	if rec.count() != before+1 {
		t.Fatalf("a failed patch sent a summary notice")
	}
}
