package ticking

import (
	"container/heap"
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

const (
	defaultPollEvery       = 60 * time.Second
	defaultFullResyncEvery = 5 * time.Minute
	defaultSyncRetryBase   = time.Second
	syncPageSize           = 500
	maxIdleWait            = time.Second
	ruleLoadTimeout        = 10 * time.Second
)

type Dispatcher interface {
	Dispatch(ctx context.Context, e *Entry, due time.Time) bool
}

type SchedulerConfig struct {
	DB              store.Store
	Dispatch        Dispatcher
	Owns            func(monitorID string) bool
	Clock           func() time.Time
	PollEvery       time.Duration
	FullResyncEvery time.Duration
	SyncRetryBase   time.Duration
	Targets         TargetLoader
	LastChecked     LastCheckedLoader
}

type TargetLoader func(ctx context.Context, monitorIDs []string) (map[string][]string, error)

type LastCheckedLoader func(ctx context.Context, monitorIDs []string) (map[string]time.Time, error)

type Scheduler struct {
	cfg  SchedulerConfig
	wake chan struct{}

	mu       sync.Mutex
	known    map[string]*Entry
	touched  map[string]uint64
	seq      uint64
	slots    map[string]*slot
	queue    dueQueue
	pollFrom time.Time
	runCtx   context.Context

	skipped atomic.Uint64
}

func NewScheduler(cfg SchedulerConfig) *Scheduler {
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Owns == nil {
		cfg.Owns = func(string) bool { return true }
	}
	if cfg.PollEvery <= 0 {
		cfg.PollEvery = defaultPollEvery
	}
	if cfg.FullResyncEvery <= 0 {
		cfg.FullResyncEvery = defaultFullResyncEvery
	}
	if cfg.SyncRetryBase <= 0 {
		cfg.SyncRetryBase = defaultSyncRetryBase
	}
	if cfg.LastChecked == nil {
		cfg.LastChecked = storedLastChecked(cfg.DB)
	}
	return &Scheduler{
		cfg:     cfg,
		wake:    make(chan struct{}, 1),
		known:   make(map[string]*Entry),
		touched: make(map[string]uint64),
		slots:   make(map[string]*slot),
		runCtx:  context.Background(),
	}
}

func (s *Scheduler) Run(ctx context.Context) error {
	s.mu.Lock()
	s.runCtx = ctx
	s.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.syncLoop(ctx)
	}()
	s.dispatchLoop(ctx)
	wg.Wait()
	return nil
}

func (s *Scheduler) Upsert(m *domain.Monitor) {
	s.upsert(m, false)
}

func (s *Scheduler) UpsertCreated(m *domain.Monitor) {
	s.upsert(m, true)
}

func (s *Scheduler) upsert(m *domain.Monitor, created bool) {
	if m == nil {
		return
	}
	if !m.Enabled {
		s.Remove(m.ID)
		return
	}
	rules, rulesErr := s.rulesFor(m.ID)
	targets, targetsErr := s.targetsFor(m.ID)
	anchors := s.anchorsFor([]*domain.Monitor{m})
	s.mu.Lock()
	prev := s.known[m.ID]
	if rulesErr != nil {
		slog.Warn("scheduler: load match rules", "monitor_id", m.ID, "error", rulesErr)
		rules = prev.cachedRules()
	}
	if targetsErr != nil {
		slog.Warn("scheduler: load targets", "monitor_id", m.ID, "error", targetsErr)
		targets = prev.cachedTargets()
	}
	snapshot := *m
	s.seq++
	e := NewEntry(&snapshot, rules)
	e.Targets = targets
	s.putLocked(e, s.seq, created, anchors)
	s.mu.Unlock()
	s.signal()
}

func (s *Scheduler) Remove(id string) {
	s.mu.Lock()
	s.seq++
	s.removeLocked(id, s.seq)
	s.mu.Unlock()
	s.signal()
}

func (s *Scheduler) Reassess() {
	s.mu.Lock()
	now := s.cfg.Clock()
	for id, e := range s.known {
		if s.cfg.Owns(id) {
			s.scheduleLocked(e, now, false)
		} else {
			s.unscheduleLocked(id)
		}
	}
	s.mu.Unlock()
	s.signal()
}

func (s *Scheduler) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.slots)
}

func (s *Scheduler) Skipped() uint64 {
	return s.skipped.Load()
}

func (s *Scheduler) entry(id string) *Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sl, ok := s.slots[id]; ok {
		return sl.entry
	}
	return nil
}

func (s *Scheduler) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Scheduler) putLocked(e *Entry, stamp uint64, created bool, anchors map[string]time.Time) {
	keepPhase(s.known[e.Monitor.ID], e, anchors)
	s.known[e.Monitor.ID] = e
	s.touched[e.Monitor.ID] = stamp
	if s.cfg.Owns(e.Monitor.ID) {
		s.scheduleLocked(e, s.cfg.Clock(), created)
	} else {
		s.unscheduleLocked(e.Monitor.ID)
	}
}

func (s *Scheduler) removeLocked(id string, stamp uint64) {
	delete(s.known, id)
	s.touched[id] = stamp
	s.unscheduleLocked(id)
}

func (s *Scheduler) scheduleLocked(e *Entry, now time.Time, created bool) {
	sl, ok := s.slots[e.Monitor.ID]
	if !ok {
		sl = &slot{entry: e, due: NextDue(e, now)}
		if created {
			sl.markImmediate(now)
		}
		s.slots[e.Monitor.ID] = sl
		heap.Push(&s.queue, sl)
		return
	}
	previous := sl.entry
	sl.entry = e
	switch {
	case created && !sl.fired:
		sl.markImmediate(now)
		heap.Fix(&s.queue, sl.index)
	case previous.Interval() != e.Interval():
		sl.due = NextDue(e, now)
		heap.Fix(&s.queue, sl.index)
	}
}

func (s *Scheduler) unscheduleLocked(id string) {
	sl, ok := s.slots[id]
	if !ok {
		return
	}
	heap.Remove(&s.queue, sl.index)
	delete(s.slots, id)
}

type dueTick struct {
	entry *Entry
	due   time.Time
}

func (s *Scheduler) dispatchDue(ctx context.Context, now time.Time) {
	for _, t := range s.takeDue(now) {
		if !s.cfg.Dispatch.Dispatch(ctx, t.entry, t.due) {
			s.skipped.Add(1)
		}
	}
}

func (s *Scheduler) takeDue(now time.Time) []dueTick {
	s.mu.Lock()
	defer s.mu.Unlock()
	var due []dueTick
	after := now.Add(time.Nanosecond)
	for len(s.queue) > 0 && !s.queue[0].due.After(now) {
		sl := s.queue[0]
		if s.cfg.Owns(sl.entry.Monitor.ID) {
			due = append(due, dueTick{entry: sl.entry, due: sl.due})
			sl.lastDispatch = sl.due
		}
		sl.advance(after)
		heap.Fix(&s.queue, 0)
	}
	return due
}

func (s *Scheduler) untilNext(now time.Time) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return maxIdleWait
	}
	return min(max(s.queue[0].due.Sub(now), 0), maxIdleWait)
}

func (s *Scheduler) dispatchLoop(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		now := s.cfg.Clock()
		s.dispatchDue(ctx, now)
		timer.Reset(s.untilNext(s.cfg.Clock()))
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-s.wake:
		}
	}
}

func (s *Scheduler) syncLoop(ctx context.Context) {
	if !s.initialSync(ctx) {
		return
	}
	poll := time.NewTicker(s.cfg.PollEvery)
	defer poll.Stop()
	full := time.NewTicker(s.cfg.FullResyncEvery)
	defer full.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			s.logSync("poll", s.poll(ctx))
		case <-full.C:
			s.logSync("full resync", s.fullResync(ctx))
		}
	}
}

func (s *Scheduler) initialSync(ctx context.Context) bool {
	delay := s.cfg.SyncRetryBase
	for {
		err := s.fullResync(ctx)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		slog.Warn("scheduler: initial full resync failed, retrying", "retry_in", delay, "error", err)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
		}
		delay = min(delay*2, s.cfg.PollEvery)
	}
}

func (s *Scheduler) logSync(kind string, err error) {
	if err != nil {
		slog.Warn("scheduler: "+kind+" failed", "error", err)
	}
}

func (s *Scheduler) beginSync() (startSeq uint64, startedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq, s.cfg.Clock()
}

func (s *Scheduler) fullResync(ctx context.Context) error {
	startSeq, startedAt := s.beginSync()
	after := ""
	for {
		page, err := s.cfg.DB.Monitors().ListEnabledPage(ctx, after, syncPageSize)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		if err := s.applyPage(ctx, page, startSeq); err != nil {
			return err
		}
		after = page[len(page)-1].ID
	}
	s.finishFullResync(startSeq, startedAt)
	return nil
}

func (s *Scheduler) finishFullResync(startSeq uint64, startedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, stamp := range s.touched {
		if stamp > startSeq {
			continue
		}
		if _, ok := s.known[id]; ok {
			s.removeLocked(id, stamp)
		}
		delete(s.touched, id)
	}
	s.pollFrom = startedAt
}

func (s *Scheduler) poll(ctx context.Context) error {
	startSeq, startedAt := s.beginSync()
	s.mu.Lock()
	since, after := s.pollFrom.Add(-s.cfg.PollEvery), ""
	s.mu.Unlock()
	for {
		page, err := s.cfg.DB.Monitors().ListChangedSince(ctx, since, after, syncPageSize)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		if err := s.applyPage(ctx, page, startSeq); err != nil {
			return err
		}
		last := page[len(page)-1]
		since, after = last.UpdatedAt, last.ID
	}
	s.mu.Lock()
	s.pollFrom = startedAt
	s.mu.Unlock()
	return nil
}

func (s *Scheduler) applyPage(ctx context.Context, page []*domain.Monitor, startSeq uint64) error {
	enabled := make([]string, 0, len(page))
	for _, m := range page {
		if m.Enabled {
			enabled = append(enabled, m.ID)
		}
	}
	rules, err := s.loadRules(ctx, enabled)
	if err != nil {
		return err
	}
	targets, err := s.loadTargets(ctx, enabled)
	if err != nil {
		return err
	}
	anchors := s.anchorsFor(page)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range page {
		if s.touched[m.ID] > startSeq {
			continue
		}
		s.seq++
		if m.Enabled {
			e := NewEntry(m, rules[m.ID])
			e.Targets = targets[m.ID]
			s.putLocked(e, s.seq, false, anchors)
		} else {
			s.removeLocked(m.ID, s.seq)
		}
	}
	s.signal()
	return nil
}

func (s *Scheduler) loadContext() (context.Context, context.CancelFunc) {
	s.mu.Lock()
	base := s.runCtx
	s.mu.Unlock()
	return context.WithTimeout(base, ruleLoadTimeout)
}

func (s *Scheduler) rulesFor(id string) ([]domain.MonitorMatchRule, error) {
	ctx, cancel := s.loadContext()
	defer cancel()
	rules, err := s.loadRules(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	return rules[id], nil
}

func (s *Scheduler) targetsFor(id string) ([]string, error) {
	ctx, cancel := s.loadContext()
	defer cancel()
	targets, err := s.loadTargets(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	return targets[id], nil
}

func (s *Scheduler) loadTargets(ctx context.Context, ids []string) (map[string][]string, error) {
	if s.cfg.Targets == nil || len(ids) == 0 {
		return nil, nil
	}
	return s.cfg.Targets(ctx, ids)
}

func (s *Scheduler) loadRules(ctx context.Context, ids []string) (map[string][]domain.MonitorMatchRule, error) {
	provider, ok := s.cfg.DB.(store.MonitorMatchRuleProvider)
	if !ok || len(ids) == 0 {
		return nil, nil
	}
	return provider.MonitorMatchRules().ListByMonitors(ctx, ids)
}

type slot struct {
	entry        *Entry
	due          time.Time
	index        int
	fired        bool
	immediate    bool
	lastDispatch time.Time
}

func (sl *slot) markImmediate(now time.Time) {
	sl.due = now
	sl.immediate = true
}

func (sl *slot) advance(after time.Time) {
	interval := sl.entry.Interval()
	next := NextDue(sl.entry, after)
	if sl.immediate && intervalBucket(sl.due, interval) == intervalBucket(next, interval) {
		next = NextDue(sl.entry, next.Add(time.Nanosecond))
	}
	sl.due = next
	sl.fired = true
	sl.immediate = false
}

func intervalBucket(at time.Time, interval time.Duration) int64 {
	return at.Unix() / int64(interval/time.Second)
}

type dueQueue []*slot

func (q dueQueue) Len() int { return len(q) }

func (q dueQueue) Less(i, j int) bool { return q[i].due.Before(q[j].due) }

func (q dueQueue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].index = i
	q[j].index = j
}

func (q *dueQueue) Push(x any) {
	sl := x.(*slot)
	sl.index = len(*q)
	*q = append(*q, sl)
}

func (q *dueQueue) Pop() any {
	old := *q
	n := len(old)
	sl := old[n-1]
	old[n-1] = nil
	*q = old[:n-1]
	return sl
}

func (s *Scheduler) anchorsFor(monitors []*domain.Monitor) map[string]time.Time {
	s.mu.Lock()
	var changed []string
	anchors := map[string]time.Time{}
	for _, m := range monitors {
		prev, ok := s.known[m.ID]
		if !ok || !m.Enabled || prev.Interval() == (&Entry{Monitor: m}).Interval() {
			continue
		}
		changed = append(changed, m.ID)
		if sl, ok := s.slots[m.ID]; ok && !sl.lastDispatch.IsZero() {
			anchors[m.ID] = sl.lastDispatch
		}
	}
	s.mu.Unlock()
	if len(changed) == 0 {
		return nil
	}
	for id, lastChecked := range s.storedLastChecks(changed) {
		if lastChecked.After(anchors[id]) {
			anchors[id] = lastChecked
		}
	}
	return anchors
}

func (s *Scheduler) storedLastChecks(ids []string) map[string]time.Time {
	if s.cfg.LastChecked == nil {
		return nil
	}
	ctx, cancel := s.loadContext()
	defer cancel()
	stored, err := s.cfg.LastChecked(ctx, ids)
	if err != nil {
		slog.Warn("scheduler: load last check times, interval changes use this replica's own runs or the hash phase", "monitors", len(ids), "error", err)
		return nil
	}
	return stored
}

func keepPhase(prev, next *Entry, anchors map[string]time.Time) {
	if prev == nil {
		return
	}
	if prev.Interval() == next.Interval() {
		next.Phase = prev.Phase
		return
	}
	if lastChecked, ok := anchors[next.Monitor.ID]; ok && !lastChecked.IsZero() {
		next.Phase = anchoredPhase(lastChecked, next.Interval())
	}
}

func anchoredPhase(lastChecked time.Time, interval time.Duration) time.Duration {
	phase := lastChecked.UnixNano() % int64(interval)
	if phase < 0 {
		phase += int64(interval)
	}
	return time.Duration(phase)
}

func storedLastChecked(db store.Store) LastCheckedLoader {
	provider, ok := db.(store.MonitorStatusProvider)
	if !ok {
		return nil
	}
	return func(ctx context.Context, ids []string) (map[string]time.Time, error) {
		statuses, err := provider.MonitorStatus().GetByMonitors(ctx, ids)
		if err != nil {
			return nil, err
		}
		out := make(map[string]time.Time, len(statuses))
		for id, st := range statuses {
			out[id] = st.LastCheckedAt
		}
		return out, nil
	}
}
