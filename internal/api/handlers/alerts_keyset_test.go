package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/api/middleware"
	"github.com/YipYap-run/YipYap-FOSS/internal/auth"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

func TestAlertsKeysetPaging(t *testing.T) {
	s, firing, user := setupAlertHandlerTest(t)
	ctx := context.Background()
	base := firing.StartedAt.Add(-time.Hour)
	for i := range 9 {
		resolvedAt := base
		a := &domain.Alert{ID: uuid.New().String(), MonitorID: firing.MonitorID, OrgID: firing.OrgID,
			Status: domain.AlertResolved, Severity: domain.SeverityWarning,
			StartedAt: base.Add(-time.Duration(i/3) * time.Minute), ResolvedAt: &resolvedAt}
		if err := s.Alerts().Create(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	h := handlers.NewAlertHandler(s)
	rctx := middleware.SetClaims(context.Background(), &auth.Claims{UserID: user.ID, OrgID: firing.OrgID, Role: "member"})
	list := func(query string) (int, []string, string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.List(w, httptest.NewRequest("GET", "/alerts?"+query, nil).WithContext(rctx))
		if w.Code != http.StatusOK {
			return w.Code, nil, ""
		}
		var out []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(out))
		for i, a := range out {
			ids[i] = a.ID
		}
		return w.Code, ids, w.Header().Get("X-Next-Cursor")
	}

	_, all, next := list("limit=100")
	if len(all) != 10 {
		t.Fatalf("offset listing returned %d alerts, want 10", len(all))
	}
	if next != "" {
		t.Fatalf("a complete page set X-Next-Cursor %q", next)
	}

	var paged []string
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("keyset paging did not terminate")
		}
		q := url.Values{"limit": {"4"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		code, ids, nextCursor := list(q.Encode())
		if code != http.StatusOK {
			t.Fatalf("page %d status %d", pages, code)
		}
		paged = append(paged, ids...)
		if nextCursor == "" {
			break
		}
		cursor = nextCursor
	}
	if !slices.Equal(paged, all) {
		t.Fatalf("keyset pages %v differ from the offset order %v", paged, all)
	}

	_, offsetPage, _ := list("limit=4&offset=4")
	if !slices.Equal(offsetPage, all[4:8]) {
		t.Fatalf("offset paging broke: got %v, want %v", offsetPage, all[4:8])
	}

	for _, bad := range []string{"%%%", "bm90LWEtY3Vyc29y", "AA"} {
		if code, _, _ := list("cursor=" + url.QueryEscape(bad)); code != http.StatusBadRequest {
			t.Errorf("cursor %q returned %d, want 400", bad, code)
		}
	}
}
