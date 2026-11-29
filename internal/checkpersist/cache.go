package checkpersist

import (
	"hash/fnv"
	"sync"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

const (
	forgetSlots         = 4096
	defaultCacheCap     = 2_000_000
	evictionDivisor     = 10
	minEvictionsPerFull = 1
)

type statusCache struct {
	mu         sync.RWMutex
	cap        int
	entries    map[string]domain.MonitorStatus
	generation uint64
	forgotten  [forgetSlots]uint64
}

type cacheSnapshot struct {
	generation uint64
	forgotten  map[string]uint64
}

func forgetSlot(monitorID string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(monitorID))
	return h.Sum32() % forgetSlots
}

func newStatusCache(capacity int) *statusCache {
	return &statusCache{cap: capacity, entries: make(map[string]domain.MonitorStatus)}
}

func (c *statusCache) get(monitorID string) (domain.MonitorStatus, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.entries[monitorID]
	return s, ok
}

func (c *statusCache) snapshot(monitorIDs []string) cacheSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	snap := cacheSnapshot{generation: c.generation, forgotten: make(map[string]uint64, len(monitorIDs))}
	for _, id := range monitorIDs {
		snap.forgotten[id] = c.forgotten[forgetSlot(id)]
	}
	return snap
}

func (c *statusCache) putUnlessForgotten(s *domain.MonitorStatus, since cacheSnapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	version, known := since.forgotten[s.MonitorID]
	if !known || c.generation != since.generation || c.forgotten[forgetSlot(s.MonitorID)] != version {
		return
	}
	c.putLocked(s)
}

func (c *statusCache) put(s *domain.MonitorStatus) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putLocked(s)
}

func (c *statusCache) putLocked(s *domain.MonitorStatus) {
	if _, exists := c.entries[s.MonitorID]; !exists && len(c.entries) >= c.cap {
		c.evictRandomLocked()
	}
	c.entries[s.MonitorID] = *s
}

func (c *statusCache) evictRandomLocked() {
	toEvict := max(len(c.entries)/evictionDivisor, minEvictionsPerFull)
	for id := range c.entries {
		if toEvict == 0 {
			return
		}
		delete(c.entries, id)
		toEvict--
	}
}

func (c *statusCache) forget(monitorID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forgotten[forgetSlot(monitorID)]++
	delete(c.entries, monitorID)
}

func (c *statusCache) forgetWhere(match func(monitorID string) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	for id := range c.entries {
		if match(id) {
			delete(c.entries, id)
		}
	}
}

func (c *statusCache) len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}
