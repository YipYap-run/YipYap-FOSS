package wiring

import (
	"context"

	"github.com/YipYap-run/YipYap-FOSS/internal/bus"
	"github.com/YipYap-run/YipYap-FOSS/internal/checker"
	"github.com/YipYap-run/YipYap-FOSS/internal/checkpersist"
	"github.com/YipYap-run/YipYap-FOSS/internal/config"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

type MonolithChecks struct {
	Scheduler *checker.Scheduler
	Live      *checkpersist.BusSink
	inProcess bool
}

func NewMonolithChecks(db store.Store, b bus.Bus, cfg *config.Config) *MonolithChecks {
	sched := checker.NewScheduler(db, b, checker.CheckerConfig{
		Workers:           cfg.CheckerWorkers,
		ChannelSize:       cfg.CheckerChannelSize,
		PriorityThreshold: cfg.CheckerPriorityThreshold,
		BatchSize:         cfg.CheckerBatchSize,
		BatchWriters:      cfg.CheckerBatchWriters,
	})
	live := checkpersist.NewBusSink(b, db.Monitors())
	sched.SetTransitionSink(live)
	return &MonolithChecks{Scheduler: sched, Live: live, inProcess: isInProcess(b)}
}

func isInProcess(b bus.Bus) bool {
	_, ok := b.(*bus.ChannelBus)
	return ok
}

func (m *MonolithChecks) SendChecksOnlyWhenWatched(watches func(monitorID string) bool) {
	if m.inProcess {
		m.Live.OnlyChecksWatchedBy(watches)
	}
}

func (m *MonolithChecks) Close() {
	m.Live.Close()
}

func (m *MonolithChecks) ApplyChange(ctx context.Context) func(domain.MonitorChangeKind, string) {
	return func(kind domain.MonitorChangeKind, monitorID string) {
		switch kind {
		case domain.MonitorDeleted:
			m.Scheduler.RemoveMonitor(monitorID)
		case domain.MonitorCreated:
			m.Scheduler.CreateMonitor(ctx, monitorID)
		default:
			m.Scheduler.ReloadMonitor(ctx, monitorID)
		}
	}
}
