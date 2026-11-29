package checkpersist

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
)

func TestSeedStatusesFromCheckHistory(t *testing.T) {
	ctx := context.Background()
	st := openSQLite(t)
	now := time.Now().UTC().Truncate(time.Second)
	org := &domain.Org{ID: "org-1", Name: "Org", Slug: "org-1", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}
	if err := st.Orgs().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	seedMonitor(t, st, org.ID, "long-down")
	seedMonitor(t, st, org.ID, "flappy")
	seedMonitor(t, st, org.ID, "never")
	add := func(id string, status domain.CheckStatus, at time.Time) {
		t.Helper()
		if err := st.Checks().Create(ctx, &domain.MonitorCheck{ID: uuid.NewString(), MonitorID: id, Status: status, LatencyMS: 12, Error: "e-" + string(status), CheckedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	start := now.Add(-2 * time.Hour)
	add("long-down", domain.StatusUp, start)
	for i := 1; i <= 25; i++ {
		add("long-down", domain.StatusDown, start.Add(time.Duration(i)*time.Minute))
	}
	add("flappy", domain.StatusDown, start)
	add("flappy", domain.StatusUp, start.Add(time.Minute))
	add("flappy", domain.StatusUp, start.Add(2*time.Minute))

	if err := SeedStatuses(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	down, err := st.MonitorStatus().Get(ctx, "long-down")
	if err != nil {
		t.Fatal(err)
	}
	if down.Status != domain.StatusDown || !down.StatusSince.Equal(start.Add(time.Minute)) || !down.LastCheckedAt.Equal(start.Add(25*time.Minute)) {
		t.Fatalf("long-down seeded %+v, want down since the first down check beyond the last 20", down)
	}
	if len(down.Recent) != 20 || down.Recent != "dddddddddddddddddddd" || down.Error != "e-down" || down.OrgID != org.ID {
		t.Fatalf("long-down recent %q error %q org %q", down.Recent, down.Error, down.OrgID)
	}
	flappy, err := st.MonitorStatus().Get(ctx, "flappy")
	if err != nil {
		t.Fatal(err)
	}
	if flappy.Status != domain.StatusUp || !flappy.StatusSince.Equal(start.Add(time.Minute)) || flappy.Recent != "uud" {
		t.Fatalf("flappy seeded %+v, want up since the first up with recent uud", flappy)
	}
	if _, err := st.MonitorStatus().Get(ctx, "never"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("monitor without checks seeded: %v", err)
	}
	if v, err := st.JobState().Get(ctx, StatusSeededKey); err != nil || v == "" {
		t.Fatalf("seed marker %q %v", v, err)
	}
}

func TestSeedStatusesRunsOnceAndKeepsNewerStatus(t *testing.T) {
	ctx := context.Background()
	st := openSQLite(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.Orgs().Create(ctx, &domain.Org{ID: "org-1", Name: "Org", Slug: "org-1", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	seedMonitor(t, st, "org-1", "m1")
	if err := st.Checks().Create(ctx, &domain.MonitorCheck{ID: uuid.NewString(), MonitorID: "m1", Status: domain.StatusDown, CheckedAt: now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	live := &domain.MonitorStatus{MonitorID: "m1", OrgID: "org-1", Status: domain.StatusUp, LastCheckedAt: now, StatusSince: now, Recent: "u", UpdatedAt: now}
	if err := st.MonitorStatus().UpsertBatch(ctx, []*domain.MonitorStatus{live}); err != nil {
		t.Fatal(err)
	}
	if err := SeedStatuses(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.MonitorStatus().Get(ctx, "m1"); got.Status != domain.StatusUp {
		t.Fatalf("seed overwrote a newer status: %+v", got)
	}

	seedMonitor(t, st, "org-1", "m2")
	if err := st.Checks().Create(ctx, &domain.MonitorCheck{ID: uuid.NewString(), MonitorID: "m2", Status: domain.StatusDown, CheckedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := SeedStatuses(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MonitorStatus().Get(ctx, "m2"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second seed ran again: %v", err)
	}
}

func TestSeedStatusesIncludesPausedMonitors(t *testing.T) {
	ctx := context.Background()
	st := openSQLite(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.Orgs().Create(ctx, &domain.Org{ID: "org-1", Name: "Org", Slug: "org-1", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	seedMonitor(t, st, "org-1", "paused")
	m, _ := st.Monitors().GetByID(ctx, "paused")
	m.Enabled = false
	if err := st.Monitors().Update(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := st.Checks().Create(ctx, &domain.MonitorCheck{ID: uuid.NewString(), MonitorID: "paused", Status: domain.StatusDown, CheckedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := SeedStatuses(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := st.MonitorStatus().Get(ctx, "paused"); err != nil || got.Status != domain.StatusDown {
		t.Fatalf("paused monitor status %+v %v, want seeded down", got, err)
	}
}

func TestSeedStatusesResumesFromItsCursor(t *testing.T) {
	ctx := context.Background()
	st := openSQLite(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.Orgs().Create(ctx, &domain.Org{ID: "org-1", Name: "Org", Slug: "org-1", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		seedMonitor(t, st, "org-1", id)
		if err := st.Checks().Create(ctx, &domain.MonitorCheck{ID: uuid.NewString(), MonitorID: id, Status: domain.StatusDown, CheckedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := st.Monitors().GetByID(ctx, "a")
	b, _ := st.Monitors().GetByID(ctx, "b")
	first := a
	if b.UpdatedAt.Before(a.UpdatedAt) || (b.UpdatedAt.Equal(a.UpdatedAt) && b.ID < a.ID) {
		first = b
	}
	cursor, _ := json.Marshal(seedCursor{UpdatedAt: first.UpdatedAt, ID: first.ID})
	if err := st.JobState().Set(ctx, StatusSeedCursorKey, string(cursor)); err != nil {
		t.Fatal(err)
	}
	if err := SeedStatuses(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MonitorStatus().Get(ctx, first.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("monitor before the saved cursor was seeded again: %v", err)
	}
	other := "a"
	if first.ID == "a" {
		other = "b"
	}
	if _, err := st.MonitorStatus().Get(ctx, other); err != nil {
		t.Fatalf("monitor after the cursor not seeded: %v", err)
	}
}

type scriptedLock struct {
	held     bool
	acquires int
}

func (l *scriptedLock) TryAcquire(context.Context) (bool, error) {
	l.acquires++
	return l.held, nil
}
func (l *scriptedLock) Renew(context.Context) error { return nil }
func (l *scriptedLock) Release(context.Context)     {}

func TestWaitForSeededStatusesWaitsForTheHolder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st := openSQLite(t)
	lock := &scriptedLock{}
	go func() {
		time.Sleep(1500 * time.Millisecond)
		_ = st.JobState().Set(context.Background(), StatusSeededKey, "done")
	}()
	if err := WaitForSeededStatuses(ctx, st, lock); err != nil {
		t.Fatalf("waiting replica: %v", err)
	}
	if lock.acquires < 1 {
		t.Fatal("waiting replica never asked for the seed lease")
	}
	if _, err := st.MonitorStatus().Get(context.Background(), "anything"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("replica without the lease seeded")
	}
}

type flakyMarkerState struct {
	store.JobStateStore
	failures int
}

func (s *flakyMarkerState) Set(ctx context.Context, name, value string) error {
	if name == StatusSeededKey && s.failures > 0 {
		s.failures--
		return errors.New("database unavailable")
	}
	return s.JobStateStore.Set(ctx, name, value)
}

type flakyMarkerStore struct {
	*sqlite.SQLiteStore
	state *flakyMarkerState
}

func (s flakyMarkerStore) JobState() store.JobStateStore { return s.state }

func (s flakyMarkerStore) Tx(ctx context.Context, fn func(store.Store) error) error {
	return s.SQLiteStore.Tx(ctx, func(tx store.Store) error {
		inner := tx.(*sqlite.SQLiteStore)
		s.state.JobStateStore = inner.JobState()
		defer func() { s.state.JobStateStore = s.SQLiteStore.JobState() }()
		return fn(flakyMarkerStore{SQLiteStore: inner, state: s.state})
	})
}

type failingCursorClear struct {
	store.JobStateStore
}

func (s failingCursorClear) ListPrefix(ctx context.Context, prefix string) (map[string]string, error) {
	return s.JobStateStore.(store.JobStateLister).ListPrefix(ctx, prefix)
}

func (failingCursorClear) Delete(context.Context, string) error {
	return errors.New("database unavailable")
}

type failingCursorClearStore struct {
	*sqlite.SQLiteStore
}

func (s failingCursorClearStore) JobState() store.JobStateStore {
	return failingCursorClear{JobStateStore: s.SQLiteStore.JobState()}
}

func (s failingCursorClearStore) Tx(ctx context.Context, fn func(store.Store) error) error {
	return s.SQLiteStore.Tx(ctx, func(tx store.Store) error {
		return fn(failingCursorClearStore{SQLiteStore: tx.(*sqlite.SQLiteStore)})
	})
}

func TestSeedMarkerIsNotWrittenWhenTheCursorCannotBeCleared(t *testing.T) {
	ctx := context.Background()
	st := openSQLite(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.Orgs().Create(ctx, &domain.Org{ID: "org-1", Name: "Org", Slug: "org-1", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	seedMonitor(t, st, "org-1", "m1")
	if err := st.Checks().Create(ctx, &domain.MonitorCheck{ID: uuid.NewString(), MonitorID: "m1", Status: domain.StatusDown, CheckedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := SeedStatuses(ctx, failingCursorClearStore{SQLiteStore: st}, nil); err == nil {
		t.Fatal("seeding reported success although the cursor was not cleared")
	}
	if _, err := st.JobState().Get(ctx, StatusSeededKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("marker written with the cursor still in place: %v", err)
	}
	if err := SeedStatuses(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.JobState().Get(ctx, StatusSeededKey); err != nil {
		t.Fatalf("marker missing after a clean run: %v", err)
	}
	if _, err := st.JobState().Get(ctx, StatusSeedCursorKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("seed cursor kept after a clean run: %v", err)
	}
}

func TestWaitForSeededStatusesRetriesAFailedSeed(t *testing.T) {
	st := openSQLite(t)
	db := flakyMarkerStore{SQLiteStore: st, state: &flakyMarkerState{JobStateStore: st.JobState(), failures: 1}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := WaitForSeededStatuses(ctx, db, nil); err != nil {
		t.Fatalf("seed did not recover from a failed attempt: %v", err)
	}
	if _, err := st.JobState().Get(ctx, StatusSeededKey); err != nil {
		t.Fatalf("marker missing after the retry: %v", err)
	}
}

func TestSeedCompletionClearsTheCursor(t *testing.T) {
	ctx := context.Background()
	st := openSQLite(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.Orgs().Create(ctx, &domain.Org{ID: "org-1", Name: "Org", Slug: "org-1", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	seedMonitor(t, st, "org-1", "m1")
	if err := st.Checks().Create(ctx, &domain.MonitorCheck{ID: uuid.NewString(), MonitorID: "m1", Status: domain.StatusDown, CheckedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := SeedStatuses(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.JobState().Get(ctx, StatusSeedCursorKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("seed cursor kept after completion: %v", err)
	}
}

type txWithoutJobState struct {
	*sqlite.SQLiteStore
}

type bareTxStore struct {
	store.Store
}

func (s txWithoutJobState) Tx(ctx context.Context, fn func(store.Store) error) error {
	return s.SQLiteStore.Tx(ctx, func(tx store.Store) error {
		return fn(bareTxStore{Store: tx})
	})
}

func TestSeedMarkerFailsCleanlyWhenTheTransactionHasNoJobState(t *testing.T) {
	ctx := context.Background()
	st := openSQLite(t)
	err := SeedStatuses(ctx, txWithoutJobState{SQLiteStore: st}, nil)
	if !errors.Is(err, errSeedTxWithoutJobState) {
		t.Fatalf("seed err %v, want errSeedTxWithoutJobState instead of a panic", err)
	}
	if _, err := st.JobState().Get(ctx, StatusSeededKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("marker written: %v", err)
	}
}
