package checkpersist

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

type fakeStatusStore struct {
	mu            sync.Mutex
	rows          map[string]*domain.MonitorStatus
	getCalls      int
	upsertCalls   int
	sameTimeCalls int
	upsertErr     error
	failFor       string
	duringRead    func()
	duringWrite   func()
}

func newFakeStatusStore() *fakeStatusStore {
	return &fakeStatusStore{rows: make(map[string]*domain.MonitorStatus)}
}

func (f *fakeStatusStore) UpsertBatch(_ context.Context, statuses []*domain.MonitorStatus) error {
	if f.duringWrite != nil {
		f.duringWrite()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upsertCalls++
	if f.upsertErr != nil {
		return f.upsertErr
	}
	for _, s := range statuses {
		if s.MonitorID == f.failFor {
			return errors.New("status write rejected")
		}
	}
	f.store(statuses, false)
	return nil
}

func (f *fakeStatusStore) UpsertBatchAllowingSameTime(_ context.Context, statuses []*domain.MonitorStatus) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sameTimeCalls++
	f.store(statuses, true)
	return nil
}

func (f *fakeStatusStore) store(statuses []*domain.MonitorStatus, allowSameTime bool) {
	for _, s := range statuses {
		cur, ok := f.rows[s.MonitorID]
		if ok && s.LastCheckedAt.Before(cur.LastCheckedAt) {
			continue
		}
		if ok && !allowSameTime && s.LastCheckedAt.Equal(cur.LastCheckedAt) {
			continue
		}
		copied := *s
		f.rows[s.MonitorID] = &copied
	}
}

func (f *fakeStatusStore) GetByMonitors(_ context.Context, ids []string) (map[string]*domain.MonitorStatus, error) {
	if f.duringRead != nil {
		f.duringRead()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getCalls++
	out := make(map[string]*domain.MonitorStatus)
	for _, id := range ids {
		if s, ok := f.rows[id]; ok {
			copied := *s
			out[id] = &copied
		}
	}
	return out, nil
}

func (f *fakeStatusStore) Get(_ context.Context, id string) (*domain.MonitorStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.rows[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	copied := *s
	return &copied, nil
}

func (f *fakeStatusStore) CountByStatus(context.Context, string) (map[domain.CheckStatus]int, error) {
	return nil, nil
}

func (f *fakeStatusStore) TouchPing(context.Context, string, string, time.Time) error {
	return nil
}

func (f *fakeStatusStore) row(id string) *domain.MonitorStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rows[id]
}

type fakeHistory struct {
	mu      sync.Mutex
	checks  []*domain.MonitorCheck
	err     error
	failFor string
}

func (f *fakeHistory) CreateBatch(_ context.Context, checks []*domain.MonitorCheck) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	for _, c := range checks {
		if c.MonitorID == f.failFor {
			return errors.New("history write rejected")
		}
	}
	f.checks = append(f.checks, checks...)
	return nil
}

type recordingSink struct {
	mu          sync.Mutex
	transitions []Transition
}

func (r *recordingSink) Transitioned(_ context.Context, t Transition) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.transitions = append(r.transitions, t)
}

func (r *recordingSink) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.transitions)
}

var baseTime = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func at(seconds int) time.Time {
	return baseTime.Add(time.Duration(seconds) * time.Second)
}

func result(monitorID string, status domain.CheckStatus, checkedAt time.Time) Result {
	return Result{
		Check: domain.MonitorCheck{
			ID:        domain.CheckID(monitorID, checkedAt),
			MonitorID: monitorID,
			Status:    status,
			LatencyMS: 12,
			CheckedAt: checkedAt,
		},
		OrgID: "org-1",
		Type:  domain.MonitorHTTP,
	}
}

type harness struct {
	statuses *fakeStatusStore
	history  *fakeHistory
	sink     *recordingSink
	p        *Persister
}

func newHarness() *harness {
	h := &harness{statuses: newFakeStatusStore(), history: &fakeHistory{}, sink: &recordingSink{}}
	h.p = New(h.statuses, h.history, SingleSourceEvaluator{}, h.sink)
	return h
}

func (h *harness) apply(t *testing.T, results ...Result) []Transition {
	t.Helper()
	ts, err := h.p.Apply(context.Background(), results)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return ts
}

func TestBatchOrdersResultsPerMonitor(t *testing.T) {
	h := newHarness()
	h.statuses.rows["m1"] = &domain.MonitorStatus{
		MonitorID: "m1", OrgID: "org-1", Status: domain.StatusUp,
		LastCheckedAt: at(0), StatusSince: at(0), Recent: "u",
	}

	ts := h.apply(t,
		result("m1", domain.StatusUp, at(3)),
		result("m1", domain.StatusDown, at(1)),
		result("m1", domain.StatusDegraded, at(2)),
	)

	want := []struct {
		from, to domain.CheckStatus
		when     time.Time
	}{
		{domain.StatusUp, domain.StatusDown, at(1)},
		{domain.StatusDown, domain.StatusDegraded, at(2)},
		{domain.StatusDegraded, domain.StatusUp, at(3)},
	}
	if len(ts) != len(want) {
		t.Fatalf("got %d transitions, want %d", len(ts), len(want))
	}
	for i, w := range want {
		if ts[i].From != w.from || ts[i].To != w.to || !ts[i].Check.CheckedAt.Equal(w.when) {
			t.Errorf("transition %d = %s->%s at %v, want %s->%s at %v",
				i, ts[i].From, ts[i].To, ts[i].Check.CheckedAt, w.from, w.to, w.when)
		}
	}
	if h.sink.count() != 3 {
		t.Errorf("sink got %d transitions, want 3", h.sink.count())
	}

	got := h.statuses.row("m1")
	if got.Status != domain.StatusUp || !got.LastCheckedAt.Equal(at(3)) {
		t.Errorf("status = %s at %v, want up at %v", got.Status, got.LastCheckedAt, at(3))
	}
	if got.Recent != "ugdu" {
		t.Errorf("recent = %q, want %q", got.Recent, "ugdu")
	}
	if len(h.history.checks) != 3 {
		t.Errorf("history rows = %d, want 3", len(h.history.checks))
	}
}

func TestApplyWarmsCacheWithOneQuery(t *testing.T) {
	h := newHarness()
	results := make([]Result, 0, 300)
	for i := range 300 {
		results = append(results, result(fmt.Sprintf("m%03d", i), domain.StatusUp, at(1)))
	}

	h.apply(t, results...)
	if h.statuses.getCalls != 1 {
		t.Fatalf("GetByMonitors calls = %d, want 1", h.statuses.getCalls)
	}

	next := make([]Result, 0, 300)
	for i := range 300 {
		next = append(next, result(fmt.Sprintf("m%03d", i), domain.StatusUp, at(2)))
	}
	h.apply(t, next...)
	if h.statuses.getCalls != 1 {
		t.Errorf("GetByMonitors calls after warm batch = %d, want 1", h.statuses.getCalls)
	}
	if h.statuses.upsertCalls != 2 {
		t.Errorf("UpsertBatch calls = %d, want 2", h.statuses.upsertCalls)
	}
}

func TestOutOfOrderResultIsHistoryOnly(t *testing.T) {
	h := newHarness()
	h.apply(t, result("m1", domain.StatusUp, at(2)))

	ts := h.apply(t, result("m1", domain.StatusDown, at(1)))

	if len(ts) != 0 {
		t.Errorf("got %d transitions for an older result, want 0", len(ts))
	}
	got := h.statuses.row("m1")
	if got.Status != domain.StatusUp || !got.LastCheckedAt.Equal(at(2)) || got.Recent != "u" {
		t.Errorf("status changed by older result: %+v", got)
	}
	if len(h.history.checks) != 2 {
		t.Errorf("history rows = %d, want 2", len(h.history.checks))
	}
}

func TestRedeliveredResultDoesNotRepublishTransition(t *testing.T) {
	h := newHarness()
	h.statuses.rows["m1"] = &domain.MonitorStatus{
		MonitorID: "m1", OrgID: "org-1", Status: domain.StatusUp,
		LastCheckedAt: at(0), StatusSince: at(0), Recent: "u",
	}
	down := result("m1", domain.StatusDown, at(1).Add(123456789*time.Nanosecond))

	first := h.apply(t, down)
	second := h.apply(t, down)

	if len(first) != 1 {
		t.Fatalf("first delivery transitions = %d, want 1", len(first))
	}
	if len(second) != 0 {
		t.Errorf("redelivery transitions = %d, want 0", len(second))
	}
	if h.sink.count() != 1 {
		t.Errorf("sink calls = %d, want 1", h.sink.count())
	}

	restarted := New(h.statuses, h.history, SingleSourceEvaluator{}, h.sink)
	third, err := restarted.Apply(context.Background(), []Result{down})
	if err != nil {
		t.Fatal(err)
	}
	if len(third) != 0 {
		t.Errorf("redelivery after restart transitions = %d, want 0", len(third))
	}
	if got := h.statuses.row("m1").Recent; got != "du" {
		t.Errorf("recent = %q, want %q", got, "du")
	}
}

func TestApplyDoesNotUpdateCacheOnWriteFailure(t *testing.T) {
	t.Run("history", func(t *testing.T) {
		h := newHarness()
		h.history.err = errors.New("history down")
		down := result("m1", domain.StatusDown, at(1))

		if _, err := h.p.Apply(context.Background(), []Result{down}); err == nil {
			t.Fatal("Apply returned nil error on history failure")
		}
		if h.statuses.upsertCalls != 0 {
			t.Errorf("statuses written after history failure")
		}
		if h.sink.count() != 0 {
			t.Errorf("sink called after history failure")
		}

		h.history.err = nil
		ts := h.apply(t, down)
		if len(ts) != 1 {
			t.Errorf("retry transitions = %d, want 1", len(ts))
		}
	})
	t.Run("status", func(t *testing.T) {
		h := newHarness()
		h.statuses.upsertErr = errors.New("status down")
		down := result("m1", domain.StatusDown, at(1))

		if _, err := h.p.Apply(context.Background(), []Result{down}); err == nil {
			t.Fatal("Apply returned nil error on status failure")
		}
		if h.sink.count() != 0 {
			t.Errorf("sink called after status failure")
		}

		h.statuses.upsertErr = nil
		ts := h.apply(t, down)
		if len(ts) != 1 {
			t.Errorf("retry transitions = %d, want 1", len(ts))
		}
	})
}

func TestRecentStringKeepsTwentyNewestFirst(t *testing.T) {
	h := newHarness()
	var results []Result
	var want strings.Builder
	for i := 25; i >= 1; i-- {
		status := domain.StatusUp
		if i%2 == 0 {
			status = domain.StatusDown
		}
		results = append(results, result("m1", status, at(i)))
		if want.Len() < 20 {
			want.WriteByte(recentChar(status))
		}
	}

	h.apply(t, results...)

	got := h.statuses.row("m1").Recent
	if got != want.String() {
		t.Errorf("recent = %q, want %q", got, want.String())
	}
	if len(got) != 20 {
		t.Errorf("recent length = %d, want 20", len(got))
	}
	if got[0] != 'u' {
		t.Errorf("newest char = %q, want 'u' for the up result at t=25", got[0])
	}
}

func TestStatusSinceOnlyMovesOnTransition(t *testing.T) {
	h := newHarness()
	h.apply(t, result("m1", domain.StatusUp, at(1)))
	h.apply(t, result("m1", domain.StatusUp, at(2)), result("m1", domain.StatusUp, at(3)))

	if got := h.statuses.row("m1").StatusSince; !got.Equal(at(1)) {
		t.Errorf("status_since after repeated up = %v, want %v", got, at(1))
	}

	h.apply(t, result("m1", domain.StatusDown, at(4)), result("m1", domain.StatusDown, at(5)))

	if got := h.statuses.row("m1").StatusSince; !got.Equal(at(4)) {
		t.Errorf("status_since after going down = %v, want %v", got, at(4))
	}
}

func TestFirstResultIsTransitionFromUnknown(t *testing.T) {
	h := newHarness()
	ts := h.apply(t, result("m1", domain.StatusDown, at(1)))
	if len(ts) != 1 || ts[0].From != "" || ts[0].To != domain.StatusDown {
		t.Fatalf("transitions = %+v, want one from unknown to down", ts)
	}
	if ts[0].OrgID != "org-1" || ts[0].MonitorID != "m1" || ts[0].Status.Status != domain.StatusDown {
		t.Errorf("transition fields = %+v", ts[0])
	}
}

func TestForgetDropsCachedStatus(t *testing.T) {
	h := newHarness()
	h.apply(t, result("m1", domain.StatusUp, at(1)))
	h.p.Forget("m1")
	h.apply(t, result("m1", domain.StatusUp, at(2)))
	if h.statuses.getCalls != 2 {
		t.Errorf("GetByMonitors calls = %d, want 2 after Forget", h.statuses.getCalls)
	}
}

func TestForgetDuringApplyLeavesNoStaleEntry(t *testing.T) {
	phases := map[string]func(h *harness, forget func()){
		"while reading": func(h *harness, forget func()) { h.statuses.duringRead = forget },
		"while writing": func(h *harness, forget func()) { h.statuses.duringWrite = forget },
	}
	for name, arrange := range phases {
		t.Run(name, func(t *testing.T) {
			h := newHarness()
			h.statuses.rows["m1"] = &domain.MonitorStatus{MonitorID: "m1", OrgID: "org-1", Status: domain.StatusUp, LastCheckedAt: at(0), StatusSince: at(0)}
			arrange(h, func() { h.p.Forget("m1") })
			h.apply(t, result("m1", domain.StatusUp, at(1)))
			h.statuses.duringRead, h.statuses.duringWrite = nil, nil
			if _, cached := h.p.cache.get("m1"); cached {
				t.Fatal("status computed before Forget was cached after it")
			}
			reads := h.statuses.getCalls
			h.apply(t, result("m1", domain.StatusUp, at(2)))
			if h.statuses.getCalls != reads+1 {
				t.Fatal("next Apply did not reload the forgotten monitor")
			}
			h.apply(t, result("m1", domain.StatusUp, at(3)))
			if h.statuses.getCalls != reads+1 {
				t.Fatal("status was not cached again once no Forget raced the Apply")
			}
		})
	}
}

func TestForgetOfOneMonitorKeepsCachingTheOthers(t *testing.T) {
	if forgetSlot("m1") == forgetSlot("m2") {
		t.Fatal("test monitors share a forget slot")
	}
	h := newHarness()
	h.statuses.duringWrite = func() { h.p.Forget("m1") }
	h.apply(t, result("m1", domain.StatusUp, at(1)), result("m2", domain.StatusUp, at(1)))
	if _, cached := h.p.cache.get("m1"); cached {
		t.Fatal("forgotten monitor was cached")
	}
	if _, cached := h.p.cache.get("m2"); !cached {
		t.Fatal("Forget of m1 stopped caching m2 in the same write")
	}
}

func TestForgetWhereDuringApplySkipsEveryFill(t *testing.T) {
	h := newHarness()
	h.statuses.duringWrite = func() { h.p.ForgetWhere(func(id string) bool { return id == "m1" }) }
	h.apply(t, result("m1", domain.StatusUp, at(1)), result("m2", domain.StatusUp, at(1)))
	if h.p.cache.len() != 0 {
		t.Fatalf("cache holds %d entries after a partition forget raced the write", h.p.cache.len())
	}
}

func TestNilSinkIsAllowed(t *testing.T) {
	p := New(newFakeStatusStore(), &fakeHistory{}, SingleSourceEvaluator{}, nil)
	if _, err := p.Apply(context.Background(), []Result{result("m1", domain.StatusDown, at(1))}); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyApplyDoesNothing(t *testing.T) {
	h := newHarness()
	ts := h.apply(t)
	if len(ts) != 0 || h.statuses.getCalls != 0 || h.statuses.upsertCalls != 0 {
		t.Errorf("empty Apply touched the store")
	}
}

func TestCacheEvictsTenPercentWhenFull(t *testing.T) {
	c := newStatusCache(100)
	for i := range 100 {
		c.put(&domain.MonitorStatus{MonitorID: fmt.Sprintf("m%d", i)})
	}
	if c.len() != 100 {
		t.Fatalf("len = %d, want 100", c.len())
	}
	c.put(&domain.MonitorStatus{MonitorID: "extra"})
	if c.len() != 91 {
		t.Errorf("len after overflow = %d, want 91", c.len())
	}
	if _, ok := c.get("extra"); !ok {
		t.Errorf("newly put entry missing after eviction")
	}
}

func (f *fakeHistory) monitorsWritten() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]int)
	seen := make(map[string]bool)
	for _, c := range f.checks {
		if seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		out[c.MonitorID]++
	}
	return out
}

func TestApplyIsolatesFailingMonitor(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(h *harness)
	}{
		{"history", func(h *harness) { h.history.failFor = "bad" }},
		{"status", func(h *harness) { h.statuses.failFor = "bad" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness()
			tc.setup(h)
			batch := []Result{
				result("m1", domain.StatusDown, at(1)),
				result("bad", domain.StatusDown, at(1)),
				result("m2", domain.StatusDown, at(1)),
				result("m1", domain.StatusUp, at(2)),
			}

			ts, err := h.p.Apply(context.Background(), batch)

			if err == nil || !strings.Contains(err.Error(), "bad") {
				t.Fatalf("err = %v, want an error naming monitor bad", err)
			}
			if strings.Contains(err.Error(), "m1") || strings.Contains(err.Error(), "m2") {
				t.Errorf("err = %v names healthy monitors", err)
			}
			got := map[string]int{}
			for _, tr := range ts {
				got[tr.MonitorID]++
			}
			if got["m1"] != 2 || got["m2"] != 1 || got["bad"] != 0 {
				t.Errorf("transitions per monitor = %v, want m1:2 m2:1 bad:0", got)
			}
			if h.sink.count() != 3 {
				t.Errorf("sink calls = %d, want 3", h.sink.count())
			}
			written := h.history.monitorsWritten()
			if written["m1"] != 2 || written["m2"] != 1 {
				t.Errorf("history rows per monitor = %v, want m1:2 m2:1", written)
			}
			if s := h.statuses.row("m1"); s == nil || s.Status != domain.StatusUp || s.Recent != "ud" {
				t.Errorf("m1 status = %+v, want up with recent ud", s)
			}
			if s := h.statuses.row("m2"); s == nil || s.Status != domain.StatusDown {
				t.Errorf("m2 status = %+v, want down", s)
			}
			if h.statuses.row("bad") != nil {
				t.Errorf("bad monitor status was written")
			}
			if _, ok := h.p.cache.get("bad"); ok {
				t.Errorf("bad monitor cached after failed write")
			}
			if _, ok := h.p.cache.get("m2"); !ok {
				t.Errorf("m2 not cached after successful write")
			}
		})
	}
}

func TestHistoryOnlyMonitorIsNotRequeried(t *testing.T) {
	h := newHarness()
	h.statuses.rows["m1"] = &domain.MonitorStatus{
		MonitorID: "m1", OrgID: "org-1", Status: domain.StatusUp,
		LastCheckedAt: at(10), StatusSince: at(10), Recent: "u",
	}
	h.apply(t, result("m1", domain.StatusUp, at(1)))
	h.apply(t, result("m1", domain.StatusUp, at(2)))
	if h.statuses.getCalls != 1 {
		t.Errorf("GetByMonitors calls = %d, want 1", h.statuses.getCalls)
	}
}

type restatingEvaluator struct {
	SingleSourceEvaluator
}

func (restatingEvaluator) RestatesAtSameTime() bool { return true }

func TestSingleSourceUsesStrictStatusUpsert(t *testing.T) {
	h := newHarness()
	h.apply(t, result("m1", domain.StatusUp, at(1)))
	if h.statuses.upsertCalls != 1 || h.statuses.sameTimeCalls != 0 {
		t.Fatalf("strict upserts %d, same-time upserts %d, want 1 and 0", h.statuses.upsertCalls, h.statuses.sameTimeCalls)
	}
}

func TestSameTimeRestaterUsesAllowingStatusUpsert(t *testing.T) {
	h := newHarness()
	h.p = New(h.statuses, h.history, restatingEvaluator{}, h.sink)
	h.apply(t, result("m1", domain.StatusUp, at(1)))
	if h.statuses.upsertCalls != 0 || h.statuses.sameTimeCalls != 1 {
		t.Fatalf("strict upserts %d, same-time upserts %d, want 0 and 1", h.statuses.upsertCalls, h.statuses.sameTimeCalls)
	}
}
