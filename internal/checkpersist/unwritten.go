package checkpersist

import (
	"sync"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

const (
	defaultUnwrittenStatesCap = 200_000
	unwrittenMaxAge           = 6 * time.Hour
	orderSlack                = 1024
)

type stateKey struct {
	monitorID string
	checkedAt int64
}

func keyOf(monitorID string, checkedAt time.Time) stateKey {
	return stateKey{monitorID: monitorID, checkedAt: checkedAt.UTC().Truncate(statusTimePrecision).UnixMilli()}
}

type keptAt[V any] struct {
	value V
	at    time.Time
}

type queued struct {
	key stateKey
	at  time.Time
}

type recentSet[V any] struct {
	cap     int
	entries map[stateKey]keptAt[V]
	order   []queued
}

func newRecentSet[V any](capacity int) *recentSet[V] {
	return &recentSet[V]{cap: capacity, entries: make(map[stateKey]keptAt[V])}
}

func (r *recentSet[V]) put(key stateKey, v V, now time.Time) {
	r.entries[key] = keptAt[V]{value: v, at: now}
	r.order = append(r.order, queued{key: key, at: now})
	r.evict(now)
}

func (r *recentSet[V]) get(key stateKey, now time.Time) (V, bool) {
	e, ok := r.entries[key]
	if !ok || now.Sub(e.at) >= unwrittenMaxAge {
		var zero V
		return zero, false
	}
	return e.value, true
}

func (r *recentSet[V]) evict(now time.Time) {
	if len(r.order) > 2*len(r.entries)+orderSlack {
		r.compact()
	}
	for len(r.order) > 0 {
		head := r.order[0]
		current, live := r.entries[head.key]
		stale := !live || !current.at.Equal(head.at)
		if !stale && len(r.entries) <= r.cap && now.Sub(head.at) < unwrittenMaxAge {
			return
		}
		r.order = r.order[1:]
		if !stale {
			delete(r.entries, head.key)
		}
	}
}

func (r *recentSet[V]) compact() {
	live := r.order[:0]
	for _, q := range r.order {
		if e, ok := r.entries[q.key]; ok && e.at.Equal(q.at) {
			live = append(live, q)
		}
	}
	r.order = live
}

type unwrittenStates struct {
	mu        sync.Mutex
	now       func() time.Time
	states    *recentSet[domain.MonitorStatus]
	announced *recentSet[bool]
}

func newUnwrittenStates(capacity int) *unwrittenStates {
	return &unwrittenStates{
		now:       time.Now,
		states:    newRecentSet[domain.MonitorStatus](capacity),
		announced: newRecentSet[bool](capacity),
	}
}

func recordKeys(plans []monitorPlan) []stateKey {
	var keys []stateKey
	for _, pl := range plans {
		for _, r := range pl.records {
			keys = append(keys, keyOf(r.Check.MonitorID, r.Check.CheckedAt))
		}
	}
	return keys
}

func (u *unwrittenStates) announcedAmong(plans []monitorPlan) map[stateKey]bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := map[stateKey]bool{}
	if len(u.announced.entries) == 0 {
		return out
	}
	now := u.now()
	for _, key := range recordKeys(plans) {
		if _, ok := u.announced.get(key, now); ok {
			out[key] = true
		}
	}
	return out
}

func (u *unwrittenStates) markAnnounced(plans []monitorPlan) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.now()
	for _, key := range recordKeys(plans) {
		u.announced.put(key, true, now)
	}
}

func (u *unwrittenStates) clearAnnounced(plans []monitorPlan) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.announced.entries) == 0 {
		return
	}
	for _, key := range recordKeys(plans) {
		delete(u.announced.entries, key)
	}
	u.announced.evict(u.now())
}

func (u *unwrittenStates) keep(states map[stateKey]domain.MonitorStatus) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.now()
	for key, s := range states {
		u.states.put(key, s, now)
	}
}

func (u *unwrittenStates) drop(states map[stateKey]domain.MonitorStatus) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.states.entries) == 0 {
		return
	}
	for key := range states {
		delete(u.states.entries, key)
	}
	u.states.evict(u.now())
}

func (u *unwrittenStates) get(key stateKey) (domain.MonitorStatus, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.states.get(key, u.now())
}
