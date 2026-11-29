package handlers

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/middleware"
	"github.com/YipYap-run/YipYap-FOSS/internal/checkpersist"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type MonitorChangeKind = domain.MonitorChangeKind

const (
	MonitorCreated = domain.MonitorCreated
	MonitorUpdated = domain.MonitorUpdated
	MonitorDeleted = domain.MonitorDeleted
)

type MonitorHandler struct {
	store      store.Store
	onChange   func(kind MonitorChangeKind, monitorID string)
	statusSink checkpersist.TransitionSink
	extensions *Extensions

	// statsCache caches CheckStats responses per org to avoid repeated
	// expensive COUNT(*)+MIN/MAX scans.
	statsCache sync.Map // map[orgID]cachedStats
}

type cachedStats struct {
	data      map[string]interface{}
	expiresAt time.Time
}

func NewMonitorHandler(s store.Store) *MonitorHandler {
	return &MonitorHandler{store: s}
}

// SetOnChange registers a callback invoked after monitor create/update/delete.
func (h *MonitorHandler) SetOnChange(fn func(kind MonitorChangeKind, monitorID string)) {
	h.onChange = fn
}

func (h *MonitorHandler) notifyChange(kind MonitorChangeKind, monitorID string) {
	if h.onChange != nil {
		h.onChange(kind, monitorID)
	}
}

// monitorWithStatus wraps a Monitor with its latest check status.
type monitorWithStatus struct {
	*domain.Monitor
	Status       string      `json:"status"`
	LatencyMS    *int        `json:"latency_ms,omitempty"`
	Endpoint     string      `json:"endpoint,omitempty"`
	UptimePct    *float64    `json:"uptime_pct,omitempty"`
	RecentChecks []miniCheck `json:"recent_checks,omitempty"`
}

// miniCheck is a compact check summary for the monitors list.
type miniCheck struct {
	Status string `json:"status"`
}

func (h *MonitorHandler) List(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	filter := monitorFilterFromQuery(r)
	labels, err := labelFilterFromQuery(r.URL.Query()["label"])
	if err != nil {
		errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	filter.Labels = labels
	if filter.Cursor != "" {
		if _, err := store.DecodeMonitorCursor(filter.Cursor); err != nil {
			errorResponse(w, http.StatusBadRequest, "invalid cursor")
			return
		}
	}
	pageSize := filter.Limit
	filter.Limit = pageSize + 1
	monitors, err := h.store.Monitors().ListByOrg(r.Context(), claims.OrgID, filter)
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to list monitors")
		return
	}
	if len(monitors) > pageSize {
		monitors = monitors[:pageSize]
		last := monitors[len(monitors)-1]
		w.Header().Set("X-Next-Cursor", store.EncodeMonitorCursor(last.Name, last.ID))
	}

	ids := make([]string, len(monitors))
	for i, m := range monitors {
		ids[i] = m.ID
	}
	statuses := monitorStatuses(r.Context(), h.store, ids)

	if labelsByMonitor, err := h.store.Monitors().GetLabelsByMonitors(r.Context(), ids); err == nil {
		for _, m := range monitors {
			if labels := labelsByMonitor[m.ID]; len(labels) > 0 {
				m.Labels = labels
			}
		}
	}

	extensionFields := h.extensions.encodeBatch(r.Context(), monitors)
	result := make([]any, len(monitors))
	for i, m := range monitors {
		var fields map[string]any
		if extensionFields != nil {
			fields = extensionFields[i]
		}
		result[i] = withExtensionFields(m, listedMonitor(m, statuses[m.ID]), fields)
	}
	jsonResponse(w, http.StatusOK, result)
}

const maxLabelFilters = 20

func labelFilterFromQuery(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	if len(values) > maxLabelFilters {
		return nil, fmt.Errorf("at most %d label filters", maxLabelFilters)
	}
	labels := make(map[string]string, len(values))
	for _, v := range values {
		key, value, _ := strings.Cut(v, ":")
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("label filter %q has no key", v)
		}
		if _, repeated := labels[key]; repeated {
			return nil, fmt.Errorf("label filter key %q given more than once", key)
		}
		labels[key] = strings.TrimSpace(value)
	}
	return labels, nil
}

func monitorFilterFromQuery(r *http.Request) store.MonitorFilter {
	q := r.URL.Query()
	var enabled *bool
	if e := q.Get("enabled"); e != "" {
		v := e == "true"
		enabled = &v
	}
	return store.MonitorFilter{
		ListParams: paginationFromQuery(r),
		Type:       q.Get("type"),
		Status:     q.Get("status"),
		Enabled:    enabled,
		Query:      q.Get("q"),
		GroupID:    q.Get("group_id"),
		ServiceID:  q.Get("service_id"),
		Cursor:     q.Get("cursor"),
	}
}

func monitorStatuses(ctx context.Context, s store.Store, ids []string) map[string]*domain.MonitorStatus {
	provider, ok := s.(store.MonitorStatusProvider)
	if !ok || len(ids) == 0 {
		return nil
	}
	statuses, err := provider.MonitorStatus().GetByMonitors(ctx, ids)
	if err != nil {
		slog.Warn("list monitor status", "error", err)
		return nil
	}
	return statuses
}

func listedMonitor(m *domain.Monitor, status *domain.MonitorStatus) monitorWithStatus {
	item := monitorWithStatus{Monitor: m, Status: "unknown", Endpoint: monitorEndpoint(m)}
	if status == nil {
		return item
	}
	item.Status = string(status.Status)
	latency := status.LatencyMS
	item.LatencyMS = &latency
	if status.Recent == "" {
		return item
	}
	upCount := 0
	item.RecentChecks = make([]miniCheck, len(status.Recent))
	for i := range len(status.Recent) {
		checkStatus := recentCheckStatus(status.Recent[i])
		item.RecentChecks[i] = miniCheck{Status: string(checkStatus)}
		if checkStatus == domain.StatusUp {
			upCount++
		}
	}
	pct := float64(upCount) / float64(len(status.Recent)) * 100
	item.UptimePct = &pct
	return item
}

func recentCheckStatus(c byte) domain.CheckStatus {
	switch c {
	case 'd':
		return domain.StatusDown
	case 'g':
		return domain.StatusDegraded
	default:
		return domain.StatusUp
	}
}

type monitorSummaryCounts struct {
	Total    int `json:"total"`
	Enabled  int `json:"enabled"`
	Up       int `json:"up"`
	Down     int `json:"down"`
	Degraded int `json:"degraded"`
	Unknown  int `json:"unknown"`
}

func (h *MonitorHandler) Summary(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	total, enabled, err := h.store.Monitors().CountByOrg(r.Context(), claims.OrgID)
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to count monitors")
		return
	}
	byStatus, err := h.store.Monitors().CountEnabledByStatus(r.Context(), claims.OrgID)
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to count monitor status")
		return
	}
	counts := monitorSummaryCounts{
		Total:    total,
		Enabled:  enabled,
		Up:       byStatus[domain.StatusUp],
		Down:     byStatus[domain.StatusDown],
		Degraded: byStatus[domain.StatusDegraded],
		Unknown:  byStatus[store.UnknownMonitorStatus],
	}
	jsonResponse(w, http.StatusOK, counts)
}

const allMonitorsPageSize = 500

func listAllMonitors(ctx context.Context, s store.Store, orgID string, filter store.MonitorFilter) ([]*domain.Monitor, error) {
	filter.Limit = allMonitorsPageSize
	filter.Offset = 0
	filter.Cursor = ""
	var out []*domain.Monitor
	for {
		page, err := s.Monitors().ListByOrg(ctx, orgID, filter)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < allMonitorsPageSize {
			return out, nil
		}
		last := page[len(page)-1]
		filter.Cursor = store.EncodeMonitorCursor(last.Name, last.ID)
	}
}

// monitorDetailResponse wraps a Monitor with a parsed Endpoint field.
type monitorDetailResponse struct {
	*domain.Monitor
	Endpoint    string     `json:"endpoint,omitempty"`
	Status      string     `json:"status,omitempty"`
	StatusSince *time.Time `json:"status_since,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	ServiceName string     `json:"service_name,omitempty"`
}

func (h *MonitorHandler) Get(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	claims := middleware.GetClaims(r.Context())
	if m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}

	// Enrich with labels.
	labels, err := h.store.Monitors().GetLabels(r.Context(), m.ID)
	if err == nil && len(labels) > 0 {
		m.Labels = labels
	}

	resp := monitorDetailResponse{
		Monitor:  m,
		Endpoint: monitorEndpoint(m),
	}

	// Include current status and when it started.
	if current, err := store.CurrentStatus(r.Context(), h.store, id); err == nil && current != nil {
		resp.Status = string(current.Status)
		resp.LastError = current.Error
		since := current.StatusSince
		resp.StatusSince = &since
	}

	resp.ServiceName = lookupServiceName(r.Context(), h.store, m.ServiceID)

	jsonResponse(w, http.StatusOK, h.extensions.withFields(r.Context(), m, resp))
}

func (h *MonitorHandler) Create(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())

	var raw json.RawMessage
	if err := decodeBody(r, &raw); err != nil {
		errorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}
	var m domain.Monitor
	if err := json.Unmarshal(raw, &m); err != nil {
		errorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}
	org, err := h.store.Orgs().GetByID(r.Context(), claims.OrgID)
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to get org")
		return
	}
	extensions, err := h.extensions.decode(withMonitorExtensionOrg(r.Context(), org), claims.OrgID, raw)
	if err != nil {
		writeMonitorExtensionError(w, err)
		return
	}

	// Same checks and server-side fields as bulk import.
	if err := prepareNewMonitor(r.Context(), h.store, org, &m, time.Now().UTC().Truncate(time.Second)); err != nil {
		writeMonitorPrepareError(w, err)
		return
	}

	// Monitor limit check (plan-aware).
	if err := checkMonitorLimitN(r.Context(), h.store, claims.OrgID, org, 1); err != nil {
		errorResponse(w, http.StatusForbidden, err.Error())
		return
	}
	extensions, err = h.extensions.prepare(r.Context(), &m, org, extensions)
	if err != nil {
		writeMonitorExtensionError(w, err)
		return
	}

	if err := h.store.Monitors().Create(r.Context(), &m); err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to create monitor")
		return
	}
	if len(m.Labels) > 0 {
		_ = h.store.Monitors().SetLabels(r.Context(), m.ID, m.Labels)
	}
	if err := h.extensions.apply(r.Context(), &m, org, extensions); err != nil {
		slog.Error("apply monitor extensions", "monitor_id", m.ID, "error", err)
		_ = h.store.Monitors().Delete(r.Context(), m.ID)
		errorResponse(w, http.StatusInternalServerError, "failed to create monitor")
		return
	}
	h.notifyChange(MonitorCreated, m.ID)
	jsonResponse(w, http.StatusCreated, h.extensions.withFields(r.Context(), &m, &m))
}

func (h *MonitorHandler) Update(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	claims := middleware.GetClaims(r.Context())

	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil || m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}

	var raw json.RawMessage
	if err := decodeBody(r, &raw); err != nil {
		errorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}
	var req monitorPatch
	if err := json.Unmarshal(raw, &req); err != nil {
		errorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}
	extensions, err := h.extensions.decode(r.Context(), claims.OrgID, raw)
	if err != nil {
		writeMonitorExtensionError(w, err)
		return
	}
	if err := req.validate(m); err != nil {
		errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}

	// SSRF protection: reject monitors targeting private/internal IPs.
	if req.hasConfig() {
		if err := validateMonitorTarget(m.Type, req.Config); err != nil {
			writeMonitorTargetError(w, err)
			return
		}
	}
	if req.RunbookURL != nil {
		if err := validateRunbookURL(*req.RunbookURL); err != nil {
			errorResponse(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	org, err := h.extensions.orgFor(r.Context(), h.store, claims.OrgID)
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to get org")
		return
	}
	if req.IntervalSeconds != nil {
		if org == nil {
			org, err = h.store.Orgs().GetByID(r.Context(), claims.OrgID)
			if err != nil {
				errorResponse(w, http.StatusInternalServerError, "failed to get org")
				return
			}
		}
		if err := checkIntervalFloor(org, *req.IntervalSeconds); err != nil {
			errorResponse(w, http.StatusForbidden, err.Error())
			return
		}
	}

	// Validate only the references this request changes, so a monitor
	// whose policy or group was since deleted can still be edited.
	// Escalation policy, group and service must belong to the caller's
	// org (the service check is a no-op in FOSS).
	changed := req.changedRefs(m)
	if err := validateMonitorRefs(r.Context(), h.store, claims.OrgID, &changed); err != nil {
		errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}

	before := *m
	req.apply(m)
	m.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	extensions, err = h.extensions.prepare(r.Context(), m, org, extensions)
	if err != nil {
		writeMonitorExtensionError(w, err)
		return
	}

	if err := h.store.Monitors().Update(r.Context(), m); err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to update monitor")
		return
	}
	if err := h.extensions.apply(r.Context(), m, org, extensions); err != nil {
		slog.Error("apply monitor extensions", "monitor_id", m.ID, "error", err)
		restored, restoreErr := h.store.Monitors().RestoreIfUnchanged(r.Context(), &before, m)
		switch {
		case restoreErr != nil:
			slog.Error("restore monitor after failed update", "monitor_id", m.ID, "error", restoreErr)
		case !restored:
			slog.Warn("monitor changed again before a failed update could be undone, keeping the newer edit", "monitor_id", m.ID)
		}
		h.notifyChange(MonitorUpdated, m.ID)
		errorResponse(w, http.StatusInternalServerError, "failed to update monitor")
		return
	}
	if req.Labels != nil {
		_ = h.store.Monitors().SetLabels(r.Context(), m.ID, *req.Labels)
		m.Labels = *req.Labels
	}
	h.notifyChange(MonitorUpdated, m.ID)
	jsonResponse(w, http.StatusOK, h.extensions.withFields(r.Context(), m, m))
}

func (h *MonitorHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	claims := middleware.GetClaims(r.Context())
	if m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	if err := h.store.Monitors().Delete(r.Context(), id); err != nil {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	h.notifyChange(MonitorDeleted, id)
	w.WriteHeader(http.StatusNoContent)
}

func (h *MonitorHandler) Pause(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	claims := middleware.GetClaims(r.Context())

	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil || m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	m.Enabled = false
	m.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	if err := h.store.Monitors().Update(r.Context(), m); err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to pause monitor")
		return
	}
	h.notifyChange(MonitorUpdated, m.ID)
	jsonResponse(w, http.StatusOK, m)
}

func (h *MonitorHandler) Resume(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	claims := middleware.GetClaims(r.Context())

	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil || m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	m.Enabled = true
	m.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	if err := h.store.Monitors().Update(r.Context(), m); err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to resume monitor")
		return
	}
	h.notifyChange(MonitorUpdated, m.ID)
	jsonResponse(w, http.StatusOK, m)
}

func (h *MonitorHandler) Mute(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	claims := middleware.GetClaims(r.Context())

	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil || m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	m.Muted = true
	m.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	if err := h.store.Monitors().Update(r.Context(), m); err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to mute monitor")
		return
	}
	h.notifyChange(MonitorUpdated, m.ID)
	jsonResponse(w, http.StatusOK, m)
}

func (h *MonitorHandler) Unmute(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	claims := middleware.GetClaims(r.Context())

	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil || m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	m.Muted = false
	m.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	if err := h.store.Monitors().Update(r.Context(), m); err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to unmute monitor")
		return
	}
	h.notifyChange(MonitorUpdated, m.ID)
	jsonResponse(w, http.StatusOK, m)
}

func (h *MonitorHandler) ListChecks(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	claims := middleware.GetClaims(r.Context())
	if m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	params := paginationFromQuery(r)
	filter := store.CheckFilter{ListParams: params}

	q := r.URL.Query()
	if s := q.Get("since"); s != "" {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			filter.Since = &t
		}
	}
	if u := q.Get("until"); u != "" {
		if t, err := time.Parse(time.RFC3339, u); err == nil {
			filter.Until = &t
		}
	}
	if st := q.Get("status"); st != "" {
		switch domain.CheckStatus(st) {
		case domain.StatusUp, domain.StatusDown, domain.StatusDegraded:
			filter.Status = st
		default:
			errorResponse(w, http.StatusBadRequest, "invalid status: must be up, down, or degraded")
			return
		}
	}

	// Floor the time range to the org's retention window so COUNT(*)
	// never scans beyond retained data  - prevents full-table scans.
	if filter.Since == nil {
		org, err := h.store.Orgs().GetByID(r.Context(), m.OrgID)
		if err == nil {
			days := retentionDaysForPlan(org.Plan)
			floor := time.Now().UTC().AddDate(0, 0, -days)
			filter.Since = &floor
		}
	}

	checks, err := h.store.Checks().ListByMonitor(r.Context(), id, filter)
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to list checks")
		return
	}
	total, countErr := h.store.Checks().CountByMonitor(r.Context(), id, filter)
	if countErr != nil {
		slog.Error("check count failed", "monitor", id, "error", countErr)
	}
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"checks": checks,
		"total":  total,
	})
}

func (h *MonitorHandler) CheckStats(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())

	// Serve from cache if fresh (60s TTL per org).
	if cached, ok := h.statsCache.Load(claims.OrgID); ok {
		cs := cached.(cachedStats)
		if time.Now().Before(cs.expiresAt) {
			jsonResponse(w, http.StatusOK, cs.data)
			return
		}
	}

	monitorCount, _, err := h.store.Monitors().CountByOrg(r.Context(), claims.OrgID)
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to count monitors")
		return
	}
	org, err := h.store.Orgs().GetByID(r.Context(), claims.OrgID)
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to load org")
		return
	}
	since := time.Now().UTC().AddDate(0, 0, -retentionDaysForPlan(org.Plan))
	totalChecks, oldest, newest, err := h.store.Checks().OrgCheckStats(r.Context(), claims.OrgID, since)
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to aggregate checks")
		return
	}
	data := map[string]interface{}{
		"monitor_count": monitorCount,
		"total_checks":  totalChecks,
		"oldest":        oldest,
		"newest":        newest,
	}
	h.statsCache.Store(claims.OrgID, cachedStats{
		data:      data,
		expiresAt: time.Now().Add(60 * time.Second),
	})
	jsonResponse(w, http.StatusOK, data)
}

type uptimeSlot struct {
	OK        bool    `json:"ok"`
	Status    string  `json:"status"`
	UptimePct float64 `json:"uptime_pct"`
}

func (h *MonitorHandler) Uptime(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	claims := middleware.GetClaims(r.Context())
	if m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}

	result := make(map[string][]uptimeSlot)

	// Try rollups first.
	hourly, _ := h.store.Checks().GetRollups(r.Context(), id, "hourly")
	daily, _ := h.store.Checks().GetRollups(r.Context(), id, "daily")

	if len(hourly) > 0 || len(daily) > 0 {
		if len(hourly) > 0 {
			slots := rollupSlots(hourly)
			if len(slots) > 24 {
				slots = slots[len(slots)-24:]
			}
			result["24h"] = slots
		}
		if len(daily) > 0 {
			slots := rollupSlots(daily)
			for _, kv := range []struct {
				key string
				n   int
			}{{"7d", 7}, {"30d", 30}, {"90d", 90}} {
				s := slots
				if len(s) > kv.n {
					s = s[len(s)-kv.n:]
				}
				result[kv.key] = s
			}
		}
	} else {
		// Fallback: compute uptime from raw checks.
		checks, err := h.store.Checks().ListByMonitor(r.Context(), id, store.CheckFilter{
			ListParams: store.ListParams{Limit: 200},
		})
		if err == nil && len(checks) > 0 {
			slots := make([]uptimeSlot, len(checks))
			for i, c := range checks {
				status := "up"
				switch c.Status {
				case domain.StatusDegraded:
					status = "degraded"
				case domain.StatusDown:
					status = "down"
				}
				slots[i] = uptimeSlot{
					OK:        c.Status == domain.StatusUp,
					Status:    status,
					UptimePct: 100,
				}
				if c.Status != domain.StatusUp {
					slots[i].UptimePct = 0
				}
			}
			// Use all checks for 24h view.
			result["24h"] = slots
		}
	}

	jsonResponse(w, http.StatusOK, result)
}

func rollupSlots(rollups []*domain.MonitorRollup) []uptimeSlot {
	slots := make([]uptimeSlot, len(rollups))
	for i, r := range rollups {
		status := "up"
		if r.UptimePct < 99.0 {
			status = "degraded"
		}
		if r.UptimePct < 90.0 {
			status = "down"
		}
		slots[i] = uptimeSlot{
			OK:        r.UptimePct >= 99.0,
			Status:    status,
			UptimePct: r.UptimePct,
		}
	}
	return slots
}

type latencyPoint struct {
	Time      time.Time `json:"time"`
	LatencyMS float64   `json:"latency_ms"`
	P95MS     float64   `json:"p95_ms"`
	P99MS     float64   `json:"p99_ms"`
}

func (h *MonitorHandler) Latency(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	claims := middleware.GetClaims(r.Context())
	if m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	// Try rollups first; fall back to raw checks if no rollups exist.
	rollups, err := h.store.Checks().GetRollups(r.Context(), id, "hourly")
	if err == nil && len(rollups) > 0 {
		points := make([]latencyPoint, len(rollups))
		for i, r := range rollups {
			points[i] = latencyPoint{
				Time:      r.PeriodStart,
				LatencyMS: r.AvgLatencyMS,
				P95MS:     r.P95LatencyMS,
				P99MS:     r.P99LatencyMS,
			}
		}
		jsonResponse(w, http.StatusOK, points)
		return
	}

	// Fallback: compute from raw checks.
	checks, err := h.store.Checks().ListByMonitor(r.Context(), id, store.CheckFilter{
		ListParams: store.ListParams{Limit: 100},
	})
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to get latency data")
		return
	}
	points := make([]latencyPoint, len(checks))
	for i, c := range checks {
		points[i] = latencyPoint{
			Time:      c.CheckedAt,
			LatencyMS: float64(c.LatencyMS),
		}
	}
	jsonResponse(w, http.StatusOK, points)
}

func (h *MonitorHandler) SetLabels(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	claims := middleware.GetClaims(r.Context())
	if m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	var labels map[string]string
	if err := decodeBody(r, &labels); err != nil {
		errorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := h.store.Monitors().SetLabels(r.Context(), id, labels); err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to set labels")
		return
	}
	jsonResponse(w, http.StatusOK, labels)
}

func (h *MonitorHandler) DeleteLabel(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	m, err := h.store.Monitors().GetByID(r.Context(), id)
	if err != nil {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	claims := middleware.GetClaims(r.Context())
	if m.OrgID != claims.OrgID {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	key := chi.URLParam(r, "key")
	if err := h.store.Monitors().DeleteLabel(r.Context(), id, key); err != nil {
		errorResponse(w, http.StatusNotFound, "label not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *MonitorHandler) Heartbeat(w http.ResponseWriter, r *http.Request) {
	monitorID := chi.URLParam(r, "monitorID")

	m, err := h.store.Monitors().GetByID(r.Context(), monitorID)
	if err != nil {
		errorResponse(w, http.StatusNotFound, "monitor not found")
		return
	}
	if m.Type != domain.MonitorHeartbeat {
		errorResponse(w, http.StatusBadRequest, "not a heartbeat monitor")
		return
	}
	token := r.URL.Query().Get("token")
	// An empty stored token must never authenticate: ConstantTimeCompare
	// of two empty strings returns 1.
	if m.HeartbeatToken == "" || token == "" ||
		subtle.ConstantTimeCompare([]byte(token), []byte(m.HeartbeatToken)) != 1 {
		errorResponse(w, http.StatusUnauthorized, "invalid heartbeat token")
		return
	}

	now := time.Now().UTC()

	// Capture the ping's source IP. trustedProxyRealIP middleware has
	// already resolved X-Forwarded-For / CF-Connecting-IP / X-Real-IP
	// into r.RemoteAddr when the direct peer is a trusted proxy, so we
	// only need to strip an optional port here.
	sourceIP := r.RemoteAddr
	if host, _, err := net.SplitHostPort(sourceIP); err == nil {
		sourceIP = host
	}
	meta, err := json.Marshal(map[string]string{"source_ip": sourceIP})
	if err != nil {
		meta = []byte(`{}`)
	}

	check := &domain.MonitorCheck{
		ID:        uuid.New().String(),
		MonitorID: monitorID,
		Status:    domain.StatusUp,
		LatencyMS: 0,
		Metadata:  string(meta),
		CheckedAt: now,
	}
	if err := RecordIngestedCheck(r.Context(), h.store, h.statusSink, m, check, true); err != nil {
		slog.Warn("heartbeat status update", "monitor_id", m.ID, "error", err)
		errorResponse(w, http.StatusInternalServerError, "failed to record heartbeat")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
}

func RecordIngestedCheck(ctx context.Context, s store.Store, sink checkpersist.TransitionSink, m *domain.Monitor, check *domain.MonitorCheck, ping bool) error {
	if err := recordIngestedStatus(ctx, s, sink, m, check, ping); err != nil {
		return err
	}
	if err := s.Checks().Create(ctx, check); err != nil {
		slog.Warn("ingested check stored in monitor status, history write failed", "monitor_id", m.ID, "error", err)
	}
	return nil
}

func (h *MonitorHandler) SetExtensions(x *Extensions) {
	h.extensions = x
}

func (h *MonitorHandler) SetStatusSink(sink checkpersist.TransitionSink) {
	h.statusSink = sink
}

func recordIngestedStatus(ctx context.Context, s store.Store, sink checkpersist.TransitionSink, m *domain.Monitor, check *domain.MonitorCheck, ping bool) error {
	provider, ok := s.(store.MonitorStatusProvider)
	if !ok {
		return nil
	}
	statuses := provider.MonitorStatus()
	at := check.CheckedAt.UTC().Truncate(time.Millisecond)
	prev, err := statuses.Get(ctx, m.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	next := ingestedStatus(prev, m, check, ping)
	if next != nil {
		if err := statuses.UpsertBatch(ctx, []*domain.MonitorStatus{next}); err != nil {
			return err
		}
		if prev == nil || prev.Status != next.Status {
			announceStatusChange(ctx, sink, prev, check, next)
		}
	}
	if !ping {
		return nil
	}
	return statuses.TouchPing(ctx, m.ID, m.OrgID, at)
}

func ingestedStatus(prev *domain.MonitorStatus, m *domain.Monitor, check *domain.MonitorCheck, ping bool) *domain.MonitorStatus {
	if ping {
		if prev != nil && prev.Status == domain.StatusUp {
			return nil
		}
		return heartbeatUpStatus(prev, m, check.CheckedAt.UTC().Truncate(time.Millisecond))
	}
	next, historyOnly := checkpersist.SingleSourceEvaluator{}.Evaluate(prev, checkpersist.Result{Check: *check, OrgID: m.OrgID, Type: m.Type})
	if historyOnly {
		return nil
	}
	next.UpdatedAt = time.Now().UTC()
	return &next
}

func announceStatusChange(ctx context.Context, sink checkpersist.TransitionSink, prev *domain.MonitorStatus, check *domain.MonitorCheck, next *domain.MonitorStatus) {
	if sink == nil {
		return
	}
	t := checkpersist.Transition{MonitorID: next.MonitorID, OrgID: next.OrgID, To: next.Status, Check: *check, Status: *next}
	if prev != nil {
		t.From = prev.Status
	}
	sink.Transitioned(ctx, t)
}

func heartbeatUpStatus(prev *domain.MonitorStatus, m *domain.Monitor, at time.Time) *domain.MonitorStatus {
	next := &domain.MonitorStatus{
		MonitorID:     m.ID,
		OrgID:         m.OrgID,
		Status:        domain.StatusUp,
		LastCheckedAt: at,
		StatusSince:   at,
		Recent:        checkpersist.PrependRecent("", domain.StatusUp),
		LastPingAt:    &at,
		UpdatedAt:     at,
	}
	if prev != nil {
		next.Recent = checkpersist.PrependRecent(prev.Recent, domain.StatusUp)
	}
	return next
}

// validateRunbookURL rejects dangerous URI schemes (javascript:, data:, etc.)
// in runbook URLs. Empty URLs are allowed (field is optional).
func validateRunbookURL(rawURL string) error {
	if rawURL == "" {
		return nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid runbook URL")
	}
	switch u.Scheme {
	case "https", "http", "":
		return nil
	default:
		return fmt.Errorf("runbook URL must use https:// or http://")
	}
}
