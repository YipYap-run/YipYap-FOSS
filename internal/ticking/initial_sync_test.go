package ticking

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
)

type unavailableMonitors struct {
	store.MonitorStore
	failures *atomic.Int32
}

func (m unavailableMonitors) ListEnabledPage(ctx context.Context, afterID string, limit int) ([]*domain.Monitor, error) {
	if m.failures.Add(-1) >= 0 {
		return nil, errors.New("database starting")
	}
	return m.MonitorStore.ListEnabledPage(ctx, afterID, limit)
}

type startingStore struct {
	*sqlite.SQLiteStore
	failures *atomic.Int32
}

func (s startingStore) Monitors() store.MonitorStore {
	return unavailableMonitors{MonitorStore: s.SQLiteStore.Monitors(), failures: s.failures}
}

func TestInitialLoadFailureIsRetriedQuickly(t *testing.T) {
	db, orgID := setupStore(t)
	m := storedMonitor(t, db, orgID, epochStart)
	failures := &atomic.Int32{}
	failures.Store(3)
	s := NewScheduler(SchedulerConfig{
		DB:            startingStore{SQLiteStore: db, failures: failures},
		Dispatch:      newCountingDispatcher(),
		PollEvery:     time.Hour,
		SyncRetryBase: 10 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run returned %v", err)
		}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for s.entry(m.ID) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("monitor not loaded 5s after three failed loads (failures left %d)", failures.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestInitialLoadRetryStopsOnCancel(t *testing.T) {
	db, _ := setupStore(t)
	failures := &atomic.Int32{}
	failures.Store(1 << 30)
	s := NewScheduler(SchedulerConfig{
		DB:            startingStore{SQLiteStore: db, failures: failures},
		Dispatch:      newCountingDispatcher(),
		SyncRetryBase: time.Hour,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop while waiting to retry the initial load")
	}
}
