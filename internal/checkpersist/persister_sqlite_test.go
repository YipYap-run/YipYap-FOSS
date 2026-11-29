package checkpersist

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
)

func openSQLite(t *testing.T) *sqlite.SQLiteStore {
	t.Helper()
	st, err := sqlite.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func seedMonitor(t *testing.T, st *sqlite.SQLiteStore, orgID, id string) {
	t.Helper()
	cfg, _ := json.Marshal(domain.HTTPCheckConfig{URL: "http://example.com", ExpectedStatus: 200})
	now := time.Now().UTC()
	m := &domain.Monitor{
		ID: id, OrgID: orgID, Name: id, Type: domain.MonitorHTTP, Config: cfg,
		IntervalSeconds: 60, TimeoutSeconds: 5, Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.Monitors().Create(context.Background(), m); err != nil {
		t.Fatal(err)
	}
}

func TestApplySkipsDeletedMonitor(t *testing.T) {
	ctx := context.Background()
	st := openSQLite(t)
	now := time.Now().UTC()
	org := &domain.Org{ID: "org-1", Name: "Org", Slug: "org-1", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}
	if err := st.Orgs().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"keep-1", "gone", "keep-2"} {
		seedMonitor(t, st, org.ID, id)
	}
	if err := st.Monitors().Delete(ctx, "gone"); err != nil {
		t.Fatal(err)
	}

	p := New(st.MonitorStatus(), st.Checks(), SingleSourceEvaluator{}, nil)
	ts, err := p.Apply(ctx, []Result{
		result("keep-1", domain.StatusUp, at(1)),
		result("gone", domain.StatusDown, at(1)),
		result("keep-2", domain.StatusDown, at(1)),
	})

	if err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("err = %v, want an error naming the deleted monitor", err)
	}
	if len(ts) != 2 {
		t.Errorf("transitions = %d, want 2", len(ts))
	}
	for _, id := range []string{"keep-1", "keep-2"} {
		checks, err := st.Checks().ListByMonitor(ctx, id, store.CheckFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(checks) != 1 {
			t.Errorf("%s history rows = %d, want 1", id, len(checks))
		}
		if _, err := st.MonitorStatus().Get(ctx, id); err != nil {
			t.Errorf("%s status missing: %v", id, err)
		}
	}
}
