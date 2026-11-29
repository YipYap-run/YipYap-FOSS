package wiring

import (
	"net/http"
	"sync/atomic"
)

type StartupGate struct {
	handler atomic.Pointer[http.Handler]
}

func NewStartupGate() *StartupGate {
	return &StartupGate{}
}

func (g *StartupGate) Serve(h http.Handler) {
	g.handler.Store(&h)
}

func (g *StartupGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := g.handler.Load()
	switch {
	case r.URL.Path == "/livez":
		writeStatus(w, http.StatusOK, `{"status":"ok"}`)
	case h == nil:
		writeStatus(w, http.StatusServiceUnavailable, `{"status":"starting"}`)
	case r.URL.Path == "/healthz" || r.URL.Path == "/readyz":
		writeStatus(w, http.StatusOK, `{"status":"ok"}`)
	default:
		(*h).ServeHTTP(w, r)
	}
}

func writeStatus(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body))
}
