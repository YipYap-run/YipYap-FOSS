package checkpersist

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

type fakeEvaluatedHistory struct {
	mu      sync.Mutex
	calls   int
	records []HistoryRecord
	states  []domain.MonitorStatus
	err     error
}

func (f *fakeEvaluatedHistory) WriteHistory(_ context.Context, records []HistoryRecord, states []domain.MonitorStatus) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return f.err
	}
	f.records = append(f.records, records...)
	f.states = append(f.states, states...)
	return nil
}

type gateFunc func(ctx context.Context, ts []Transition) error

func (g gateFunc) PublishTransitions(ctx context.Context, ts []Transition) error { return g(ctx, ts) }

func sourced(r Result, source string) Result {
	r.Source = source
	return r
}

func TestHistoryRecordsCarrySourceAndEvaluatedStates(t *testing.T) {
	statuses := newFakeStatusStore()
	hist := &fakeEvaluatedHistory{}
	p := NewWithHistory(statuses, hist, SingleSourceEvaluator{}, nil)

	_, err := p.Apply(context.Background(), []Result{
		sourced(result("m1", domain.StatusUp, at(1)), "eu"),
		sourced(result("m1", domain.StatusDown, at(2)), "eu"),
		sourced(result("m1", domain.StatusDown, at(0)), "us"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.records) != 3 {
		t.Fatalf("records = %d, want 3", len(hist.records))
	}
	for _, r := range hist.records {
		if r.OrgID != "org-1" || r.Check.ID == "" {
			t.Fatalf("record %+v lacks org or id", r)
		}
	}
	if hist.records[0].Source != "us" || hist.records[2].Source != "eu" {
		t.Fatalf("record sources = %q %q, want us first then eu", hist.records[0].Source, hist.records[2].Source)
	}
	if len(hist.states) != 3 {
		t.Fatalf("states = %d, want one per evaluation", len(hist.states))
	}
	if last := hist.states[2]; last.Status != domain.StatusDown || !last.LastCheckedAt.Equal(at(2)) {
		t.Fatalf("last state = %+v", last)
	}
}

func TestEvaluatedHistoryFailureWritesNoStatusAndIsNotRetriedPerMonitor(t *testing.T) {
	statuses := newFakeStatusStore()
	hist := &fakeEvaluatedHistory{err: errors.New("history store unavailable")}
	sink := &recordingSink{}
	p := NewWithHistory(statuses, hist, SingleSourceEvaluator{}, sink)

	_, err := p.Apply(context.Background(), []Result{
		result("m1", domain.StatusDown, at(1)),
		result("m2", domain.StatusDown, at(1)),
	})
	if err == nil {
		t.Fatal("Apply succeeded with the history store unavailable")
	}
	if hist.calls != 1 {
		t.Fatalf("history calls = %d, want 1", hist.calls)
	}
	if statuses.upsertCalls != 0 || statuses.row("m1") != nil {
		t.Fatal("status written after history failure")
	}
	if sink.count() != 0 {
		t.Fatal("transition announced after history failure")
	}
}

func TestTransitionsPublishedAfterHistoryBeforeStatus(t *testing.T) {
	statuses := newFakeStatusStore()
	hist := &fakeEvaluatedHistory{}
	p := NewWithHistory(statuses, hist, SingleSourceEvaluator{}, nil)
	var seen []Transition
	p.PublishTransitionsBeforeStatus(gateFunc(func(_ context.Context, ts []Transition) error {
		if len(hist.records) == 0 {
			t.Error("transitions published before history was written")
		}
		if statuses.row("m1") != nil {
			t.Error("transitions published after status was written")
		}
		seen = append(seen, ts...)
		return nil
	}))

	if _, err := p.Apply(context.Background(), []Result{result("m1", domain.StatusDown, at(1))}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].To != domain.StatusDown {
		t.Fatalf("gate saw %+v", seen)
	}
	if statuses.row("m1") == nil {
		t.Fatal("status not written after gate succeeded")
	}
}

func TestTransitionPublishFailureLeavesStatusForRedelivery(t *testing.T) {
	statuses := newFakeStatusStore()
	p := New(statuses, &fakeHistory{}, SingleSourceEvaluator{}, nil)
	fail := true
	published := 0
	p.PublishTransitionsBeforeStatus(gateFunc(func(_ context.Context, ts []Transition) error {
		if fail {
			return errors.New("bus down")
		}
		published += len(ts)
		return nil
	}))
	batch := []Result{result("m1", domain.StatusDown, at(1))}

	if _, err := p.Apply(context.Background(), batch); err == nil {
		t.Fatal("Apply succeeded with the gate failing")
	}
	if statuses.row("m1") != nil {
		t.Fatal("status written although the transition was not published")
	}
	fail = false
	ts, err := p.Apply(context.Background(), batch)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 1 || published != 1 {
		t.Fatalf("redelivery transitions = %d, published %d, want 1 and 1", len(ts), published)
	}
}

func TestPartialFailureNamesFailedMonitors(t *testing.T) {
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
			_, err := h.p.Apply(context.Background(), []Result{
				result("m1", domain.StatusDown, at(1)),
				result("bad", domain.StatusDown, at(1)),
			})
			var partial *PartialWriteError
			if !errors.As(err, &partial) {
				t.Fatalf("err = %v, want a PartialWriteError", err)
			}
			if len(partial.MonitorIDs) != 1 || partial.MonitorIDs[0] != "bad" {
				t.Fatalf("failed monitors %v, want [bad]", partial.MonitorIDs)
			}
		})
	}
}

func TestWholeBatchFailureIsNotPartial(t *testing.T) {
	statuses := newFakeStatusStore()
	p := NewWithHistory(statuses, &fakeEvaluatedHistory{err: errors.New("down")}, SingleSourceEvaluator{}, nil)
	_, err := p.Apply(context.Background(), []Result{result("m1", domain.StatusDown, at(1))})
	var partial *PartialWriteError
	if err == nil || errors.As(err, &partial) {
		t.Fatalf("err = %v, want a plain failure for the whole batch", err)
	}
}

func TestForgetWhereDropsMatchingStatuses(t *testing.T) {
	h := newHarness()
	h.apply(t, result("keep", domain.StatusUp, at(1)), result("drop", domain.StatusUp, at(1)))
	h.p.ForgetWhere(func(id string) bool { return id == "drop" })
	if _, ok := h.p.cache.get("drop"); ok {
		t.Fatal("matching status still cached")
	}
	if _, ok := h.p.cache.get("keep"); !ok {
		t.Fatal("non-matching status dropped")
	}
}

func statusFirstPersister(statuses *fakeStatusStore, hist *fakeEvaluatedHistory, sink TransitionSink, published *[]Transition) *Persister {
	p := NewWithHistory(statuses, hist, SingleSourceEvaluator{}, sink)
	p.WriteHistoryAfterStatus()
	p.PublishTransitionsBeforeStatus(gateFunc(func(_ context.Context, ts []Transition) error {
		*published = append(*published, ts...)
		return nil
	}))
	return p
}

func TestStatusFirstHistoryOutageStillAlertsAndUpdatesStatus(t *testing.T) {
	statuses := newFakeStatusStore()
	hist := &fakeEvaluatedHistory{err: errors.New("history store unavailable")}
	sink := &recordingSink{}
	var published []Transition
	p := statusFirstPersister(statuses, hist, sink, &published)

	_, err := p.Apply(context.Background(), []Result{result("m1", domain.StatusDown, at(1))})
	var histErr *HistoryWriteError
	if !errors.As(err, &histErr) {
		t.Fatalf("Apply error %v, want a HistoryWriteError", err)
	}
	if len(published) != 1 || published[0].To != domain.StatusDown {
		t.Fatalf("published %+v, want the down transition", published)
	}
	if s := statuses.row("m1"); s == nil || s.Status != domain.StatusDown {
		t.Fatalf("status %+v, want down", s)
	}
	if sink.count() != 1 {
		t.Fatalf("live sink saw %d transitions, want 1", sink.count())
	}
}

func TestStatusFirstRedeliveryWritesHistoryOnceWithoutRepublishing(t *testing.T) {
	statuses := newFakeStatusStore()
	hist := &fakeEvaluatedHistory{err: errors.New("history store unavailable")}
	sink := &recordingSink{}
	var published []Transition
	p := statusFirstPersister(statuses, hist, sink, &published)
	batch := []Result{result("m1", domain.StatusDown, at(1)), result("m2", domain.StatusUp, at(1))}
	if _, err := p.Apply(context.Background(), batch); err == nil {
		t.Fatal("first delivery succeeded with history down")
	}

	hist.err = nil
	p.Forget("m1")
	p.Forget("m2")
	if _, err := p.Apply(context.Background(), batch); err != nil {
		t.Fatal(err)
	}
	if len(hist.records) != 2 {
		t.Fatalf("history records %d after recovery, want each check once", len(hist.records))
	}
	if len(published) != 2 || sink.count() != 2 {
		t.Fatalf("published %d live %d, want the first delivery's two transitions only", len(published), sink.count())
	}
}

func TestStatusFirstRedeliveryAcrossAFlapKeepsEveryState(t *testing.T) {
	statuses := newFakeStatusStore()
	hist := &fakeEvaluatedHistory{err: errors.New("history store unavailable")}
	var published []Transition
	p := statusFirstPersister(statuses, hist, nil, &published)
	batch := []Result{
		result("m1", domain.StatusUp, at(1)),
		result("m1", domain.StatusDown, at(2)),
		result("m1", domain.StatusDown, at(3)),
		result("m1", domain.StatusUp, at(4)),
	}
	if _, err := p.Apply(context.Background(), batch); err == nil {
		t.Fatal("first delivery succeeded with history unavailable")
	}
	hist.err = nil
	p.Forget("m1")
	if _, err := p.Apply(context.Background(), batch); err != nil {
		t.Fatal(err)
	}
	want := []domain.CheckStatus{domain.StatusUp, domain.StatusDown, domain.StatusDown, domain.StatusUp}
	if len(hist.states) != len(want) {
		t.Fatalf("states after redelivery %d, want one per result", len(hist.states))
	}
	for i, st := range hist.states {
		if st.Status != want[i] || !st.LastCheckedAt.Equal(at(i+1)) {
			t.Fatalf("state %d = %s at %v, want %s at %v", i, st.Status, st.LastCheckedAt, want[i], at(i+1))
		}
	}
}

type countingEvaluator struct {
	calls int
}

func (q *countingEvaluator) Evaluate(prev *domain.MonitorStatus, r Result) (domain.MonitorStatus, bool) {
	q.calls++
	next, historyOnly := SingleSourceEvaluator{}.Evaluate(prev, r)
	if !historyOnly {
		next.LatencyMS = 1000 + q.calls
	}
	return next, historyOnly
}

func TestStatusFirstRedeliveryReusesEvaluatedStatesForNonSingleSource(t *testing.T) {
	statuses := newFakeStatusStore()
	hist := &fakeEvaluatedHistory{err: errors.New("history store unavailable")}
	p := NewWithHistory(statuses, hist, &countingEvaluator{}, nil)
	p.WriteHistoryAfterStatus()
	batch := []Result{result("m1", domain.StatusDown, at(1)), result("m1", domain.StatusUp, at(2))}
	if _, err := p.Apply(context.Background(), batch); err == nil {
		t.Fatal("first delivery succeeded with history unavailable")
	}
	hist.err = nil
	p.Forget("m1")
	if _, err := p.Apply(context.Background(), batch); err != nil {
		t.Fatal(err)
	}
	if len(hist.states) != 2 || hist.states[0].LatencyMS != 1001 || hist.states[1].LatencyMS != 1002 {
		t.Fatalf("states after redelivery %+v, want the first delivery's evaluated states", hist.states)
	}
}

type checkCounter struct {
	recordingSink
	checks int
}

func (c *checkCounter) Checked(context.Context, domain.MonitorCheck) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checks++
}

func TestStatusFirstRedeliveryDoesNotReannounceChecks(t *testing.T) {
	statuses := newFakeStatusStore()
	hist := &fakeEvaluatedHistory{err: errors.New("history store unavailable")}
	sink := &checkCounter{}
	var published []Transition
	p := statusFirstPersister(statuses, hist, sink, &published)
	batch := []Result{result("m1", domain.StatusUp, at(1)), result("m1", domain.StatusDown, at(2))}
	if _, err := p.Apply(context.Background(), batch); err == nil {
		t.Fatal("first delivery succeeded with history unavailable")
	}
	if sink.checks != 2 {
		t.Fatalf("checks announced %d on first delivery, want 2", sink.checks)
	}
	hist.err = nil
	p.Forget("m1")
	if _, err := p.Apply(context.Background(), batch); err != nil {
		t.Fatal(err)
	}
	if sink.checks != 2 {
		t.Fatalf("checks announced %d after redelivery, want still 2", sink.checks)
	}
	if _, err := p.Apply(context.Background(), []Result{result("m1", domain.StatusDown, at(3))}); err != nil {
		t.Fatal(err)
	}
	if sink.checks != 3 {
		t.Fatalf("new check not announced: %d", sink.checks)
	}
}
