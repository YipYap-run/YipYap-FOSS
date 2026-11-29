package jobs

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
	"github.com/YipYap-run/YipYap-FOSS/internal/ticking"
)

type tallyDispatcher struct {
	mu     sync.Mutex
	counts map[string]int
}

func (d *tallyDispatcher) Dispatch(_ context.Context, e *ticking.Entry, _ time.Time) bool {
	d.mu.Lock()
	d.counts[e.Monitor.ID]++
	d.mu.Unlock()
	return true
}

func (d *tallyDispatcher) snapshot() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make(map[string]int, len(d.counts))
	for k, v := range d.counts {
		out[k] = v
	}
	return out
}

func addSecondlyMonitor(t *testing.T, s *sqlite.SQLiteStore, orgID string) string {
	t.Helper()
	now := time.Now().UTC()
	m := &domain.Monitor{
		ID: uuid.NewString(), OrgID: orgID, Name: "m", Type: domain.MonitorHTTP,
		Config: json.RawMessage(`{"url":"https://example.com"}`), IntervalSeconds: 1, TimeoutSeconds: 5,
		Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Monitors().Create(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	return m.ID
}

func TestOrgDeleteStopsSchedulingItsMonitors(t *testing.T) {
	ctx := context.Background()
	f := newOrphaningOrg(t)
	s := f.s
	now := time.Now().UTC()
	other := &domain.Org{ID: "org-2", Name: "Other", Slug: "other", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}
	if err := s.Orgs().Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	doomed := []string{addSecondlyMonitor(t, s, f.org.ID), addSecondlyMonitor(t, s, f.org.ID), addSecondlyMonitor(t, s, f.org.ID)}
	survivor := addSecondlyMonitor(t, s, other.ID)

	d := &tallyDispatcher{counts: map[string]int{}}
	sched := ticking.NewScheduler(ticking.SchedulerConfig{DB: s, Dispatch: d})
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { _ = sched.Run(runCtx) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		counts := d.snapshot()
		ready := counts[survivor] > 0
		for _, id := range doomed {
			ready = ready && counts[id] > 0
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("monitors never dispatched: %v", counts)
		}
		time.Sleep(20 * time.Millisecond)
	}

	var removed []string
	var removedMu sync.Mutex
	cleanupDisabledAccounts(ctx, s, func(id string) {
		removedMu.Lock()
		removed = append(removed, id)
		removedMu.Unlock()
		sched.Remove(id)
	})
	if len(removed) != len(doomed) {
		t.Fatalf("removal callback fired for %v, want the %d monitors of the deleted org", removed, len(doomed))
	}
	if sched.Len() != 1 {
		t.Fatalf("scheduler holds %d monitors after org delete, want 1", sched.Len())
	}

	before := d.snapshot()
	time.Sleep(2500 * time.Millisecond)
	after := d.snapshot()
	for _, id := range doomed {
		if after[id] != before[id] {
			t.Fatalf("deleted monitor %s dispatched %d more times", id, after[id]-before[id])
		}
	}
	if after[survivor] <= before[survivor] {
		t.Fatal("monitor of the remaining org stopped being dispatched")
	}
}

type orphaningOrg struct {
	s   *sqlite.SQLiteStore
	org *domain.Org
}

func newOrphaningOrg(t *testing.T) *orphaningOrg {
	t.Helper()
	ctx := context.Background()
	s, err := sqlite.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	org := &domain.Org{ID: "org-1", Name: "Acme", Slug: "acme", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}
	if err := s.Orgs().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	user := &domain.User{ID: "user-1", OrgID: org.ID, Email: "alice@example.com", PasswordHash: "hash", Role: domain.RoleAdmin, CreatedAt: now, UpdatedAt: now}
	if err := s.Users().Create(ctx, user); err != nil {
		t.Fatal(err)
	}
	if err := s.Users().Disable(ctx, user.ID, now.Add(-accountDisableGracePeriod-time.Hour)); err != nil {
		t.Fatal(err)
	}
	return &orphaningOrg{s: s, org: org}
}
