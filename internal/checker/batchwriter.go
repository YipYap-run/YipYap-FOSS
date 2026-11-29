package checker

import (
	"context"
	"hash/fnv"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/checkpersist"
)

const (
	flushInterval = 500 * time.Millisecond
	flushTimeout  = 30 * time.Second
)

type writeQueue struct {
	mu     sync.Mutex
	items  []checkpersist.Result
	closed bool
	wake   chan struct{}
}

func (q *writeQueue) push(r checkpersist.Result, limit int) bool {
	q.mu.Lock()
	if q.closed || len(q.items) >= limit {
		q.mu.Unlock()
		return false
	}
	q.items = append(q.items, r)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

func (q *writeQueue) take(limit int, all bool) ([]checkpersist.Result, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 || (!all && !q.closed && len(q.items) < limit) {
		return nil, q.closed
	}
	n := min(len(q.items), limit)
	batch := make([]checkpersist.Result, n)
	copy(batch, q.items)
	q.items = q.items[n:]
	if len(q.items) == 0 {
		q.items = nil
	}
	return batch, q.closed
}

func (q *writeQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

type batchWriter struct {
	persister *checkpersist.Persister
	shards    []*writeQueue
	wg        sync.WaitGroup
	batchSize int
	capacity  int64
	shardCap  int
	queued    atomic.Int64
}

func newBatchWriter(p *checkpersist.Persister, cfg CheckerConfig) *batchWriter {
	capacity := cfg.channelSize()
	shardCount := cfg.batchWriters()
	bw := &batchWriter{
		persister: p,
		shards:    make([]*writeQueue, shardCount),
		batchSize: cfg.batchSize(),
		capacity:  int64(capacity),
		shardCap:  max(capacity/2, (capacity+shardCount-1)/shardCount, 1),
	}
	for i := range bw.shards {
		bw.shards[i] = &writeQueue{wake: make(chan struct{}, 1)}
		bw.wg.Add(1)
		go bw.loop(bw.shards[i])
	}
	return bw
}

func (bw *batchWriter) Enqueue(r checkpersist.Result) {
	if bw.queued.Add(1) > bw.capacity {
		bw.queued.Add(-1)
		slog.Warn("batch writer buffer full, dropping check", "monitor_id", r.Check.MonitorID)
		return
	}
	if !bw.shardFor(r.Check.MonitorID).push(r, bw.shardCap) {
		bw.queued.Add(-1)
		slog.Warn("batch writer loop backed up, dropping check", "monitor_id", r.Check.MonitorID)
	}
}

func (bw *batchWriter) shardFor(monitorID string) *writeQueue {
	h := fnv.New32a()
	_, _ = h.Write([]byte(monitorID))
	return bw.shards[h.Sum32()%uint32(len(bw.shards))]
}

func (bw *batchWriter) Stop() {
	for _, q := range bw.shards {
		q.close()
	}
	bw.wg.Wait()
}

func (bw *batchWriter) loop(q *writeQueue) {
	defer bw.wg.Done()

	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()

	for {
		all := false
		select {
		case <-q.wake:
		case <-ticker.C:
			all = true
		}
		if closed := bw.drain(q, all); closed {
			return
		}
	}
}

func (bw *batchWriter) drain(q *writeQueue, all bool) bool {
	for {
		batch, closed := q.take(bw.batchSize, all)
		if len(batch) == 0 {
			return closed
		}
		bw.queued.Add(-int64(len(batch)))
		bw.flush(batch)
	}
}

func (bw *batchWriter) flush(batch []checkpersist.Result) {
	if len(batch) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
	defer cancel()
	if _, err := bw.persister.Apply(ctx, batch); err != nil {
		slog.Error("batch writer: failed to persist checks", "count", len(batch), "error", err)
	}
}
