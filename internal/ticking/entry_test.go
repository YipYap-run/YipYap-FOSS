package ticking

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

func monitorWithInterval(id string, seconds int) *domain.Monitor {
	return &domain.Monitor{ID: id, IntervalSeconds: seconds, Enabled: true, Type: domain.MonitorHTTP}
}

func TestNextDueIsStableAcrossRestarts(t *testing.T) {
	m := monitorWithInterval(uuid.NewString(), 60)
	first := NewEntry(m, nil)
	copied := *m
	restarted := NewEntry(&copied, nil)
	if first.Phase != restarted.Phase {
		t.Fatalf("phase changed across restarts: %v vs %v", first.Phase, restarted.Phase)
	}
	if first.Phase < 0 || first.Phase >= time.Minute {
		t.Fatalf("phase %v outside [0, 60s)", first.Phase)
	}

	now := time.Date(2026, 11, 27, 13, 37, 12, 345, time.UTC)
	due := NextDue(first, now)
	if !due.Equal(NextDue(restarted, now.Add(-17*time.Second).Add(17*time.Second))) {
		t.Fatal("restarted entry picked a different slot")
	}
	if due.Before(now) || !due.Before(now.Add(time.Minute)) {
		t.Fatalf("due %v not in [now, now+interval)", due)
	}
	if (due.UnixNano()-int64(first.Phase))%int64(time.Minute) != 0 {
		t.Fatalf("due %v is not phase plus a whole number of intervals from the epoch", due)
	}
	if !NextDue(first, due).Equal(due) {
		t.Fatal("a time exactly on a slot must be its own next due")
	}
	if got := NextDue(first, due.Add(time.Nanosecond)); !got.Equal(due.Add(time.Minute)) {
		t.Fatalf("after a slot the next due is one interval later, got %v", got)
	}
	later := NextDue(restarted, now.Add(5*time.Hour))
	if (later.Sub(due))%time.Minute != 0 {
		t.Fatal("slots drift between calls")
	}
}

func TestPhasesSpreadEvenly(t *testing.T) {
	const n = 10000
	buckets := make([]int, 60)
	for range n {
		e := NewEntry(monitorWithInterval(uuid.NewString(), 60), nil)
		buckets[int(e.Phase/time.Second)]++
	}
	mean := float64(n) / 60
	for sec, c := range buckets {
		if float64(c) > 2*mean {
			t.Fatalf("second %d holds %d phases, more than twice the mean %.1f", sec, c, mean)
		}
	}
}

func TestEntryIntervalHasOneSecondFloor(t *testing.T) {
	e := NewEntry(monitorWithInterval("tiny", 0), nil)
	if e.Interval() != time.Second {
		t.Fatalf("interval %v, want 1s", e.Interval())
	}
	if e.Phase >= time.Second {
		t.Fatalf("phase %v outside the interval", e.Phase)
	}
}
