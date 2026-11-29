package handlers

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/middleware"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

const (
	maxMonitorNameLookups = 100
	maxDistinctLabels     = 200
)

type MonitorLookupHandler struct {
	store store.Store
}

func NewMonitorLookupHandler(s store.Store) *MonitorLookupHandler {
	return &MonitorLookupHandler{store: s}
}

type monitorName struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (h *MonitorLookupHandler) Names(w http.ResponseWriter, r *http.Request) {
	ids := distinctNonEmpty(r.URL.Query()["id"])
	if len(ids) > maxMonitorNameLookups {
		errorResponse(w, http.StatusBadRequest, fmt.Sprintf("at most %d ids", maxMonitorNameLookups))
		return
	}
	out := []monitorName{}
	if len(ids) == 0 {
		jsonResponse(w, http.StatusOK, out)
		return
	}
	names, err := h.store.Monitors().GetNamesByIDs(r.Context(), middleware.GetClaims(r.Context()).OrgID, ids)
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to look up monitors")
		return
	}
	for _, id := range ids {
		if name, ok := names[id]; ok {
			out = append(out, monitorName{ID: id, Name: name})
		}
	}
	jsonResponse(w, http.StatusOK, out)
}

func (h *MonitorLookupHandler) Labels(w http.ResponseWriter, r *http.Request) {
	labels, err := h.store.Monitors().ListDistinctLabels(r.Context(), middleware.GetClaims(r.Context()).OrgID, maxDistinctLabels)
	if err != nil {
		errorResponse(w, http.StatusInternalServerError, "failed to list labels")
		return
	}
	jsonResponse(w, http.StatusOK, labels)
}

func distinctNonEmpty(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}
