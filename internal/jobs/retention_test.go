package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

type countingChecks struct {
	store.CheckStore
	deletes     int
	batchSizes  []int
	perMonitors int
}

func (c *countingChecks) DeleteOlderThanBatch(ctx context.Context, ids []string, cutoff time.Time) (int64, error) {
	c.deletes++
	c.batchSizes = append(c.batchSizes, len(ids))
	return c.CheckStore.DeleteOlderThanBatch(ctx, ids, cutoff)
}

func (c *countingChecks) PruneBefore(ctx context.Context, monitorID string, before time.Time) (int64, error) {
	c.perMonitors++
	return c.CheckStore.PruneBefore(ctx, monitorID, before)
}

type countingStore struct {
	store.Store
	checks *countingChecks
}

func (c *countingStore) Checks() store.CheckStore { return c.checks }

func newCountingStore(s store.Store) *countingStore {
	return &countingStore{Store: s, checks: &countingChecks{CheckStore: s.Checks()}}
}

func seedMonitors(t *testing.T, s store.Store, orgID string, count int, enabled bool) []string {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	ids := make([]string, 0, count)
	for i := 0; i < count; i++ {
		m := &domain.Monitor{
			ID:              uuid.NewString(),
			OrgID:           orgID,
			Name:            fmt.Sprintf("m-%d", i),
			Type:            domain.MonitorHTTP,
			Config:          json.RawMessage(`{"url":"https://example.com"}`),
			IntervalSeconds: 60,
			TimeoutSeconds:  10,
			Enabled:         enabled,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if err := s.Monitors().Create(context.Background(), m); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	return ids
}

func seedCheckAt(t *testing.T, s store.Store, monitorID string, at time.Time) {
	t.Helper()
	c := &domain.MonitorCheck{MonitorID: monitorID, Status: domain.StatusUp, LatencyMS: 5, CheckedAt: at}
	if err := s.Checks().Create(context.Background(), c); err != nil {
		t.Fatal(err)
	}
}

func orgOf(t *testing.T, s store.Store, monitorID string) string {
	t.Helper()
	m, err := s.Monitors().GetByID(context.Background(), monitorID)
	if err != nil {
		t.Fatal(err)
	}
	return m.OrgID
}

func TestRetentionPrunesDisabledMonitors(t *testing.T) {
	s := newRollupTestStore(t)
	ctx := context.Background()
	enabledID := seedRollupOrgMonitor(t, s)
	orgID := orgOf(t, s, enabledID)
	disabledIDs := seedMonitors(t, s, orgID, 1, false)

	old := time.Now().UTC().AddDate(0, 0, -400)
	recent := time.Now().UTC().Add(-time.Hour)
	for _, id := range []string{enabledID, disabledIDs[0]} {
		seedCheckAt(t, s, id, old)
		seedCheckAt(t, s, id, recent)
	}

	pruneAll(ctx, s)

	for _, id := range []string{enabledID, disabledIDs[0]} {
		n, err := s.Checks().CountByMonitor(ctx, id, store.CheckFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("monitor %s keeps %d checks, want only the recent one", id, n)
		}
	}
}

func TestRetentionBatchesBy500(t *testing.T) {
	s := newRollupTestStore(t)
	ctx := context.Background()
	firstID := seedRollupOrgMonitor(t, s)
	orgID := orgOf(t, s, firstID)
	seedMonitors(t, s, orgID, 1199, true)

	counting := newCountingStore(s)
	pruneAll(ctx, counting)

	if want := []int{500, 500, 200}; !slices.Equal(counting.checks.batchSizes, want) {
		t.Fatalf("batch sizes %v, want %v so no more than one page of ids is held per retention group", counting.checks.batchSizes, want)
	}
	if counting.checks.perMonitors != 0 {
		t.Fatalf("per-monitor prunes = %d, want 0", counting.checks.perMonitors)
	}
}

func TestRetentionBatchesSmallOrgsTogether(t *testing.T) {
	s := newRollupTestStore(t)
	ctx := context.Background()
	var want int
	for range 3 {
		firstID := seedRollupOrgMonitor(t, s)
		seedMonitors(t, s, orgOf(t, s, firstID), 199, true)
		want += 200
	}

	counting := newCountingStore(s)
	pruneAll(ctx, counting)

	total := 0
	for _, size := range counting.checks.batchSizes {
		if size > 500 {
			t.Fatalf("a prune call held %d ids, want at most 500", size)
		}
		total += size
	}
	if total != want || counting.checks.deletes != 2 {
		t.Fatalf("pruned %d ids in %d calls (sizes %v), want %d ids in 2 calls across orgs", total, counting.checks.deletes, counting.checks.batchSizes, want)
	}
}

type cancellingMonitors struct {
	store.MonitorStore
	cancel context.CancelFunc
}

func (m cancellingMonitors) ListIDsByOrg(ctx context.Context, orgID, afterID string, limit int) ([]string, error) {
	ids, err := m.MonitorStore.ListIDsByOrg(ctx, orgID, afterID, limit)
	m.cancel()
	return ids, err
}

type shutdownStore struct {
	*countingStore
	cancel context.CancelFunc
}

func (s shutdownStore) Monitors() store.MonitorStore {
	return cancellingMonitors{MonitorStore: s.countingStore.Monitors(), cancel: s.cancel}
}

func TestRetentionStopsPruningOnceCancelled(t *testing.T) {
	s := newRollupTestStore(t)
	firstID := seedRollupOrgMonitor(t, s)
	seedMonitors(t, s, orgOf(t, s, firstID), 9, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	counting := newCountingStore(s)
	pruneAll(ctx, shutdownStore{countingStore: counting, cancel: cancel})

	if counting.checks.deletes != 0 {
		t.Fatalf("pruned %d batches after shutdown, want none", counting.checks.deletes)
	}
}
