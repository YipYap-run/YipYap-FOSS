package checkpersist

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

const (
	recentLen           = 20
	statusTimePrecision = time.Millisecond
)

type Result struct {
	Check  domain.MonitorCheck
	OrgID  string
	Type   domain.MonitorType
	Source string
}

type Evaluator interface {
	Evaluate(prev *domain.MonitorStatus, r Result) (next domain.MonitorStatus, history bool)
}

type SameTimeRestater interface {
	RestatesAtSameTime() bool
}

type ResultStater interface {
	StateOfResult(r Result) (domain.MonitorStatus, bool)
}

type HistoryWriter interface {
	CreateBatch(ctx context.Context, checks []*domain.MonitorCheck) error
}

type SingleSourceEvaluator struct{}

func (SingleSourceEvaluator) Evaluate(prev *domain.MonitorStatus, r Result) (domain.MonitorStatus, bool) {
	checkedAt := r.Check.CheckedAt.UTC().Truncate(statusTimePrecision)
	if prev != nil && !checkedAt.After(prev.LastCheckedAt) {
		return *prev, true
	}
	next := domain.MonitorStatus{
		MonitorID:     r.Check.MonitorID,
		OrgID:         r.OrgID,
		Status:        r.Check.Status,
		LatencyMS:     r.Check.LatencyMS,
		StatusCode:    r.Check.StatusCode,
		Error:         r.Check.Error,
		LastCheckedAt: checkedAt,
		StatusSince:   checkedAt,
		Recent:        string(recentChar(r.Check.Status)),
	}
	if prev != nil {
		next.Recent = PrependRecent(prev.Recent, r.Check.Status)
		next.LastPingAt = prev.LastPingAt
		if prev.Status == r.Check.Status {
			next.StatusSince = prev.StatusSince
		}
	}
	return next, false
}

func (SingleSourceEvaluator) StateOfResult(r Result) (domain.MonitorStatus, bool) {
	return stateOfResult(r), true
}

func stateOfResult(r Result) domain.MonitorStatus {
	checkedAt := r.Check.CheckedAt.UTC().Truncate(statusTimePrecision)
	return domain.MonitorStatus{
		MonitorID:     r.Check.MonitorID,
		OrgID:         r.OrgID,
		Status:        r.Check.Status,
		LatencyMS:     r.Check.LatencyMS,
		StatusCode:    r.Check.StatusCode,
		Error:         r.Check.Error,
		LastCheckedAt: checkedAt,
		StatusSince:   checkedAt,
	}
}

func PrependRecent(recent string, status domain.CheckStatus) string {
	out := string(recentChar(status)) + recent
	if len(out) > recentLen {
		out = out[:recentLen]
	}
	return out
}

func recentChar(status domain.CheckStatus) byte {
	switch status {
	case domain.StatusDown:
		return 'd'
	case domain.StatusDegraded:
		return 'g'
	default:
		return 'u'
	}
}

type HistoryRecord struct {
	Check  domain.MonitorCheck
	OrgID  string
	Source string
}

type EvaluatedHistoryWriter interface {
	WriteHistory(ctx context.Context, records []HistoryRecord, states []domain.MonitorStatus) error
}

type TransitionPublisher interface {
	PublishTransitions(ctx context.Context, transitions []Transition) error
}

type checkBatchHistory struct {
	checks HistoryWriter
}

func (h checkBatchHistory) WriteHistory(ctx context.Context, records []HistoryRecord, _ []domain.MonitorStatus) error {
	checks := make([]*domain.MonitorCheck, len(records))
	for i := range records {
		checks[i] = &records[i].Check
	}
	return h.checks.CreateBatch(ctx, checks)
}

type Persister struct {
	statuses               store.MonitorStatusStore
	history                EvaluatedHistoryWriter
	retryHistoryPerMonitor bool
	historyAfterStatus     bool
	eval                   Evaluator
	sink                   TransitionSink
	gate                   TransitionPublisher
	cache                  *statusCache
	unwritten              *unwrittenStates
	now                    func() time.Time
}

func New(st store.MonitorStatusStore, hist HistoryWriter, ev Evaluator, sink TransitionSink) *Persister {
	p := NewWithHistory(st, checkBatchHistory{checks: hist}, ev, sink)
	p.retryHistoryPerMonitor = true
	return p
}

func NewWithHistory(st store.MonitorStatusStore, hist EvaluatedHistoryWriter, ev Evaluator, sink TransitionSink) *Persister {
	if ev == nil {
		ev = SingleSourceEvaluator{}
	}
	if sink == nil {
		sink = NopSink{}
	}
	return &Persister{
		statuses:  st,
		history:   hist,
		eval:      ev,
		sink:      sink,
		cache:     newStatusCache(defaultCacheCap),
		unwritten: newUnwrittenStates(defaultUnwrittenStatesCap),
		now:       func() time.Time { return time.Now().UTC() },
	}
}

func (p *Persister) PublishTransitionsBeforeStatus(gate TransitionPublisher) {
	p.gate = gate
}

func (p *Persister) WriteHistoryAfterStatus() {
	p.historyAfterStatus = true
}

type HistoryWriteError struct {
	Err error
}

func (e *HistoryWriteError) Error() string { return e.Err.Error() }

func (e *HistoryWriteError) Unwrap() error { return e.Err }

func (p *Persister) Forget(monitorID string) {
	p.cache.forget(monitorID)
}

func (p *Persister) ForgetWhere(match func(monitorID string) bool) {
	p.cache.forgetWhere(match)
}

type monitorBatch struct {
	monitorID string
	results   []Result
}

type monitorPlan struct {
	monitorID   string
	records     []HistoryRecord
	states      []domain.MonitorStatus
	stateKeys   []stateKey
	status      *domain.MonitorStatus
	transitions []Transition
}

func (pl *monitorPlan) addState(state domain.MonitorStatus, r Result) {
	pl.states = append(pl.states, state)
	pl.stateKeys = append(pl.stateKeys, keyOf(r.Check.MonitorID, r.Check.CheckedAt))
}

func unwrittenOf(plans []monitorPlan) map[stateKey]domain.MonitorStatus {
	out := map[stateKey]domain.MonitorStatus{}
	for _, pl := range plans {
		for i, key := range pl.stateKeys {
			out[key] = pl.states[i]
		}
	}
	return out
}

func (p *Persister) Apply(ctx context.Context, results []Result) ([]Transition, error) {
	if len(results) == 0 {
		return nil, nil
	}
	batches := groupByMonitor(results)
	since := p.cache.snapshot(monitorIDsOf(batches))
	prevs, err := p.previousStatuses(ctx, batches, since)
	if err != nil {
		return nil, err
	}
	plans := p.evaluate(batches, prevs)
	announced := p.unwritten.announcedAmong(plans)
	written, failErr := p.persist(ctx, plans)
	var transitions []Transition
	for _, pl := range written {
		if pl.status != nil {
			p.cache.putUnlessForgotten(pl.status, since)
		}
		transitions = append(transitions, pl.transitions...)
	}
	for _, t := range transitions {
		p.sink.Transitioned(ctx, t)
	}
	p.announceChecks(ctx, written, announced)
	p.trackAnnounced(written, failErr)
	return transitions, failErr
}

func (p *Persister) trackAnnounced(written []monitorPlan, failErr error) {
	var historyErr *HistoryWriteError
	switch {
	case errors.As(failErr, &historyErr):
		p.unwritten.markAnnounced(written)
	case failErr == nil:
		p.unwritten.clearAnnounced(written)
	}
}

func (p *Persister) announceChecks(ctx context.Context, written []monitorPlan, announced map[stateKey]bool) {
	checks, ok := p.sink.(CheckSink)
	if !ok {
		return
	}
	for _, pl := range written {
		for _, r := range pl.records {
			if !announced[keyOf(r.Check.MonitorID, r.Check.CheckedAt)] {
				checks.Checked(ctx, r.Check)
			}
		}
	}
}

type PartialWriteError struct {
	MonitorIDs []string
	Err        error
}

func (e *PartialWriteError) Error() string {
	return fmt.Sprintf("persist monitors %s: %v", strings.Join(e.MonitorIDs, ","), e.Err)
}

func (e *PartialWriteError) Unwrap() error { return e.Err }

type isolatedFailures struct {
	monitorIDs []string
	errs       []error
}

func (f *isolatedFailures) add(other isolatedFailures) {
	f.monitorIDs = append(f.monitorIDs, other.monitorIDs...)
	f.errs = append(f.errs, other.errs...)
}

func (f isolatedFailures) err() error {
	if len(f.monitorIDs) == 0 {
		return nil
	}
	return &PartialWriteError{MonitorIDs: f.monitorIDs, Err: errors.Join(f.errs...)}
}

func (p *Persister) persist(ctx context.Context, plans []monitorPlan) ([]monitorPlan, error) {
	if p.historyAfterStatus {
		return p.persistStatusFirst(ctx, plans)
	}
	stored, failures, err := p.writeHistory(ctx, plans)
	if err != nil {
		return nil, err
	}
	if len(stored) == 0 {
		return nil, failures.err()
	}
	if err := p.publishTransitions(ctx, stored); err != nil {
		return nil, err
	}
	written, statusFailures := isolateFailures(stored, func(batch []monitorPlan) error {
		return p.writeStatuses(ctx, batch)
	})
	failures.add(statusFailures)
	return written, failures.err()
}

func (p *Persister) persistStatusFirst(ctx context.Context, plans []monitorPlan) ([]monitorPlan, error) {
	if err := p.publishTransitions(ctx, plans); err != nil {
		return nil, err
	}
	written, failures := isolateFailures(plans, func(batch []monitorPlan) error {
		return p.writeStatuses(ctx, batch)
	})
	if len(written) == 0 {
		return nil, failures.err()
	}
	records, states := historyOf(written)
	if err := p.history.WriteHistory(ctx, records, states); err != nil {
		p.unwritten.keep(unwrittenOf(written))
		return written, &HistoryWriteError{Err: fmt.Errorf("write check history: %w", err)}
	}
	p.unwritten.drop(unwrittenOf(written))
	return written, failures.err()
}

func (p *Persister) writeHistory(ctx context.Context, plans []monitorPlan) ([]monitorPlan, isolatedFailures, error) {
	write := func(batch []monitorPlan) error {
		records, states := historyOf(batch)
		if err := p.history.WriteHistory(ctx, records, states); err != nil {
			return fmt.Errorf("write check history: %w", err)
		}
		return nil
	}
	if !p.retryHistoryPerMonitor {
		if err := write(plans); err != nil {
			return nil, isolatedFailures{}, err
		}
		return plans, isolatedFailures{}, nil
	}
	written, failures := isolateFailures(plans, write)
	return written, failures, nil
}

func historyOf(plans []monitorPlan) ([]HistoryRecord, []domain.MonitorStatus) {
	var records []HistoryRecord
	var states []domain.MonitorStatus
	for _, pl := range plans {
		records = append(records, pl.records...)
		states = append(states, pl.states...)
	}
	return records, states
}

func (p *Persister) publishTransitions(ctx context.Context, plans []monitorPlan) error {
	if p.gate == nil {
		return nil
	}
	var transitions []Transition
	for _, pl := range plans {
		transitions = append(transitions, pl.transitions...)
	}
	if len(transitions) == 0 {
		return nil
	}
	if err := p.gate.PublishTransitions(ctx, transitions); err != nil {
		return fmt.Errorf("publish transitions: %w", err)
	}
	return nil
}

func isolateFailures(plans []monitorPlan, write func([]monitorPlan) error) ([]monitorPlan, isolatedFailures) {
	if write(plans) == nil {
		return plans, isolatedFailures{}
	}
	written := make([]monitorPlan, 0, len(plans))
	var failures isolatedFailures
	for _, pl := range plans {
		if err := write([]monitorPlan{pl}); err != nil {
			failures.monitorIDs = append(failures.monitorIDs, pl.monitorID)
			failures.errs = append(failures.errs, err)
			continue
		}
		written = append(written, pl)
	}
	return written, failures
}

func (p *Persister) writeStatuses(ctx context.Context, plans []monitorPlan) error {
	var statuses []*domain.MonitorStatus
	for _, pl := range plans {
		if pl.status != nil {
			statuses = append(statuses, pl.status)
		}
	}
	if len(statuses) == 0 {
		return nil
	}
	if err := p.upsertStatuses(ctx, statuses); err != nil {
		return fmt.Errorf("write monitor status: %w", err)
	}
	return nil
}

func (p *Persister) upsertStatuses(ctx context.Context, statuses []*domain.MonitorStatus) error {
	if r, ok := p.eval.(SameTimeRestater); ok && r.RestatesAtSameTime() {
		return p.statuses.UpsertBatchAllowingSameTime(ctx, statuses)
	}
	return p.statuses.UpsertBatch(ctx, statuses)
}

func monitorIDsOf(batches []monitorBatch) []string {
	ids := make([]string, len(batches))
	for i, b := range batches {
		ids[i] = b.monitorID
	}
	return ids
}

func groupByMonitor(results []Result) []monitorBatch {
	index := make(map[string]int)
	var batches []monitorBatch
	for _, r := range results {
		i, ok := index[r.Check.MonitorID]
		if !ok {
			i = len(batches)
			index[r.Check.MonitorID] = i
			batches = append(batches, monitorBatch{monitorID: r.Check.MonitorID})
		}
		batches[i].results = append(batches[i].results, r)
	}
	for _, b := range batches {
		slices.SortStableFunc(b.results, func(a, b Result) int {
			return a.Check.CheckedAt.Compare(b.Check.CheckedAt)
		})
	}
	return batches
}

func (p *Persister) previousStatuses(ctx context.Context, batches []monitorBatch, since cacheSnapshot) (map[string]*domain.MonitorStatus, error) {
	prevs := make(map[string]*domain.MonitorStatus, len(batches))
	var misses []string
	for _, b := range batches {
		if s, ok := p.cache.get(b.monitorID); ok {
			prevs[b.monitorID] = &s
			continue
		}
		misses = append(misses, b.monitorID)
	}
	if len(misses) == 0 {
		return prevs, nil
	}
	loaded, err := p.statuses.GetByMonitors(ctx, misses)
	if err != nil {
		return nil, fmt.Errorf("load monitor status: %w", err)
	}
	for id, s := range loaded {
		prevs[id] = s
		p.cache.putUnlessForgotten(s, since)
	}
	return prevs, nil
}

func (p *Persister) evaluate(batches []monitorBatch, prevs map[string]*domain.MonitorStatus) []monitorPlan {
	plans := make([]monitorPlan, 0, len(batches))
	now := p.now()
	for _, b := range batches {
		pl := monitorPlan{monitorID: b.monitorID}
		prev := prevs[b.monitorID]
		for _, r := range b.results {
			check := r.Check
			if check.ID == "" {
				check.ID = domain.CheckID(check.MonitorID, check.CheckedAt)
			}
			pl.records = append(pl.records, HistoryRecord{Check: check, OrgID: r.OrgID, Source: r.Source})
			next, historyOnly := p.eval.Evaluate(prev, r)
			if historyOnly {
				if state, ok := p.historyOnlyState(prev, r); ok {
					pl.addState(state, r)
				}
				continue
			}
			next.UpdatedAt = now
			pl.addState(next, r)
			if prev == nil || prev.Status != next.Status {
				pl.transitions = append(pl.transitions, newTransition(prev, check, next))
			}
			prev = &next
			pl.status = prev
		}
		plans = append(plans, pl)
	}
	return plans
}

func (p *Persister) historyOnlyState(prev *domain.MonitorStatus, r Result) (domain.MonitorStatus, bool) {
	if !p.historyAfterStatus {
		return domain.MonitorStatus{}, false
	}
	checkedAt := r.Check.CheckedAt.UTC().Truncate(statusTimePrecision)
	if state, ok := p.unwritten.get(keyOf(r.Check.MonitorID, r.Check.CheckedAt)); ok {
		return state, true
	}
	if stater, ok := p.eval.(ResultStater); ok {
		if state, ok := stater.StateOfResult(r); ok {
			return state, true
		}
	}
	if prev != nil && prev.LastCheckedAt.Equal(checkedAt) {
		return *prev, true
	}
	return domain.MonitorStatus{}, false
}

func newTransition(prev *domain.MonitorStatus, check domain.MonitorCheck, next domain.MonitorStatus) Transition {
	t := Transition{
		MonitorID: next.MonitorID,
		OrgID:     next.OrgID,
		To:        next.Status,
		Check:     check,
		Status:    next,
	}
	if prev != nil {
		t.From = prev.Status
	}
	return t
}
