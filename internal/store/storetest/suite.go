package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

type StatusStore interface {
	store.Store
	store.MonitorStatusProvider
	store.JobStateProvider
}

type Fixture struct {
	Store      StatusStore
	NewOrg     func(t *testing.T) *domain.Org
	NewMonitor func(t *testing.T, orgID string) *domain.Monitor
}

func RunCheckStoreSuite(t *testing.T, setup func(t *testing.T) Fixture) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T, Fixture)
	}{
		{"CreateBatchIsIdempotent", testCreateBatchIsIdempotent},
		{"CreateBatchChunksOver500", testCreateBatchChunksOver500},
		{"UpsertStatusIgnoresOlderResult", testUpsertStatusIgnoresOlderResult},
		{"GetMissingStatusIsNotFound", testGetMissingStatusIsNotFound},
		{"CountByStatusGroupsStatuses", testCountByStatusGroupsStatuses},
		{"MonitorStatusDeletedWithMonitor", testMonitorStatusDeletedWithMonitor},
		{"TouchPingCreatesOrUpdates", testTouchPingCreatesOrUpdates},
		{"JobStateRoundTrip", testJobStateRoundTrip},
		{"UpsertStatusAppliesNewerResultWithinSameSecond", testUpsertStatusAppliesNewerResultWithinSameSecond},
		{"TouchPingOrdersPingsWithinSameSecond", testTouchPingOrdersPingsWithinSameSecond},
		{"MonitorDeleteRemovesChecks", testMonitorDeleteRemovesChecks},
		{"OrgDeleteRemovesChecks", testOrgDeleteRemovesChecks},
		{"UpsertBatchKeepsNewerLastPing", testUpsertBatchKeepsNewerLastPing},
		{"UpsertAllowingSameTimeRestatesStatus", testUpsertAllowingSameTimeRestatesStatus},
		{"JobStateListPrefixAndDelete", testJobStateListPrefixAndDelete},
		{"StatusSinceBatchOnePageQuery", testStatusSinceBatchOnePageQuery},
		{"UpsertRollupsBatchesAndUpdates", testUpsertRollupsBatchesAndUpdates},
		{"ListIDsActiveBetweenSkipsIdlePausedMonitors", testListIDsActiveBetweenSkipsIdlePausedMonitors},
		{"RestoreIfUnchangedComparesTheWholeRow", testRestoreIfUnchangedComparesTheWholeRow},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.run(t, setup(t)) })
	}
}

func newChecks(monitorID string, n int, from time.Time) []*domain.MonitorCheck {
	checks := make([]*domain.MonitorCheck, n)
	for i := range checks {
		checks[i] = &domain.MonitorCheck{
			MonitorID: monitorID,
			Status:    domain.StatusUp,
			LatencyMS: i,
			CheckedAt: from.Add(time.Duration(i) * time.Second),
		}
	}
	return checks
}

func countChecks(t *testing.T, s store.Store, monitorID string) int64 {
	t.Helper()
	n, err := s.Checks().CountByMonitor(context.Background(), monitorID, store.CheckFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func testCreateBatchIsIdempotent(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	mon := f.NewMonitor(t, f.NewOrg(t).ID)
	from := time.Now().UTC().Add(-time.Hour)
	checks := newChecks(mon.ID, 4, from)

	if err := s.Checks().CreateBatch(ctx, checks[:3]); err != nil {
		t.Fatal(err)
	}
	if err := s.Checks().CreateBatch(ctx, newChecks(mon.ID, 4, from)); err != nil {
		t.Fatal(err)
	}
	if got := countChecks(t, s, mon.ID); got != 4 {
		t.Fatalf("got %d rows, want 4", got)
	}
	if checks[0].ID != "" {
		t.Fatalf("CreateBatch set the caller's check ID to %q", checks[0].ID)
	}
	stored, err := s.Checks().ListByMonitor(ctx, mon.ID, store.CheckFilter{ListParams: store.ListParams{Limit: 10}})
	if err != nil {
		t.Fatal(err)
	}
	oldest := stored[len(stored)-1]
	if want := domain.CheckID(mon.ID, from); oldest.ID != want {
		t.Fatalf("stored id %q, want %q", oldest.ID, want)
	}
}

func testCreateBatchChunksOver500(t *testing.T, f Fixture) {
	s := f.Store
	mon := f.NewMonitor(t, f.NewOrg(t).ID)
	if err := s.Checks().CreateBatch(context.Background(), newChecks(mon.ID, 1200, time.Now().UTC().Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	if got := countChecks(t, s, mon.ID); got != 1200 {
		t.Fatalf("got %d rows, want 1200", got)
	}
}

func statusFor(monitorID, orgID string, status domain.CheckStatus, checkedAt time.Time) *domain.MonitorStatus {
	return &domain.MonitorStatus{
		MonitorID:     monitorID,
		OrgID:         orgID,
		Status:        status,
		LastCheckedAt: checkedAt,
		StatusSince:   checkedAt,
		Recent:        "u",
		UpdatedAt:     checkedAt,
	}
}

func testUpsertStatusIgnoresOlderResult(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	mon := f.NewMonitor(t, org.ID)
	now := time.Now().UTC().Truncate(time.Second)

	newer := statusFor(mon.ID, org.ID, domain.StatusDown, now)
	older := statusFor(mon.ID, org.ID, domain.StatusUp, now.Add(-time.Minute))
	if err := s.MonitorStatus().UpsertBatch(ctx, []*domain.MonitorStatus{newer}); err != nil {
		t.Fatal(err)
	}
	if err := s.MonitorStatus().UpsertBatch(ctx, []*domain.MonitorStatus{older}); err != nil {
		t.Fatal(err)
	}
	got, err := s.MonitorStatus().Get(ctx, mon.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.StatusDown || !got.LastCheckedAt.Equal(now) {
		t.Fatalf("older result overwrote newer: %+v", got)
	}

	latest := statusFor(mon.ID, org.ID, domain.StatusUp, now.Add(time.Minute))
	if err := s.MonitorStatus().UpsertBatch(ctx, []*domain.MonitorStatus{latest}); err != nil {
		t.Fatal(err)
	}
	got, err = s.MonitorStatus().Get(ctx, mon.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.StatusUp {
		t.Fatalf("newer result not applied: %+v", got)
	}
}

func testGetMissingStatusIsNotFound(t *testing.T, f Fixture) {
	s := f.Store
	_, err := s.MonitorStatus().Get(context.Background(), "missing")
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
}

func testCountByStatusGroupsStatuses(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	now := time.Now().UTC().Truncate(time.Second)
	wanted := map[domain.CheckStatus]int{domain.StatusUp: 3, domain.StatusDown: 2, domain.StatusDegraded: 1}

	var batch []*domain.MonitorStatus
	var ids []string
	for status, n := range wanted {
		for range n {
			mon := f.NewMonitor(t, org.ID)
			ids = append(ids, mon.ID)
			batch = append(batch, statusFor(mon.ID, org.ID, status, now))
		}
	}
	if err := s.MonitorStatus().UpsertBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}
	got, err := s.MonitorStatus().CountByStatus(ctx, org.ID)
	if err != nil {
		t.Fatal(err)
	}
	for status, n := range wanted {
		if got[status] != n {
			t.Fatalf("%s: got %d, want %d (%v)", status, got[status], n, got)
		}
	}
	byMonitor, err := s.MonitorStatus().GetByMonitors(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(byMonitor) != len(ids) {
		t.Fatalf("got %d statuses, want %d", len(byMonitor), len(ids))
	}
}

func testMonitorStatusDeletedWithMonitor(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	mon := f.NewMonitor(t, org.ID)
	if err := s.MonitorStatus().UpsertBatch(ctx, []*domain.MonitorStatus{statusFor(mon.ID, org.ID, domain.StatusUp, time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	if err := s.Monitors().Delete(ctx, mon.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MonitorStatus().Get(ctx, mon.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
}

func testTouchPingCreatesOrUpdates(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	mon := f.NewMonitor(t, org.ID)
	first := time.Now().UTC().Truncate(time.Second)

	if err := s.MonitorStatus().TouchPing(ctx, mon.ID, org.ID, first); err != nil {
		t.Fatal(err)
	}
	got, err := s.MonitorStatus().Get(ctx, mon.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastPingAt == nil || !got.LastPingAt.Equal(first) {
		t.Fatalf("ping not recorded: %+v", got)
	}

	second := first.Add(time.Minute)
	if err := s.MonitorStatus().TouchPing(ctx, mon.ID, org.ID, second); err != nil {
		t.Fatal(err)
	}
	got, err = s.MonitorStatus().Get(ctx, mon.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.LastPingAt.Equal(second) {
		t.Fatalf("ping not updated: %+v", got)
	}
}

func testJobStateRoundTrip(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	name := uuid.NewString()
	if _, err := s.JobState().Get(ctx, name); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
	for _, value := range []string{"one", "two"} {
		if err := s.JobState().Set(ctx, name, value); err != nil {
			t.Fatal(err)
		}
		got, err := s.JobState().Get(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if got != value {
			t.Fatalf("got %q, want %q", got, value)
		}
	}
}

func testUpsertStatusAppliesNewerResultWithinSameSecond(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	mon := f.NewMonitor(t, org.ID)
	base := time.Now().UTC().Truncate(time.Second)

	first := statusFor(mon.ID, org.ID, domain.StatusUp, base.Add(100*time.Millisecond))
	second := statusFor(mon.ID, org.ID, domain.StatusDown, base.Add(300*time.Millisecond))
	stale := statusFor(mon.ID, org.ID, domain.StatusUp, base.Add(200*time.Millisecond))
	for _, st := range []*domain.MonitorStatus{first, second, stale} {
		if err := s.MonitorStatus().UpsertBatch(ctx, []*domain.MonitorStatus{st}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.MonitorStatus().Get(ctx, mon.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.StatusDown || !got.LastCheckedAt.Equal(second.LastCheckedAt) {
		t.Fatalf("got %+v, want the result at +300ms", got)
	}
}

func testTouchPingOrdersPingsWithinSameSecond(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	mon := f.NewMonitor(t, org.ID)
	base := time.Now().UTC().Truncate(time.Second)

	for _, offset := range []time.Duration{100, 300, 200} {
		if err := s.MonitorStatus().TouchPing(ctx, mon.ID, org.ID, base.Add(offset*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.MonitorStatus().Get(ctx, mon.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := base.Add(300 * time.Millisecond); !got.LastPingAt.Equal(want) {
		t.Fatalf("last ping %v, want %v", got.LastPingAt, want)
	}
}

func testMonitorDeleteRemovesChecks(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	mon := f.NewMonitor(t, f.NewOrg(t).ID)
	if err := s.Checks().CreateBatch(ctx, newChecks(mon.ID, 3, time.Now().UTC().Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := s.Monitors().Delete(ctx, mon.ID); err != nil {
		t.Fatal(err)
	}
	if got := countChecks(t, s, mon.ID); got != 0 {
		t.Fatalf("got %d orphaned checks", got)
	}
}

func testOrgDeleteRemovesChecks(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	mon := f.NewMonitor(t, org.ID)
	if err := s.Checks().CreateBatch(ctx, newChecks(mon.ID, 3, time.Now().UTC().Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := s.Orgs().Delete(ctx, org.ID); err != nil {
		t.Fatal(err)
	}
	if got := countChecks(t, s, mon.ID); got != 0 {
		t.Fatalf("got %d orphaned checks", got)
	}
}

func testUpsertBatchKeepsNewerLastPing(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	mon := f.NewMonitor(t, org.ID)
	base := time.Now().UTC().Truncate(time.Second)

	fresh := base.Add(-10 * time.Second)
	if err := s.MonitorStatus().TouchPing(ctx, mon.ID, org.ID, fresh); err != nil {
		t.Fatal(err)
	}
	stalePing := base.Add(-time.Hour)
	fromStaleCache := statusFor(mon.ID, org.ID, domain.StatusUp, base)
	fromStaleCache.LastPingAt = &stalePing
	if err := s.MonitorStatus().UpsertBatch(ctx, []*domain.MonitorStatus{fromStaleCache}); err != nil {
		t.Fatal(err)
	}
	got, err := s.MonitorStatus().Get(ctx, mon.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastPingAt == nil || !got.LastPingAt.Equal(fresh) {
		t.Fatalf("last ping %v, want %v kept over the stale %v", got.LastPingAt, fresh, stalePing)
	}
	if !got.LastCheckedAt.Equal(base) {
		t.Fatalf("last checked %v, want %v", got.LastCheckedAt, base)
	}

	newer := base.Add(time.Second)
	advance := statusFor(mon.ID, org.ID, domain.StatusUp, base.Add(2*time.Second))
	advance.LastPingAt = &newer
	if err := s.MonitorStatus().UpsertBatch(ctx, []*domain.MonitorStatus{advance}); err != nil {
		t.Fatal(err)
	}
	got, err = s.MonitorStatus().Get(ctx, mon.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastPingAt == nil || !got.LastPingAt.Equal(newer) {
		t.Fatalf("last ping %v, want the newer %v", got.LastPingAt, newer)
	}
}

func testUpsertAllowingSameTimeRestatesStatus(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	mon := f.NewMonitor(t, org.ID)
	now := time.Now().UTC().Truncate(time.Millisecond)

	first := statusFor(mon.ID, org.ID, domain.StatusUp, now)
	if err := s.MonitorStatus().UpsertBatch(ctx, []*domain.MonitorStatus{first}); err != nil {
		t.Fatal(err)
	}
	sameTime := statusFor(mon.ID, org.ID, domain.StatusDegraded, now)
	if err := s.MonitorStatus().UpsertBatch(ctx, []*domain.MonitorStatus{sameTime}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.MonitorStatus().Get(ctx, mon.ID); err != nil || got.Status != domain.StatusUp {
		t.Fatalf("strict upsert restated at the same time: %+v %v", got, err)
	}
	if err := s.MonitorStatus().UpsertBatchAllowingSameTime(ctx, []*domain.MonitorStatus{sameTime}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.MonitorStatus().Get(ctx, mon.ID); err != nil || got.Status != domain.StatusDegraded {
		t.Fatalf("same-time restate not applied: %+v %v", got, err)
	}
	older := statusFor(mon.ID, org.ID, domain.StatusDown, now.Add(-time.Second))
	if err := s.MonitorStatus().UpsertBatchAllowingSameTime(ctx, []*domain.MonitorStatus{older}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.MonitorStatus().Get(ctx, mon.ID); err != nil || got.Status != domain.StatusDegraded || !got.LastCheckedAt.Equal(now) {
		t.Fatalf("older result overwrote a restated one: %+v %v", got, err)
	}
}

func testJobStateListPrefixAndDelete(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	prefix := "t_" + uuid.NewString()[:8] + ":"
	for _, name := range []string{prefix + "a", prefix + "b", "tX" + prefix[2:] + "c"} {
		if err := s.JobState().Set(ctx, name, name); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.JobState().(store.JobStateLister).ListPrefix(ctx, prefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[prefix+"a"] != prefix+"a" || got[prefix+"b"] != prefix+"b" {
		t.Fatalf("ListPrefix = %v, want the two names under the prefix only", got)
	}
	if err := s.JobState().(store.JobStateLister).Delete(ctx, prefix+"a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.JobState().Get(ctx, prefix+"a"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted job state still readable: %v", err)
	}
}

func testStatusSinceBatchOnePageQuery(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	org := f.NewOrg(t)
	flapped := f.NewMonitor(t, org.ID)
	steady := f.NewMonitor(t, org.ID)
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	add := func(id string, status domain.CheckStatus, at time.Time) {
		t.Helper()
		if err := s.Checks().Create(ctx, &domain.MonitorCheck{ID: uuid.NewString(), MonitorID: id, Status: status, CheckedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	add(flapped.ID, domain.StatusDown, base)
	add(flapped.ID, domain.StatusUp, base.Add(time.Minute))
	add(flapped.ID, domain.StatusDown, base.Add(2*time.Minute))
	add(flapped.ID, domain.StatusDown, base.Add(3*time.Minute))
	add(steady.ID, domain.StatusUp, base.Add(time.Minute))
	add(steady.ID, domain.StatusUp, base.Add(5*time.Minute))
	threeWay := f.NewMonitor(t, org.ID)
	add(threeWay.ID, domain.StatusDegraded, base)
	add(threeWay.ID, domain.StatusDown, base.Add(time.Minute))
	add(threeWay.ID, domain.StatusDegraded, base.Add(2*time.Minute))
	add(threeWay.ID, domain.StatusUp, base.Add(3*time.Minute))
	add(threeWay.ID, domain.StatusUp, base.Add(4*time.Minute))
	unknown := f.NewMonitor(t, org.ID)
	add(unknown.ID, domain.StatusUp, base)
	add(unknown.ID, domain.StatusDown, base.Add(time.Minute))

	batcher, ok := s.Checks().(store.StatusSinceBatcher)
	if !ok {
		t.Fatal("check store has no batched status since")
	}
	got, err := batcher.StatusSinceBatch(ctx, map[string]domain.CheckStatus{
		flapped.ID:  domain.StatusDown,
		steady.ID:   domain.StatusUp,
		threeWay.ID: domain.StatusUp,
		unknown.ID:  store.UnknownMonitorStatus,
	}, base.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !got[flapped.ID].Equal(base.Add(2*time.Minute)) || !got[steady.ID].Equal(base.Add(time.Minute)) {
		t.Fatalf("status since %v, want flapped from the second down and steady from its first check", got)
	}
	if !got[threeWay.ID].Equal(base.Add(3 * time.Minute)) {
		t.Fatalf("three status run since %v, want the first up after the last degraded", got[threeWay.ID])
	}
	if _, ok := got[unknown.ID]; ok {
		t.Fatalf("unknown status got a since %v, want none because every check differs from it", got[unknown.ID])
	}
}
