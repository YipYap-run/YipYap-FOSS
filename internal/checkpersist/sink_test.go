package checkpersist

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/bus"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

type countingSummary struct {
	mu      sync.Mutex
	calls   map[string][]time.Time
	release chan struct{}
}

func (c *countingSummary) CountByOrg(_ context.Context, _ string) (int, int, error) {
	if c.release != nil {
		<-c.release
	}
	return 7, 6, nil
}

func (c *countingSummary) CountEnabledByStatus(_ context.Context, orgID string) (map[domain.CheckStatus]int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.calls == nil {
		c.calls = make(map[string][]time.Time)
	}
	c.calls[orgID] = append(c.calls[orgID], time.Now())
	return map[domain.CheckStatus]int{domain.StatusUp: 3, domain.StatusDown: 2, domain.StatusDegraded: 1}, nil
}

func (c *countingSummary) callsFor(orgID string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls[orgID])
}

func (c *countingSummary) callTimes(orgID string) []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Time(nil), c.calls[orgID]...)
}

type frameCollector struct {
	mu     sync.Mutex
	frames []MonitorFrame
	raw    [][]byte
}

func collectFrames(t *testing.T, b bus.Bus, subject string) *frameCollector {
	t.Helper()
	fc := &frameCollector{}
	if err := b.Subscribe(subject, func(_ context.Context, _ string, data []byte) error {
		var f MonitorFrame
		_ = json.Unmarshal(data, &f)
		fc.mu.Lock()
		defer fc.mu.Unlock()
		fc.frames = append(fc.frames, f)
		fc.raw = append(fc.raw, data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return fc
}

func (fc *frameCollector) snapshot() []MonitorFrame {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return append([]MonitorFrame(nil), fc.frames...)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func transitionFor(orgID, monitorID string, to domain.CheckStatus) Transition {
	return Transition{
		MonitorID: monitorID,
		OrgID:     orgID,
		To:        to,
		Status: domain.MonitorStatus{
			MonitorID: monitorID, OrgID: orgID, Status: to, LatencyMS: 42, Recent: "D", StatusSince: baseTime,
		},
	}
}

func countWithSummary(frames []MonitorFrame) int {
	n := 0
	for _, f := range frames {
		if f.Summary != nil {
			n++
		}
	}
	return n
}

func newTestSink(t *testing.T, counts SummaryCounter) (*BusSink, *bus.ChannelBus) {
	t.Helper()
	b := bus.NewChannel()
	t.Cleanup(func() { _ = b.Close() })
	sink := NewBusSink(b, counts)
	t.Cleanup(sink.Close)
	return sink, b
}

func TestTransitionedDoesNoStoreIO(t *testing.T) {
	counts := &countingSummary{release: make(chan struct{})}
	sink, b := newTestSink(t, counts)
	org := collectFrames(t, b, bus.MonitorBroadcastSubject("org-io"))
	defer close(counts.release)

	returned := make(chan struct{})
	go func() {
		for range 50 {
			sink.Transitioned(context.Background(), transitionFor("org-io", "m-io", domain.StatusDown))
		}
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("Transitioned blocked on the summary store")
	}
	waitFor(t, "50 transition frames", func() bool { return len(org.snapshot()) == 50 })
	if got := countWithSummary(org.snapshot()); got != 0 {
		t.Fatalf("frames with summary while the store is blocked = %d, want 0", got)
	}
}

func assertSpacedBy(t *testing.T, calls []time.Time, every time.Duration) {
	t.Helper()
	const slack = 20 * time.Millisecond
	for i := 1; i < len(calls); i++ {
		if gap := calls[i].Sub(calls[i-1]); gap < every-slack {
			t.Fatalf("summaries %d and %d only %v apart, want at least %v", i-1, i, gap, every)
		}
	}
}

func TestSummaryCoalescedPerSecond(t *testing.T) {
	counts := &countingSummary{}
	sink, b := newTestSink(t, counts)
	sink.summaryEvery = 300 * time.Millisecond
	org1 := collectFrames(t, b, bus.MonitorBroadcastSubject("org-1"))
	org2 := collectFrames(t, b, bus.MonitorBroadcastSubject("org-2"))
	ctx := context.Background()

	started := time.Now()
	for range 5 {
		sink.Transitioned(ctx, transitionFor("org-1", "m-1", domain.StatusDown))
	}
	sink.Transitioned(ctx, transitionFor("org-2", "m-2", domain.StatusUp))

	waitFor(t, "org-2 summary", func() bool { return countWithSummary(org2.snapshot()) == 1 })
	if time.Since(started) >= sink.summaryEvery {
		t.Fatal("org-2 summary waited for org-1's window")
	}
	waitFor(t, "org-1 summary", func() bool { return countWithSummary(org1.snapshot()) >= 1 })

	for range 10 {
		sink.Transitioned(ctx, transitionFor("org-1", "m-1", domain.StatusDown))
		time.Sleep(sink.summaryEvery / 6)
	}
	time.Sleep(2 * sink.summaryEvery)

	calls := counts.callTimes("org-1")
	if len(calls) < 2 || len(calls) > 4 {
		t.Fatalf("org-1 summaries = %d over about two windows of transitions, want 2 to 4", len(calls))
	}
	assertSpacedBy(t, calls, sink.summaryEvery)
	frames := org1.snapshot()
	if got := len(frames) - countWithSummary(frames); got != 15 {
		t.Fatalf("org-1 transition frames = %d, want 15", got)
	}
	if got := countWithSummary(frames); got != len(calls) {
		t.Fatalf("org-1 summary frames = %d, summaries computed = %d", got, len(calls))
	}

	last := frames[len(frames)-1]
	want := Summary{Up: 3, Down: 2, Degraded: 1, Unknown: 0, Total: 7, Enabled: 6}
	if last.Summary == nil || *last.Summary != want {
		t.Fatalf("trailing summary = %+v, want %+v", last.Summary, want)
	}
	if last.Type != "monitor" || last.MonitorID != "" || last.Status != "" || last.LatencyMS != 0 || last.Recent != "" {
		t.Fatalf("trailing frame = %+v", last)
	}
	if got := counts.callsFor("org-2"); got != 1 {
		t.Fatalf("org-2 summaries = %d, want 1", got)
	}
}

func TestCloseStopsSummaryWorker(t *testing.T) {
	counts := &countingSummary{}
	sink, b := newTestSink(t, counts)
	org := collectFrames(t, b, bus.MonitorBroadcastSubject("org-c"))
	sink.Close()
	sink.Close()

	sink.Transitioned(context.Background(), transitionFor("org-c", "m-c", domain.StatusDown))

	waitFor(t, "transition frame", func() bool { return len(org.snapshot()) == 1 })
	time.Sleep(50 * time.Millisecond)
	if got := counts.callsFor("org-c"); got != 0 {
		t.Fatalf("closed sink computed %d summaries", got)
	}
}

func TestMonitorFrameCarriesExtensions(t *testing.T) {
	b := bus.NewChannel()
	t.Cleanup(func() { _ = b.Close() })
	frameExtensionsMu.Lock()
	saved := append([]FrameExtension(nil), frameExtensions...)
	frameExtensionsMu.Unlock()
	t.Cleanup(func() {
		frameExtensionsMu.Lock()
		defer frameExtensionsMu.Unlock()
		frameExtensions = saved
	})
	RegisterFrameExtension(func(t Transition) (string, any) { return "test_ext", t.MonitorID + "!" })
	sink := NewBusSink(b, &countingSummary{})
	t.Cleanup(sink.Close)
	org := collectFrames(t, b, bus.MonitorBroadcastSubject("org-x"))

	sink.Transitioned(context.Background(), transitionFor("org-x", "m-x", domain.StatusUp))

	waitFor(t, "direct frame", func() bool { return directFrame(org) != nil })
	first := directFrame(org)
	var raw map[string]any
	_ = json.Unmarshal(first, &raw)
	ext, ok := raw["ext"].(map[string]any)
	if !ok || ext["test_ext"] != "m-x!" {
		t.Fatalf("frame = %s", first)
	}
}

func directFrame(fc *frameCollector) []byte {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	for i, f := range fc.frames {
		if f.MonitorID != "" {
			return fc.raw[i]
		}
	}
	return nil
}

func TestPersisterPublishesEveryCheck(t *testing.T) {
	b := bus.NewChannel()
	t.Cleanup(func() { _ = b.Close() })
	sink := NewBusSink(b, &countingSummary{})
	t.Cleanup(sink.Close)
	var mu sync.Mutex
	var frames []CheckFrame
	if err := b.Subscribe(bus.CheckBroadcastSubject("*"), func(_ context.Context, _ string, data []byte) error {
		var f CheckFrame
		_ = json.Unmarshal(data, &f)
		mu.Lock()
		defer mu.Unlock()
		frames = append(frames, f)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p := New(newFakeStatusStore(), &fakeHistory{}, nil, sink)

	if _, err := p.Apply(context.Background(), []Result{
		result("m-1", domain.StatusUp, at(1)),
		result("m-1", domain.StatusUp, at(2)),
		result("m-2", domain.StatusDown, at(1)),
	}); err != nil {
		t.Fatal(err)
	}

	waitFor(t, "three check frames", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(frames) == 3
	})
	mu.Lock()
	defer mu.Unlock()
	for _, f := range frames {
		if f.Type != "check" || f.MonitorID == "" || f.Check.MonitorID != f.MonitorID {
			t.Fatalf("check frame = %+v", f)
		}
	}
}

func TestBusSinkSkipsUnwatchedChecks(t *testing.T) {
	b := bus.NewChannel()
	t.Cleanup(func() { _ = b.Close() })
	sink := NewBusSink(b, &countingSummary{})
	sink.OnlyChecksWatchedBy(func(monitorID string) bool { return monitorID == "watched" })
	var mu sync.Mutex
	var subjects []string
	if err := b.Subscribe(bus.CheckBroadcastSubject("*"), func(_ context.Context, subject string, _ []byte) error {
		mu.Lock()
		defer mu.Unlock()
		subjects = append(subjects, subject)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sink.Checked(context.Background(), domain.MonitorCheck{MonitorID: "ignored"})
	sink.Checked(context.Background(), domain.MonitorCheck{MonitorID: "watched"})

	waitFor(t, "watched check", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(subjects) >= 1
	})
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(subjects) != 1 || subjects[0] != bus.CheckBroadcastSubject("watched") {
		t.Fatalf("published subjects = %v", subjects)
	}
}

func TestSummaryChangedPublishesSummaryOnlyFrame(t *testing.T) {
	counts := &countingSummary{}
	sink, b := newTestSink(t, counts)
	sink.summaryEvery = 200 * time.Millisecond
	org := collectFrames(t, b, bus.MonitorBroadcastSubject("org-s"))

	for range 5 {
		sink.SummaryChanged("org-s")
	}
	waitFor(t, "summary frame", func() bool { return len(org.snapshot()) >= 1 })
	time.Sleep(2 * sink.summaryEvery)
	calls := counts.callTimes("org-s")
	if len(calls) < 1 || len(calls) > 2 {
		t.Fatalf("summaries computed = %d for one burst of changes, want 1 (2 when the burst straddles the first take)", len(calls))
	}
	assertSpacedBy(t, calls, sink.summaryEvery)
	org.mu.Lock()
	defer org.mu.Unlock()
	if len(org.raw) != len(calls) {
		t.Fatalf("summary frames = %d, summaries computed = %d", len(org.raw), len(calls))
	}
	for _, raw := range org.raw {
		if string(raw) != `{"type":"monitor","summary":{"up":3,"down":2,"degraded":1,"unknown":0,"total":7,"enabled":6}}` {
			t.Fatalf("summary frame = %s", raw)
		}
	}
}

func TestSummaryFrameNeverReplaysMonitorState(t *testing.T) {
	counts := &countingSummary{}
	sink, b := newTestSink(t, counts)
	sink.summaryEvery = 200 * time.Millisecond
	org := collectFrames(t, b, bus.MonitorBroadcastSubject("org-k"))
	ctx := context.Background()

	sink.Transitioned(ctx, transitionFor("org-k", "m-k", domain.StatusDown))
	waitFor(t, "first summary", func() bool { return countWithSummary(org.snapshot()) == 1 })
	sink.Transitioned(ctx, transitionFor("org-k", "m-k", domain.StatusUp))
	waitFor(t, "second summary", func() bool { return countWithSummary(org.snapshot()) == 2 })
	for _, f := range org.snapshot() {
		if f.Summary != nil && (f.MonitorID != "" || f.Status != "") {
			t.Fatalf("summary frame replays monitor state: %+v", f)
		}
	}
}

type blockingCounter struct {
	entered chan struct{}
	once    sync.Once
}

func (c *blockingCounter) CountByOrg(ctx context.Context, _ string) (int, int, error) {
	c.once.Do(func() { close(c.entered) })
	<-ctx.Done()
	return 0, 0, ctx.Err()
}

func (c *blockingCounter) CountEnabledByStatus(context.Context, string) (map[domain.CheckStatus]int, error) {
	return nil, nil
}

func TestCloseDoesNotWaitForAnInFlightQuery(t *testing.T) {
	counts := &blockingCounter{entered: make(chan struct{})}
	b := bus.NewChannel()
	t.Cleanup(func() { _ = b.Close() })
	sink := NewBusSink(b, counts)
	sink.Transitioned(context.Background(), transitionFor("org-b", "m-b", domain.StatusDown))
	select {
	case <-counts.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("summary query never started")
	}

	closed := make(chan struct{})
	go func() {
		sink.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close waited on the in-flight summary query")
	}
}

type flakyCounter struct {
	countingSummary
	failures atomic.Int32
}

func (c *flakyCounter) CountByOrg(ctx context.Context, orgID string) (int, int, error) {
	if c.failures.Add(-1) >= 0 {
		return 0, 0, errors.New("store unavailable")
	}
	return c.countingSummary.CountByOrg(ctx, orgID)
}

func TestSummaryRetriedAfterStoreError(t *testing.T) {
	counts := &flakyCounter{}
	counts.failures.Store(2)
	sink, b := newTestSink(t, counts)
	sink.summaryEvery = 50 * time.Millisecond
	org := collectFrames(t, b, bus.MonitorBroadcastSubject("org-r"))

	sink.SummaryChanged("org-r")

	waitFor(t, "summary after the store recovers", func() bool { return countWithSummary(org.snapshot()) == 1 })
}
