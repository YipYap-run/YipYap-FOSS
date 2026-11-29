package ticking

import (
	"hash/fnv"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

const minInterval = time.Second

type Entry struct {
	Monitor    *domain.Monitor
	MatchRules []domain.MonitorMatchRule
	Targets    []string
	Phase      time.Duration
}

func NewEntry(m *domain.Monitor, rules []domain.MonitorMatchRule) *Entry {
	e := &Entry{Monitor: m, MatchRules: rules}
	e.Phase = phaseOf(m.ID, e.Interval())
	return e
}

func (e *Entry) Interval() time.Duration {
	return max(time.Duration(e.Monitor.IntervalSeconds)*time.Second, minInterval)
}

func NextDue(e *Entry, now time.Time) time.Time {
	interval := int64(e.Interval())
	sinceSlot := (now.UnixNano() - int64(e.Phase)) % interval
	if sinceSlot < 0 {
		sinceSlot += interval
	}
	if sinceSlot == 0 {
		return now
	}
	return now.Add(time.Duration(interval - sinceSlot))
}

func phaseOf(monitorID string, interval time.Duration) time.Duration {
	h := fnv.New64a()
	_, _ = h.Write([]byte(monitorID))
	return time.Duration(h.Sum64() % uint64(interval))
}

func (e *Entry) cachedRules() []domain.MonitorMatchRule {
	if e == nil {
		return nil
	}
	return e.MatchRules
}

func (e *Entry) cachedTargets() []string {
	if e == nil {
		return nil
	}
	return e.Targets
}
