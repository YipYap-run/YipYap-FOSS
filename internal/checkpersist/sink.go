package checkpersist

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/bus"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

type Transition struct {
	MonitorID, OrgID string
	From, To         domain.CheckStatus
	Check            domain.MonitorCheck
	Status           domain.MonitorStatus
}

type TransitionSink interface {
	Transitioned(ctx context.Context, t Transition)
}

type CheckSink interface {
	Checked(ctx context.Context, check domain.MonitorCheck)
}

type NopSink struct{}

func (NopSink) Transitioned(context.Context, Transition) {}

type FrameExtension func(t Transition) (key string, val any)

var (
	frameExtensionsMu sync.RWMutex
	frameExtensions   []FrameExtension
)

func RegisterFrameExtension(ext FrameExtension) {
	frameExtensionsMu.Lock()
	defer frameExtensionsMu.Unlock()
	frameExtensions = append(frameExtensions, ext)
}

func extensionsFor(t Transition) map[string]any {
	frameExtensionsMu.RLock()
	defer frameExtensionsMu.RUnlock()
	ext := make(map[string]any, len(frameExtensions))
	for _, fn := range frameExtensions {
		if key, val := fn(t); key != "" {
			ext[key] = val
		}
	}
	return ext
}

type Summary struct {
	Up       int `json:"up"`
	Down     int `json:"down"`
	Degraded int `json:"degraded"`
	Unknown  int `json:"unknown"`
	Total    int `json:"total"`
	Enabled  int `json:"enabled"`
}

type MonitorFrame struct {
	Type        string             `json:"type"`
	MonitorID   string             `json:"monitor_id"`
	Status      domain.CheckStatus `json:"status"`
	StatusSince time.Time          `json:"status_since"`
	LatencyMS   int                `json:"latency_ms"`
	Recent      string             `json:"recent"`
	Summary     *Summary           `json:"summary,omitempty"`
	Ext         map[string]any     `json:"ext"`
}

type SummaryFrame struct {
	Type    string   `json:"type"`
	Summary *Summary `json:"summary"`
}

type CheckFrame struct {
	Type      string              `json:"type"`
	MonitorID string              `json:"monitor_id"`
	Check     domain.MonitorCheck `json:"check"`
}

type SummaryCounter interface {
	CountByOrg(ctx context.Context, orgID string) (total, enabled int, err error)
	CountEnabledByStatus(ctx context.Context, orgID string) (map[domain.CheckStatus]int, error)
}

const (
	defaultSummaryEvery = time.Second
	summaryQueryTimeout = 5 * time.Second
	maxRetryIntervals   = 30
)

type BusSink struct {
	bus          bus.Bus
	counts       SummaryCounter
	watching     func(monitorID string) bool
	summaryEvery time.Duration

	mu          sync.Mutex
	pending     map[string]struct{}
	lastSummary map[string]time.Time
	failures    map[string]int

	runCtx    context.Context
	stopQuery context.CancelFunc

	wake      chan struct{}
	quit      chan struct{}
	done      chan struct{}
	started   atomic.Bool
	startOnce sync.Once
	closeOnce sync.Once
}

func NewBusSink(b bus.Bus, counts SummaryCounter) *BusSink {
	runCtx, stopQuery := context.WithCancel(context.Background())
	return &BusSink{
		runCtx:       runCtx,
		stopQuery:    stopQuery,
		bus:          b,
		counts:       counts,
		summaryEvery: defaultSummaryEvery,
		pending:      make(map[string]struct{}),
		lastSummary:  make(map[string]time.Time),
		failures:     make(map[string]int),
		wake:         make(chan struct{}, 1),
		quit:         make(chan struct{}),
		done:         make(chan struct{}),
	}
}

func (s *BusSink) OnlyChecksWatchedBy(watching func(monitorID string) bool) {
	s.watching = watching
}

func (s *BusSink) Close() {
	s.closeOnce.Do(func() {
		s.startOnce.Do(func() {})
		close(s.quit)
		s.stopQuery()
		if s.started.Load() {
			<-s.done
		}
	})
}

func (s *BusSink) Checked(ctx context.Context, check domain.MonitorCheck) {
	if s.watching != nil && !s.watching(check.MonitorID) {
		return
	}
	s.publish(ctx, bus.CheckBroadcastSubject(check.MonitorID), CheckFrame{Type: "check", MonitorID: check.MonitorID, Check: check})
}

func (s *BusSink) Transitioned(ctx context.Context, t Transition) {
	s.publishMonitor(ctx, t, nil)
	s.queueSummary(t.OrgID)
}

func (s *BusSink) SummaryChanged(orgID string) {
	s.queueSummary(orgID)
}

func (s *BusSink) queueSummary(orgID string) {
	s.startOnce.Do(func() {
		s.started.Store(true)
		go s.runSummaries()
	})
	s.mu.Lock()
	s.pending[orgID] = struct{}{}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *BusSink) runSummaries() {
	defer close(s.done)
	timer := time.NewTimer(s.summaryEvery)
	timer.Stop()
	defer timer.Stop()
	for {
		select {
		case <-s.quit:
			return
		case <-s.wake:
		case <-timer.C:
		}
		due, wait := s.takeDue(time.Now())
		if !s.publishSummaries(due) {
			return
		}
		if wait > 0 {
			timer.Reset(wait)
		}
	}
}

func (s *BusSink) takeDue(now time.Time) ([]string, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var due []string
	var wait time.Duration
	for orgID := range s.pending {
		remaining := s.lastSummary[orgID].Add(s.summaryEvery).Sub(now)
		if remaining <= 0 {
			due = append(due, orgID)
			delete(s.pending, orgID)
			s.lastSummary[orgID] = now
			continue
		}
		if wait == 0 || remaining < wait {
			wait = remaining
		}
	}
	return due, wait
}

func (s *BusSink) publishSummaries(due []string) bool {
	for _, orgID := range due {
		select {
		case <-s.quit:
			return false
		default:
		}
		ctx, cancel := context.WithTimeout(s.runCtx, summaryQueryTimeout)
		if summary := s.summarize(ctx, orgID); summary != nil {
			s.forgetFailures(orgID)
			s.publish(ctx, bus.MonitorBroadcastSubject(orgID), SummaryFrame{Type: "monitor", Summary: summary})
		} else {
			s.retrySummary(orgID)
		}
		cancel()
	}
	return true
}

func (s *BusSink) summarize(ctx context.Context, orgID string) *Summary {
	total, enabled, err := s.counts.CountByOrg(ctx, orgID)
	if err != nil {
		slog.Debug("live push: count monitors", "org_id", orgID, "error", err)
		return nil
	}
	byStatus, err := s.counts.CountEnabledByStatus(ctx, orgID)
	if err != nil {
		slog.Debug("live push: count monitor status", "org_id", orgID, "error", err)
		return nil
	}
	return &Summary{
		Up:       byStatus[domain.StatusUp],
		Down:     byStatus[domain.StatusDown],
		Degraded: byStatus[domain.StatusDegraded],
		Unknown:  byStatus[store.UnknownMonitorStatus],
		Total:    total,
		Enabled:  enabled,
	}
}

func (s *BusSink) forgetFailures(orgID string) {
	s.mu.Lock()
	delete(s.failures, orgID)
	s.mu.Unlock()
}

func (s *BusSink) retrySummary(orgID string) {
	select {
	case <-s.quit:
		return
	default:
	}
	s.mu.Lock()
	s.failures[orgID]++
	backoff := min(s.summaryEvery<<min(s.failures[orgID], 10), maxRetryIntervals*s.summaryEvery)
	s.lastSummary[orgID] = time.Now().Add(backoff - s.summaryEvery)
	s.mu.Unlock()
	s.queueSummary(orgID)
}

func (s *BusSink) publishMonitor(ctx context.Context, t Transition, summary *Summary) {
	s.publish(ctx, bus.MonitorBroadcastSubject(t.OrgID), MonitorFrame{
		Type:        "monitor",
		MonitorID:   t.MonitorID,
		Status:      t.Status.Status,
		StatusSince: t.Status.StatusSince,
		LatencyMS:   t.Status.LatencyMS,
		Recent:      t.Status.Recent,
		Summary:     summary,
		Ext:         extensionsFor(t),
	})
}

func (s *BusSink) publish(ctx context.Context, subject string, frame any) {
	data, err := json.Marshal(frame)
	if err != nil {
		return
	}
	if err := s.bus.Publish(ctx, subject, data); err != nil {
		slog.Debug("live push: publish", "subject", subject, "error", err)
	}
}
