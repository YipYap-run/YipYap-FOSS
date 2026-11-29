package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/middleware"
	"github.com/YipYap-run/YipYap-FOSS/internal/auth"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
)

func TestAuthChainLoadsUserAndOrgOnce(t *testing.T) {
	ctx := context.Background()
	base, err := sqlite.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := base.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = base.Close() })

	now := time.Now().UTC().Truncate(time.Second)
	org := &domain.Org{ID: "org-memo", Name: "Memo", Slug: "memo", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}
	if err := base.Orgs().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "user-memo", OrgID: org.ID, Email: "memo@example.com", PasswordHash: "x", Role: domain.RoleAdmin, CreatedAt: now, UpdatedAt: now}
	if err := base.Users().Create(ctx, user); err != nil {
		t.Fatal(err)
	}

	var userReads, orgReads atomic.Int64
	s := base.WithQueryObserver(func(q string) {
		switch {
		case strings.Contains(q, "FROM users WHERE id = ?"):
			userReads.Add(1)
		case strings.Contains(q, "FROM orgs WHERE id = ?"):
			orgReads.Add(1)
		}
	})
	fakeAuth := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims := &auth.Claims{UserID: user.ID, OrgID: org.ID, Role: "admin", AMR: auth.AMRPassword}
			next.ServeHTTP(w, r.WithContext(middleware.SetClaims(r.Context(), claims)))
		})
	}
	reached := false
	h := authedChain(s, fakeAuth)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	}))

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/monitors", nil))
	if !reached || w.Code != http.StatusOK {
		t.Fatalf("chain did not reach the handler: status %d body %s", w.Code, w.Body.String())
	}
	if userReads.Load() != 1 {
		t.Errorf("auth chain read the user %d times, want 1", userReads.Load())
	}
	if orgReads.Load() > 1 {
		t.Errorf("auth chain read the org %d times, want at most 1", orgReads.Load())
	}

	userReads.Store(0)
	if err := base.Users().Disable(ctx, user.ID, now); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/monitors", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("disabled user got status %d on the next request, want 403", w.Code)
	}
}
