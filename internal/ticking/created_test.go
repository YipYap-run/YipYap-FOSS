package ticking

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type dueRecorder struct {
	mu   sync.Mutex
	dues []time.Time
}

func (d *dueRecorder) Dispatch(_ context.Context, _ *Entry, due time.Time) bool {
	d.mu.Lock()
	d.dues = append(d.dues, due)
	d.mu.Unlock()
	return true
}

func (d *dueRecorder) snapshot() []time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]time.Time(nil), d.dues...)
}

func createdAt() time.Time {
	return epochStart.Add(1234 * time.Millisecond)
}

func monitorIDWhere(t *testing.T, interval int, want func(created, next time.Time) bool) string {
	t.Helper()
	for i := range 10000 {
		id := fmt.Sprintf("created-%d", i)
		e := NewEntry(monitorWithInterval(id, interval), nil)
		created := createdAt()
		if next := NextDue(e, created); !next.Equal(created) && want(created, next) {
			return id
		}
	}
	t.Fatal("no monitor id fits")
	return ""
}

func runCreated(t *testing.T, id string, interval int, until time.Duration) []time.Time {
	t.Helper()
	clock := &fakeClock{now: createdAt()}
	d := &dueRecorder{}
	s := NewScheduler(SchedulerConfig{Dispatch: d, Clock: clock.Now})
	s.UpsertCreated(monitorWithInterval(id, interval))
	stepThrough(context.Background(), s, clock, createdAt(), createdAt().Add(until), 50*time.Millisecond)
	return d.snapshot()
}

func TestCreatedMonitorDispatchesImmediately(t *testing.T) {
	const interval = 10
	id := monitorIDWhere(t, interval, func(created, next time.Time) bool {
		return intervalBucket(created, interval*time.Second) != intervalBucket(next, interval*time.Second)
	})
	e := NewEntry(monitorWithInterval(id, interval), nil)
	next := NextDue(e, createdAt())

	dues := runCreated(t, id, interval, 25*time.Second)
	if len(dues) < 2 || !dues[0].Equal(createdAt()) {
		t.Fatalf("dues %v, want the first at creation %v", dues, createdAt())
	}
	if !dues[1].Equal(next) {
		t.Fatalf("second due %v, want the phase-aligned %v", dues[1], next)
	}
	for i := 2; i < len(dues); i++ {
		if got := dues[i].Sub(dues[i-1]); got != interval*time.Second {
			t.Fatalf("due %d is %v after the previous, want %ds", i, got, interval)
		}
	}
}

func TestCreatedMonitorSkipsPhaseDueInSameSlot(t *testing.T) {
	const interval = 10
	id := monitorIDWhere(t, interval, func(created, next time.Time) bool {
		return intervalBucket(created, interval*time.Second) == intervalBucket(next, interval*time.Second)
	})
	e := NewEntry(monitorWithInterval(id, interval), nil)
	next := NextDue(e, createdAt())

	dues := runCreated(t, id, interval, 25*time.Second)
	if len(dues) < 2 || !dues[0].Equal(createdAt()) {
		t.Fatalf("dues %v, want the first at creation", dues)
	}
	if want := next.Add(interval * time.Second); !dues[1].Equal(want) {
		t.Fatalf("second due %v, want %v (the %v due shares the creation slot)", dues[1], want, next)
	}
}

func TestResyncLoadDoesNotDispatchImmediately(t *testing.T) {
	db, orgID := setupStore(t)
	ctx := context.Background()
	loaded := storedMonitor(t, db, orgID, epochStart)
	loaded.IntervalSeconds = 3600
	saveMonitor(t, db, loaded, epochStart)

	clock := &fakeClock{now: createdAt()}
	d := &dueRecorder{}
	s := NewScheduler(SchedulerConfig{DB: db, Dispatch: d, Clock: clock.Now})
	if err := s.fullResync(ctx); err != nil {
		t.Fatal(err)
	}
	updated := *loaded
	updated.Name = "renamed"
	s.Upsert(&updated)
	s.dispatchDue(ctx, createdAt())
	if dues := d.snapshot(); len(dues) != 0 {
		t.Fatalf("resync or update dispatched at load: %v", dues)
	}
}

func TestCreatedMonitorNotOwnedIsNotDispatched(t *testing.T) {
	clock := &fakeClock{now: createdAt()}
	d := &dueRecorder{}
	s := NewScheduler(SchedulerConfig{Dispatch: d, Clock: clock.Now, Owns: func(string) bool { return false }})
	s.UpsertCreated(monitorWithInterval("elsewhere", 10))
	s.dispatchDue(context.Background(), createdAt())
	if dues := d.snapshot(); len(dues) != 0 {
		t.Fatalf("unowned created monitor dispatched: %v", dues)
	}
}

func TestCreatedAfterResyncLoadStillDispatchesOnce(t *testing.T) {
	clock := &fakeClock{now: createdAt()}
	d := &dueRecorder{}
	s := NewScheduler(SchedulerConfig{Dispatch: d, Clock: clock.Now})
	m := monitorWithInterval("raced", 3600)
	s.Upsert(m)
	s.UpsertCreated(m)
	s.UpsertCreated(m)
	s.dispatchDue(context.Background(), createdAt())
	s.dispatchDue(context.Background(), createdAt().Add(time.Second))
	if dues := d.snapshot(); len(dues) != 1 || !dues[0].Equal(createdAt()) {
		t.Fatalf("dues %v, want one at creation", dues)
	}
	s.UpsertCreated(m)
	s.dispatchDue(context.Background(), createdAt().Add(2*time.Second))
	if dues := d.snapshot(); len(dues) != 1 {
		t.Fatalf("created replayed after the first dispatch: %v", dues)
	}
}
