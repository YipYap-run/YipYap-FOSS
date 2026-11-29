package wiring

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func gateStatus(t *testing.T, g *StartupGate, path string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code
}

func TestStartupGateIsLiveButNotHealthyUntilServing(t *testing.T) {
	g := NewStartupGate()
	if code := gateStatus(t, g, "/livez"); code != http.StatusOK {
		t.Fatalf("livez while starting %d, want 200", code)
	}
	for _, path := range []string{"/healthz", "/readyz", "/api/v1/monitors"} {
		if code := gateStatus(t, g, path); code != http.StatusServiceUnavailable {
			t.Fatalf("%s while starting %d, want 503", path, code)
		}
	}
	g.Serve(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	for _, path := range []string{"/livez", "/healthz", "/readyz"} {
		if code := gateStatus(t, g, path); code != http.StatusOK {
			t.Fatalf("%s after start %d, want 200", path, code)
		}
	}
	if code := gateStatus(t, g, "/api/v1/monitors"); code != http.StatusTeapot {
		t.Fatalf("api after start %d, want the real handler", code)
	}
}

func TestStartupGateBodiesKeepStatusKey(t *testing.T) {
	g := NewStartupGate()
	body := func(path string) string {
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Body.String()
	}
	if got := body("/healthz"); got != `{"status":"starting"}` {
		t.Fatalf("starting body %q", got)
	}
	g.Serve(http.NotFoundHandler())
	if got := body("/healthz"); got != `{"status":"ok"}` {
		t.Fatalf("healthy body %q", got)
	}
}
