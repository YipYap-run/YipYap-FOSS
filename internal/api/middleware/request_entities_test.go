package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/middleware"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
)

func newObservedEntityStore(t *testing.T) (*sqlite.SQLiteStore, *atomic.Int64, *atomic.Int64) {
	t.Helper()
	base, err := sqlite.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := base.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = base.Close() })
	var userReads, orgReads atomic.Int64
	observed := base.WithQueryObserver(func(q string) {
		switch {
		case strings.Contains(q, "FROM users WHERE id = ?"):
			userReads.Add(1)
		case strings.Contains(q, "FROM orgs WHERE id = ?"):
			orgReads.Add(1)
		}
	})
	now := time.Now().UTC().Truncate(time.Second)
	if err := base.Orgs().Create(context.Background(), &domain.Org{ID: "o1", Name: "O", Slug: "o1", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := base.Users().Create(context.Background(), &domain.User{ID: "u1", OrgID: "o1", Email: "u1@example.com", PasswordHash: "x", Role: domain.RoleMember, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	return observed, &userReads, &orgReads
}

func TestRequestEntitiesMemoisesWithinOneRequest(t *testing.T) {
	s, userReads, orgReads := newObservedEntityStore(t)
	handler := middleware.WithRequestEntities(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 3 {
			if _, err := middleware.RequestUser(r.Context(), s, "u1"); err != nil {
				t.Fatal(err)
			}
			if _, err := middleware.RequestOrg(r.Context(), s, "o1"); err != nil {
				t.Fatal(err)
			}
		}
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if userReads.Load() != 1 || orgReads.Load() != 1 {
		t.Fatalf("one request read users %d times and orgs %d times, want 1 each", userReads.Load(), orgReads.Load())
	}
}

func TestRequestEntitiesNeverSpanRequests(t *testing.T) {
	s, userReads, _ := newObservedEntityStore(t)
	var disabled bool
	handler := middleware.WithRequestEntities(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, err := middleware.RequestUser(r.Context(), s, "u1")
		if err != nil {
			t.Fatal(err)
		}
		disabled = u.DisabledAt != nil
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if err := s.Users().Disable(context.Background(), "u1", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if !disabled {
		t.Fatal("a user disabled between requests must be seen as disabled on the next request")
	}
	if userReads.Load() != 2 {
		t.Fatalf("two requests read users %d times, want 2", userReads.Load())
	}
}

func TestRequestEntitiesCopiesAreIndependent(t *testing.T) {
	s, _, _ := newObservedEntityStore(t)
	handler := middleware.WithRequestEntities(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first, _ := middleware.RequestOrg(r.Context(), s, "o1")
		first.Plan = domain.OrgPlan("mutated")
		second, _ := middleware.RequestOrg(r.Context(), s, "o1")
		if second.Plan != domain.PlanFree {
			t.Fatalf("mutating a returned org changed the memo: plan %q", second.Plan)
		}
		first.Plan = domain.OrgPlan("custom")
		middleware.RememberRequestOrg(r.Context(), first)
		third, _ := middleware.RequestOrg(r.Context(), s, "o1")
		if third.Plan != domain.OrgPlan("custom") {
			t.Fatalf("remembered org not returned: plan %q", third.Plan)
		}
		middleware.ForgetRequestOrg(r.Context(), "o1")
		fourth, _ := middleware.RequestOrg(r.Context(), s, "o1")
		if fourth.Plan != domain.PlanFree {
			t.Fatalf("forgotten org not reloaded: plan %q", fourth.Plan)
		}
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
}

func TestRequestEntitiesWithoutMiddlewareReadsStore(t *testing.T) {
	s, userReads, _ := newObservedEntityStore(t)
	for range 2 {
		if _, err := middleware.RequestUser(context.Background(), s, "u1"); err != nil {
			t.Fatal(err)
		}
	}
	if userReads.Load() != 2 {
		t.Fatalf("without the middleware each lookup must read the store, got %d reads", userReads.Load())
	}
}

func TestRequestEntitiesCopyTimePointers(t *testing.T) {
	s, _, _ := newObservedEntityStore(t)
	disabledAt := time.Now().UTC().Truncate(time.Second)
	if err := s.Users().Disable(context.Background(), "u1", disabledAt); err != nil {
		t.Fatal(err)
	}
	handler := middleware.WithRequestEntities(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first, err := middleware.RequestUser(r.Context(), s, "u1")
		if err != nil || first.DisabledAt == nil {
			t.Fatalf("user %+v, %v, want a disabled user", first, err)
		}
		*first.DisabledAt = time.Time{}
		second, _ := middleware.RequestUser(r.Context(), s, "u1")
		if second.DisabledAt == nil || !second.DisabledAt.Equal(disabledAt) {
			t.Fatalf("mutating the first copy's disabled time changed the memo: %v", second.DisabledAt)
		}
		*second.DisabledAt = time.Time{}
		third, _ := middleware.RequestUser(r.Context(), s, "u1")
		if !third.DisabledAt.Equal(disabledAt) {
			t.Fatalf("mutating a memoised copy's disabled time changed the memo: %v", third.DisabledAt)
		}

		grace := disabledAt.Add(time.Hour)
		org, _ := middleware.RequestOrg(r.Context(), s, "o1")
		org.PaidGraceUntil = &grace
		middleware.RememberRequestOrg(r.Context(), org)
		grace = time.Time{}
		remembered, _ := middleware.RequestOrg(r.Context(), s, "o1")
		if remembered.PaidGraceUntil == nil || !remembered.PaidGraceUntil.Equal(disabledAt.Add(time.Hour)) {
			t.Fatalf("changing the remembered org's grace time after remembering it changed the memo: %v", remembered.PaidGraceUntil)
		}
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
}
