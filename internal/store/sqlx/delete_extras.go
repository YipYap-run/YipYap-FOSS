package sqlx

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

// Extra cleanup statements for tables that only edition-specific features
// write and that neither carry a foreign key to their parent nor sit in the
// generic org_id table list. Build-tagged files append to these from init.
// Each statement takes the deleted org or monitor id as its only argument.
var (
	// orgDeleteExtras run at the start of OrgStore.Delete.
	orgDeleteExtras = []string{
		`DELETE FROM monitor_checks WHERE monitor_id IN (SELECT id FROM monitors WHERE org_id = ?)`,
	}
	// monitorDeleteExtras run in MonitorStore.Delete before its alerts go.
	monitorDeleteExtras = []string{
		`DELETE FROM monitor_checks WHERE monitor_id = ?`,
	}
)

var (
	orgAlertCleanup = []string{
		`DELETE FROM alert_status_page_refs WHERE alert_id IN (SELECT id FROM alerts WHERE org_id = ?)`,
	}
	monitorAlertCleanup = []string{
		`DELETE FROM alert_status_page_refs WHERE alert_id IN (SELECT id FROM alerts WHERE monitor_id = ?)`,
		`DELETE FROM alert_remediations WHERE alert_id IN (SELECT id FROM alerts WHERE monitor_id = ?)`,
		`DELETE FROM alert_suppressions WHERE monitor_id = ?`,
		`DELETE FROM alert_suppressions WHERE alert_id IN (SELECT id FROM alerts WHERE monitor_id = ?)`,
	}
)

func orgTableDeletes(tables []string) []string {
	stmts := make([]string, len(tables))
	for i, table := range tables {
		stmts[i] = `DELETE FROM ` + table + ` WHERE org_id = ?`
	}
	return stmts
}

type DeleteRecorder func(ctx context.Context, state store.JobStateStore, id string) error

type deleteRecorders struct {
	mu        sync.RWMutex
	recorders []*DeleteRecorder
}

var (
	monitorDeleteRecorders deleteRecorders
	orgDeleteRecorders     deleteRecorders
)

func RecordInMonitorDelete(fn DeleteRecorder) (unregister func()) {
	return monitorDeleteRecorders.add(fn)
}

func RecordInOrgDelete(fn DeleteRecorder) (unregister func()) {
	return orgDeleteRecorders.add(fn)
}

func (r *deleteRecorders) add(fn DeleteRecorder) func() {
	entry := &fn
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recorders = append(r.recorders, entry)
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.recorders = slices.DeleteFunc(r.recorders, func(registered *DeleteRecorder) bool { return registered == entry })
	}
}

func (r *deleteRecorders) record(ctx context.Context, q Queryable, d Dialect, id string) error {
	r.mu.RLock()
	registered := slices.Clone(r.recorders)
	r.mu.RUnlock()
	if len(registered) == 0 {
		return nil
	}
	state := NewJobStateStore(q, d)
	for _, fn := range registered {
		if err := (*fn)(ctx, state, id); err != nil {
			return fmt.Errorf("record delete of %s: %w", id, err)
		}
	}
	return nil
}

type deleteHook struct {
	fn func(ctx context.Context, id string)
}

type deleteHooks struct {
	mu    sync.RWMutex
	hooks []*deleteHook
}

var (
	afterMonitorDelete deleteHooks
	afterOrgDelete     deleteHooks
)

func RegisterAfterMonitorDelete(fn func(ctx context.Context, id string)) (unregister func()) {
	return afterMonitorDelete.add(fn)
}

func RegisterAfterOrgDelete(fn func(ctx context.Context, id string)) (unregister func()) {
	return afterOrgDelete.add(fn)
}

func (h *deleteHooks) add(fn func(ctx context.Context, id string)) func() {
	hook := &deleteHook{fn: fn}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hooks = append(h.hooks, hook)
	return func() { h.remove(hook) }
}

func (h *deleteHooks) remove(hook *deleteHook) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hooks = slices.DeleteFunc(h.hooks, func(registered *deleteHook) bool { return registered == hook })
}

func (h *deleteHooks) snapshot() []*deleteHook {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return slices.Clone(h.hooks)
}

func (h *deleteHooks) readyFor(q Queryable) error {
	if len(h.snapshot()) == 0 {
		return nil
	}
	return canRunAfterCommit(q)
}

func runDeleteHooksAfterCommit(ctx context.Context, q Queryable, hooks *deleteHooks, id string) error {
	registered := hooks.snapshot()
	if len(registered) == 0 {
		return nil
	}
	return afterCommit(q, func() {
		for _, hook := range registered {
			hook.fn(ctx, id)
		}
	})
}

func runDeleteExtras(ctx context.Context, q Queryable, stmts []string, kind, id string) {
	for _, stmt := range stmts {
		if _, err := q.ExecContext(ctx, stmt, id); err != nil {
			slog.Warn("delete cleanup statement failed", "kind", kind, "id", id, "statement", stmt, "error", err)
		}
	}
}
