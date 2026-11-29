package handlers

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	chimw "github.com/go-chi/chi/v5/middleware"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/middleware"
)

type MonitorSummaryNotifier interface {
	SummaryChanged(orgID string)
}

func NotifySummaryAfter(notifier MonitorSummaryNotifier, next http.HandlerFunc) http.HandlerFunc {
	if notifier == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		ww := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
		next(ww, r)
		claims := middleware.GetClaims(r.Context())
		if claims == nil || claims.OrgID == "" || !succeeded(ww.Status()) {
			return
		}
		notifier.SummaryChanged(claims.OrgID)
	}
}

func succeeded(status int) bool {
	return status == 0 || (status >= 200 && status < 300)
}

const maxPeekedBody = 1 << 20

func NotifySummaryWhenEnabledSent(notifier MonitorSummaryNotifier, next http.HandlerFunc) http.HandlerFunc {
	if notifier == nil {
		return next
	}
	notifying := NotifySummaryAfter(notifier, next)
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxPeekedBody+1))
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(body))
		if err == nil && sendsEnabled(body) {
			notifying(w, r)
			return
		}
		next(w, r)
	}
}

func sendsEnabled(body []byte) bool {
	var fields struct {
		Enabled *bool `json:"enabled"`
	}
	return json.Unmarshal(body, &fields) == nil && fields.Enabled != nil
}
