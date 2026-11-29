package checker

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/checkpersist"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

type blockingStatuses struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	written int
}

func (s *blockingStatuses) UpsertBatch(_ context.Context, statuses []*domain.MonitorStatus) error {
	s.once.Do(func() { close(s.entered) })
	<-s.release
	s.mu.Lock()
	s.written += len(statuses)
	s.mu.Unlock()
	return nil
}

func (s *blockingStatuses) UpsertBatchAllowingSameTime(ctx context.Context, statuses []*domain.MonitorStatus) error {
	return s.UpsertBatch(ctx, statuses)
}

func (s *blockingStatuses) GetByMonitors(context.Context, []string) (map[string]*domain.MonitorStatus, error) {
	return nil, nil
}

func (s *blockingStatuses) Get(context.Context, string) (*domain.MonitorStatus, error) {
	return nil, nil
}

func (s *blockingStatuses) CountByStatus(context.Context, string) (map[domain.CheckStatus]int, error) {
	return nil, nil
}

func (s *blockingStatuses) TouchPing(context.Context, string, string, time.Time) error { return nil }

type countingHistory struct {
	mu      sync.Mutex
	written int
}

func (h *countingHistory) CreateBatch(_ context.Context, checks []*domain.MonitorCheck) error {
	h.mu.Lock()
	h.written += len(checks)
	h.mu.Unlock()
	return nil
}

func (h *countingHistory) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.written
}

func resultFor(monitorID string, i int) checkpersist.Result {
	return checkpersist.Result{
		Check: domain.MonitorCheck{MonitorID: monitorID, Status: domain.StatusUp, CheckedAt: time.Unix(int64(1_000_000+i), 0)},
		OrgID: "org-1",
		Type:  domain.MonitorHTTP,
	}
}

func newBlockedWriter(t *testing.T, capacity int) (*batchWriter, *blockingStatuses, *countingHistory) {
	t.Helper()
	statuses := &blockingStatuses{entered: make(chan struct{}), release: make(chan struct{})}
	history := &countingHistory{}
	bw := newBatchWriter(checkpersist.New(statuses, history, nil, nil), CheckerConfig{ChannelSize: capacity, BatchWriters: 4, BatchSize: 1})
	bw.Enqueue(resultFor("hot", 0))
	select {
	case <-statuses.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first flush never started")
	}
	return bw, statuses, history
}

func TestBatchWriterLetsAHotShardUseHalfTheBuffer(t *testing.T) {
	const capacity = 8
	bw, statuses, history := newBlockedWriter(t, capacity)
	for i := 1; i <= capacity; i++ {
		bw.Enqueue(resultFor("hot", i))
	}
	close(statuses.release)
	bw.Stop()
	if got, want := history.count(), 1+capacity/2; got != want {
		t.Fatalf("wrote %d checks for one hot monitor, want %d: half the buffer, more than one shard's quarter", got, want)
	}
}

func TestBatchWriterStuckShardDoesNotDropOtherShards(t *testing.T) {
	const capacity = 8
	bw, statuses, history := newBlockedWriter(t, capacity)
	for i := 1; i <= capacity; i++ {
		bw.Enqueue(resultFor("hot", i))
	}
	other := ""
	for i := 0; other == ""; i++ {
		if id := fmt.Sprintf("cold-%d", i); bw.shardFor(id) != bw.shardFor("hot") {
			other = id
		}
	}
	bw.Enqueue(resultFor(other, 0))
	close(statuses.release)
	bw.Stop()
	if got, want := history.count(), 1+capacity/2+1; got != want {
		t.Fatalf("wrote %d checks, want %d including the monitor on a healthy shard", got, want)
	}
}
