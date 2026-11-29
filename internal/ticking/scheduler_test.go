package ticking

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	c.now = t
	c.mu.Unlock()
}

type countingDispatcher struct {
	mu     sync.Mutex
	counts map[string]int
	accept atomic.Bool
}

func newCountingDispatcher() *countingDispatcher {
	d := &countingDispatcher{counts: map[string]int{}}
	d.accept.Store(true)
	return d
}

func (d *countingDispatcher) Dispatch(_ context.Context, e *Entry, _ time.Time) bool {
	if !d.accept.Load() {
		return false
	}
	d.mu.Lock()
	d.counts[e.Monitor.ID]++
	d.mu.Unlock()
	return true
}

func (d *countingDispatcher) count(id string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.counts[id]
}

func (d *countingDispatcher) total() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.counts {
		n += c
	}
	return n
}

var epochStart = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func newTestScheduler(t *testing.T, db *sqlite.SQLiteStore, owns func(string) bool) (*Scheduler, *fakeClock, *countingDispatcher) {
	t.Helper()
	clock := &fakeClock{now: epochStart}
	d := newCountingDispatcher()
	cfg := SchedulerConfig{Dispatch: d, Owns: owns, Clock: clock.Now}
	if db != nil {
		cfg.DB = db
	}
	return NewScheduler(cfg), clock, d
}

func setupStore(t *testing.T) (*sqlite.SQLiteStore, string) {
	t.Helper()
	s, err := sqlite.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	org := &domain.Org{ID: uuid.NewString(), Name: "Org", Slug: "org-" + uuid.NewString()[:8], Plan: domain.PlanFree, CreatedAt: epochStart, UpdatedAt: epochStart}
	if err := s.Orgs().Create(context.Background(), org); err != nil {
		t.Fatal(err)
	}
	return s, org.ID
}

func storedMonitor(t *testing.T, s *sqlite.SQLiteStore, orgID string, updatedAt time.Time) *domain.Monitor {
	t.Helper()
	m := &domain.Monitor{
		ID:              uuid.NewString(),
		OrgID:           orgID,
		Name:            "m",
		Type:            domain.MonitorHTTP,
		Config:          json.RawMessage(`{"url":"https://example.com"}`),
		IntervalSeconds: 60,
		TimeoutSeconds:  10,
		Enabled:         true,
		CreatedAt:       updatedAt,
		UpdatedAt:       updatedAt,
	}
	if err := s.Monitors().Create(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	return m
}

func saveMonitor(t *testing.T, s *sqlite.SQLiteStore, m *domain.Monitor, updatedAt time.Time) {
	t.Helper()
	m.UpdatedAt = updatedAt
	if err := s.Monitors().Update(context.Background(), m); err != nil {
		t.Fatal(err)
	}
}

func stepThrough(ctx context.Context, s *Scheduler, clock *fakeClock, from, to time.Time, step time.Duration) {
	for now := from; now.Before(to); now = now.Add(step) {
		clock.Set(now)
		s.dispatchDue(ctx, now)
	}
	last := to.Add(-time.Nanosecond)
	clock.Set(last)
	s.dispatchDue(ctx, last)
}

func TestSchedulerDispatchesEachMonitorOncePerInterval(t *testing.T) {
	s, clock, d := newTestScheduler(t, nil, nil)
	ids := make([]string, 1000)
	for i := range ids {
		ids[i] = uuid.NewString()
		s.Upsert(monitorWithInterval(ids[i], 10))
	}
	if s.Len() != 1000 {
		t.Fatalf("Len %d, want 1000", s.Len())
	}
	stepThrough(context.Background(), s, clock, epochStart, epochStart.Add(time.Minute), 100*time.Millisecond)
	for _, id := range ids {
		if got := d.count(id); got != 6 {
			t.Fatalf("monitor %s dispatched %d times in 60s, want 6", id, got)
		}
	}
}

func TestSchedulerUpsertWithNewIntervalReschedules(t *testing.T) {
	s, clock, d := newTestScheduler(t, nil, nil)
	m := monitorWithInterval("changing", 60)
	s.Upsert(m)
	changed := *m
	changed.IntervalSeconds = 10
	s.Upsert(&changed)
	if s.Len() != 1 {
		t.Fatalf("Len %d, want 1", s.Len())
	}
	stepThrough(context.Background(), s, clock, epochStart, epochStart.Add(time.Minute), 100*time.Millisecond)
	if got := d.count("changing"); got != 6 {
		t.Fatalf("dispatched %d times, want 6 at the new 10s interval", got)
	}
}

func TestSchedulerPicksUpChangedMonitorWithinPoll(t *testing.T) {
	db, orgID := setupStore(t)
	ctx := context.Background()
	existing := storedMonitor(t, db, orgID, epochStart.Add(-time.Hour))
	s, clock, _ := newTestScheduler(t, db, nil)
	if err := s.fullResync(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Len() != 1 {
		t.Fatalf("Len %d after initial sync, want 1", s.Len())
	}

	clock.Set(epochStart.Add(30 * time.Second))
	created := storedMonitor(t, db, orgID, clock.Now())
	existing.IntervalSeconds = 10
	saveMonitor(t, db, existing, clock.Now())

	clock.Set(epochStart.Add(60 * time.Second))
	if err := s.poll(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Len() != 2 {
		t.Fatalf("Len %d after poll, want 2", s.Len())
	}
	if e := s.entry(created.ID); e == nil {
		t.Fatal("created monitor not scheduled")
	}
	if e := s.entry(existing.ID); e == nil || e.Interval() != 10*time.Second {
		t.Fatalf("interval change not applied: %+v", e)
	}
}

func TestSchedulerLoadsMatchRulesInBatches(t *testing.T) {
	db, orgID := setupStore(t)
	ctx := context.Background()
	m := storedMonitor(t, db, orgID, epochStart)
	st := &domain.MonitorState{ID: uuid.NewString(), OrgID: orgID, Name: "Teapot", Slug: "teapot", HealthClass: "degraded"}
	if err := db.MonitorStates().Create(ctx, st); err != nil {
		t.Fatal(err)
	}
	code := 418
	if err := db.MonitorMatchRules().ReplaceForMonitor(ctx, m.ID, []*domain.MonitorMatchRule{{ID: uuid.NewString(), MonitorID: m.ID, StatusCode: &code, StateID: st.ID}}); err != nil {
		t.Fatal(err)
	}
	s, _, _ := newTestScheduler(t, db, nil)
	if err := s.fullResync(ctx); err != nil {
		t.Fatal(err)
	}
	e := s.entry(m.ID)
	if e == nil || len(e.MatchRules) != 1 || e.MatchRules[0].HealthClass != "degraded" {
		t.Fatalf("rules not loaded: %+v", e)
	}
	s.Upsert(m)
	if e := s.entry(m.ID); len(e.MatchRules) != 1 {
		t.Fatalf("Upsert dropped rules: %+v", e)
	}
}

func TestSchedulerRemovesDisabled(t *testing.T) {
	db, orgID := setupStore(t)
	ctx := context.Background()
	m := storedMonitor(t, db, orgID, epochStart.Add(-time.Hour))
	s, clock, _ := newTestScheduler(t, db, nil)
	if err := s.fullResync(ctx); err != nil {
		t.Fatal(err)
	}
	m.Enabled = false
	saveMonitor(t, db, m, epochStart.Add(10*time.Second))
	clock.Set(epochStart.Add(time.Minute))
	if err := s.poll(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Len() != 0 {
		t.Fatalf("Len %d, want 0 after disable", s.Len())
	}

	other := monitorWithInterval("evt", 60)
	s.Upsert(other)
	disabled := *other
	disabled.Enabled = false
	s.Upsert(&disabled)
	if s.Len() != 0 {
		t.Fatalf("Upsert of a disabled monitor left %d entries", s.Len())
	}
}

func TestSchedulerCountsSkipsWhenSaturated(t *testing.T) {
	s, clock, d := newTestScheduler(t, nil, nil)
	for i := range 5 {
		s.Upsert(monitorWithInterval(fmt.Sprintf("m%d", i), 10))
	}
	d.accept.Store(false)
	stepThrough(context.Background(), s, clock, epochStart, epochStart.Add(20*time.Second), time.Second)
	if got := s.Skipped(); got != 10 {
		t.Fatalf("Skipped %d, want 10", got)
	}
	d.accept.Store(true)
	stepThrough(context.Background(), s, clock, epochStart.Add(20*time.Second), epochStart.Add(30*time.Second), time.Second)
	if d.total() != 5 {
		t.Fatalf("after saturation clears each monitor runs on its next slot, got %d dispatches", d.total())
	}
}

func TestSchedulerOnlySchedulesOwned(t *testing.T) {
	var ownEven atomic.Bool
	ownEven.Store(true)
	owns := func(id string) bool {
		var n int
		_, _ = fmt.Sscanf(id, "m%d", &n)
		return (n%2 == 0) == ownEven.Load()
	}
	s, clock, d := newTestScheduler(t, nil, owns)
	for i := range 10 {
		s.Upsert(monitorWithInterval(fmt.Sprintf("m%d", i), 10))
	}
	if s.Len() != 5 {
		t.Fatalf("Len %d, want 5 owned", s.Len())
	}
	stepThrough(context.Background(), s, clock, epochStart, epochStart.Add(10*time.Second), 100*time.Millisecond)
	for i := range 10 {
		want := 0
		if i%2 == 0 {
			want = 1
		}
		if got := d.count(fmt.Sprintf("m%d", i)); got != want {
			t.Fatalf("m%d dispatched %d, want %d", i, got, want)
		}
	}

	ownEven.Store(false)
	s.Reassess()
	if s.Len() != 5 || s.entry("m1") == nil || s.entry("m0") != nil {
		t.Fatalf("Reassess did not swap ownership: Len %d", s.Len())
	}
}

func TestFullResyncRemovesDeleted(t *testing.T) {
	db, orgID := setupStore(t)
	ctx := context.Background()
	keep := storedMonitor(t, db, orgID, epochStart)
	gone := storedMonitor(t, db, orgID, epochStart)
	s, _, _ := newTestScheduler(t, db, nil)
	if err := s.fullResync(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Len() != 2 {
		t.Fatalf("Len %d, want 2", s.Len())
	}
	if err := db.Monitors().Delete(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.fullResync(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Len() != 1 || s.entry(keep.ID) == nil {
		t.Fatalf("deleted monitor not dropped, Len %d", s.Len())
	}
}

func TestFullResyncPagesPastOnePage(t *testing.T) {
	db, orgID := setupStore(t)
	ctx := context.Background()
	for range syncPageSize + 7 {
		storedMonitor(t, db, orgID, epochStart)
	}
	s, _, _ := newTestScheduler(t, db, nil)
	if err := s.fullResync(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Len() != syncPageSize+7 {
		t.Fatalf("Len %d, want %d", s.Len(), syncPageSize+7)
	}
}

func TestRunDispatchesAndStops(t *testing.T) {
	db, orgID := setupStore(t)
	m := storedMonitor(t, db, orgID, epochStart)
	m.IntervalSeconds = 1
	saveMonitor(t, db, m, epochStart)
	d := newCountingDispatcher()
	s := NewScheduler(SchedulerConfig{DB: db, Dispatch: d})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for d.count(m.ID) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("Run dispatched %d times in 5s", d.count(m.ID))
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after cancel")
	}
}

func TestFullResyncDefaultIsFiveMinutes(t *testing.T) {
	s := NewScheduler(SchedulerConfig{})
	if s.cfg.FullResyncEvery != 5*time.Minute {
		t.Fatalf("FullResyncEvery default %v, want 5m", s.cfg.FullResyncEvery)
	}
	if s.cfg.PollEvery != time.Minute {
		t.Fatalf("PollEvery default %v, want 60s", s.cfg.PollEvery)
	}
}

type targetBook struct {
	mu      sync.Mutex
	targets map[string][]string
	calls   [][]string
	fail    bool
}

func (b *targetBook) load(_ context.Context, ids []string) (map[string][]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, append([]string(nil), ids...))
	if b.fail {
		return nil, fmt.Errorf("targets unavailable")
	}
	out := make(map[string][]string, len(ids))
	for _, id := range ids {
		out[id] = b.targets[id]
	}
	return out, nil
}

func (b *targetBook) set(id string, targets ...string) {
	b.mu.Lock()
	b.targets[id] = targets
	b.mu.Unlock()
}

func (b *targetBook) setFailing(fail bool) {
	b.mu.Lock()
	b.fail = fail
	b.mu.Unlock()
}

func TestSchedulerCachesTargetsPerEntry(t *testing.T) {
	db, orgID := setupStore(t)
	ctx := context.Background()
	a := storedMonitor(t, db, orgID, epochStart)
	b := storedMonitor(t, db, orgID, epochStart)
	book := &targetBook{targets: map[string][]string{a.ID: {"x", "y"}, b.ID: {"z"}}}
	s := NewScheduler(SchedulerConfig{DB: db, Dispatch: newCountingDispatcher(), Targets: book.load})

	if err := s.fullResync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(book.calls) != 1 || len(book.calls[0]) != 2 {
		t.Fatalf("targets loaded as %v, want one batch of two", book.calls)
	}
	if e := s.entry(a.ID); e == nil || !equalTargets(e.Targets, []string{"x", "y"}) {
		t.Fatalf("entry a targets = %+v", e)
	}

	book.set(a.ID, "w")
	s.Upsert(a)
	if e := s.entry(a.ID); !equalTargets(e.Targets, []string{"w"}) {
		t.Fatalf("Upsert did not refresh targets: %v", e.Targets)
	}

	book.setFailing(true)
	s.Upsert(a)
	if e := s.entry(a.ID); !equalTargets(e.Targets, []string{"w"}) {
		t.Fatalf("failed load dropped cached targets: %v", e.Targets)
	}
}

func equalTargets(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestDispatchSkipsUnownedEntry(t *testing.T) {
	var owned atomic.Bool
	owned.Store(true)
	s, clock, d := newTestScheduler(t, nil, func(string) bool { return owned.Load() })
	s.Upsert(monitorWithInterval("lost", 10))
	ctx := context.Background()

	owned.Store(false)
	stepThrough(ctx, s, clock, epochStart, epochStart.Add(30*time.Second), 100*time.Millisecond)
	if got := d.count("lost"); got != 0 {
		t.Fatalf("dispatched %d times after ownership was lost, want 0", got)
	}
	if s.Skipped() != 0 {
		t.Fatalf("unowned ticks counted as skipped: %d", s.Skipped())
	}

	owned.Store(true)
	stepThrough(ctx, s, clock, epochStart.Add(30*time.Second), epochStart.Add(60*time.Second), 100*time.Millisecond)
	if got := d.count("lost"); got != 3 {
		t.Fatalf("dispatched %d times after ownership came back, want 3", got)
	}
}
