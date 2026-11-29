package ticking

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type dueLog struct {
	mu   sync.Mutex
	dues map[string][]time.Time
}

func (l *dueLog) Dispatch(_ context.Context, e *Entry, due time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dues[e.Monitor.ID] = append(l.dues[e.Monitor.ID], due)
	return true
}

func (l *dueLog) last(id string) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	dues := l.dues[id]
	return dues[len(dues)-1]
}

func (l *dueLog) lastChecked(_ context.Context, ids []string) (map[string]time.Time, error) {
	out := make(map[string]time.Time, len(ids))
	for _, id := range ids {
		out[id] = l.last(id)
	}
	return out, nil
}

func (l *dueLog) after(id string, at time.Time) []time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []time.Time
	for _, due := range l.dues[id] {
		if due.After(at) {
			out = append(out, due)
		}
	}
	return out
}

func TestIntervalChangeKeepsTheShorterIntervalAfterTheLastRun(t *testing.T) {
	for _, change := range []struct{ from, to int }{{60, 45}, {60, 120}, {30, 10}} {
		t.Run(fmt.Sprintf("%ds to %ds", change.from, change.to), func(t *testing.T) {
			clock := &fakeClock{now: epochStart}
			log := &dueLog{dues: map[string][]time.Time{}}
			s := NewScheduler(SchedulerConfig{Dispatch: log, Clock: clock.Now, LastChecked: log.lastChecked})
			ids := make([]string, 200)
			for i := range ids {
				ids[i] = fmt.Sprintf("monitor-%d", i)
				s.Upsert(monitorWithInterval(ids[i], change.from))
			}
			ctx := context.Background()
			changedAt := epochStart.Add(time.Duration(change.from) * time.Second)
			stepThrough(ctx, s, clock, epochStart, changedAt, 100*time.Millisecond)

			lastRun := make(map[string]time.Time, len(ids))
			for _, id := range ids {
				lastRun[id] = log.last(id)
				s.Upsert(monitorWithInterval(id, change.to))
			}
			gap := time.Duration(min(change.from, change.to)) * time.Second
			resyncAt := changedAt.Add(time.Duration(change.to) * time.Second / 2)
			stepThrough(ctx, s, clock, changedAt, resyncAt, 100*time.Millisecond)
			for _, id := range ids {
				s.Upsert(monitorWithInterval(id, change.to))
			}
			end := changedAt.Add(3 * time.Duration(max(change.from, change.to)) * time.Second)
			stepThrough(ctx, s, clock, resyncAt, end, 100*time.Millisecond)

			for _, id := range ids {
				next := log.after(id, lastRun[id])
				if len(next) == 0 {
					t.Fatalf("%s never ran after the interval change", id)
				}
				newInterval := time.Duration(change.to) * time.Second
				longest := changedAt.Sub(lastRun[id]) + newInterval
				got := next[0].Sub(lastRun[id])
				if got < gap || got > longest || got%newInterval != 0 {
					t.Fatalf("%s ran %s after its last run, want a whole number of new %s intervals between %s and %s", id, got, newInterval, gap, longest)
				}
				for i := 1; i < len(next); i++ {
					if got := next[i].Sub(next[i-1]); got != time.Duration(change.to)*time.Second {
						t.Fatalf("%s ran %s apart after settling, want the new %ds interval", id, got, change.to)
					}
				}
			}
		})
	}
}

func TestPushAndPollAgreeOnTheRunAfterAnIntervalChange(t *testing.T) {
	db, orgID := setupStore(t)
	ctx := context.Background()
	m := storedMonitor(t, db, orgID, epochStart.Add(-time.Hour))
	lastChecked := epochStart.Add(-17 * time.Second)
	stored := func(context.Context, []string) (map[string]time.Time, error) {
		return map[string]time.Time{m.ID: lastChecked}, nil
	}
	pushed, pushClock, _ := newTestScheduler(t, db, nil)
	pushed.cfg.LastChecked = stored
	polled, pollClock, _ := newTestScheduler(t, db, nil)
	polled.cfg.LastChecked = stored
	for _, s := range []*Scheduler{pushed, polled} {
		if err := s.fullResync(ctx); err != nil {
			t.Fatal(err)
		}
	}

	pushClock.Set(epochStart.Add(5 * time.Second))
	m.IntervalSeconds = 45
	saveMonitor(t, db, m, pushClock.Now())
	changed := *m
	pushed.Upsert(&changed)

	if got, want := pushed.slots[m.ID].due, lastChecked.Add(45*time.Second); !got.Equal(want) {
		t.Fatalf("pushed change runs next at %v, want %v (last check plus the new interval)", got, want)
	}

	pollAt := epochStart.Add(40 * time.Second)
	stepThrough(ctx, pushed, pushClock, pushClock.Now(), pollAt, 100*time.Millisecond)
	pollClock.Set(pollAt)
	if err := polled.poll(ctx); err != nil {
		t.Fatal(err)
	}
	pushedNext, polledNext := pushed.slots[m.ID].due, polled.slots[m.ID].due
	if !pushedNext.Equal(polledNext) {
		t.Fatalf("after the change the pushed replica runs next at %v and the polled one at %v, want the same run", pushedNext, polledNext)
	}
	if want := lastChecked.Add(90 * time.Second); !polledNext.Equal(want) {
		t.Fatalf("next run %v, want %v on the cadence of the stored last check", polledNext, want)
	}
}

func TestIntervalChangeWithoutALastCheckUsesTheHashPhase(t *testing.T) {
	s, clock, _ := newTestScheduler(t, nil, nil)
	s.cfg.LastChecked = func(context.Context, []string) (map[string]time.Time, error) { return nil, nil }
	s.Upsert(monitorWithInterval("fresh", 60))
	clock.Set(epochStart.Add(10 * time.Second))
	changed := monitorWithInterval("fresh", 45)
	s.Upsert(changed)
	if want := NextDue(NewEntry(changed, nil), clock.Now()); !s.slots["fresh"].due.Equal(want) {
		t.Fatalf("next run %v, want the hash phase slot %v", s.slots["fresh"].due, want)
	}
}

func TestIntervalChangeAnchorsOnTheLaterOfStoredAndOwnRuns(t *testing.T) {
	clock := &fakeClock{now: epochStart}
	log := &dueLog{dues: map[string][]time.Time{}}
	var stored time.Time
	s := NewScheduler(SchedulerConfig{Dispatch: log, Clock: clock.Now, LastChecked: func(context.Context, []string) (map[string]time.Time, error) {
		return map[string]time.Time{"stale": stored}, nil
	}})
	ctx := context.Background()
	s.Upsert(monitorWithInterval("stale", 60))
	stepThrough(ctx, s, clock, epochStart, epochStart.Add(61*time.Second), 100*time.Millisecond)
	ran := log.last("stale")
	stored = ran.Add(-60 * time.Second)

	changedAt := ran.Add(5 * time.Second)
	clock.Set(changedAt)
	s.Upsert(monitorWithInterval("stale", 35))
	stepThrough(ctx, s, clock, changedAt, changedAt.Add(200*time.Second), 100*time.Millisecond)

	runs := append([]time.Time{ran}, log.after("stale", ran)...)
	if len(runs) < 3 {
		t.Fatalf("runs %v, want several after the change", runs)
	}
	for i := 1; i < len(runs); i++ {
		if gap := runs[i].Sub(runs[i-1]); gap < 35*time.Second {
			t.Fatalf("runs %v %v apart, want no gap shorter than min(60s, 35s) although the stored last check lagged one run", runs[i-1], gap)
		}
	}
	if got := runs[1].Sub(ran); got != 35*time.Second {
		t.Fatalf("first run after the change came %v after this replica's run, want 35s", got)
	}
}
