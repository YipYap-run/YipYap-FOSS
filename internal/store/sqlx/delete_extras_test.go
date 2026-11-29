package sqlx

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

type failingExec struct{ Queryable }

func (failingExec) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, errors.New("no such table: legacy_extra")
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}

type cleanupFailingExec struct {
	Queryable
	keep []string
}

func (q cleanupFailingExec) ExecContext(_ context.Context, query string, _ ...any) (sql.Result, error) {
	for _, prefix := range q.keep {
		if strings.HasPrefix(query, prefix) {
			return driver.RowsAffected(1), nil
		}
	}
	return nil, errors.New("cleanup unavailable")
}

func TestMonitorDeleteLogsEveryFailedCleanup(t *testing.T) {
	logs := captureLogs(t)
	q := cleanupFailingExec{keep: []string{"DELETE FROM alerts WHERE", "DELETE FROM monitors WHERE"}}
	if err := NewMonitorStore(q, nil, false, Dialect{}).Delete(context.Background(), "m1"); err != nil {
		t.Fatalf("delete failed on cleanup errors: %v", err)
	}
	for _, stmt := range append(append([]string{}, monitorAlertCleanup...), monitorDeleteExtras...) {
		if !strings.Contains(logs.String(), stmt) {
			t.Errorf("cleanup failure not logged: %s", stmt)
		}
	}
}

func TestOrgDeleteLogsEveryFailedCleanup(t *testing.T) {
	logs := captureLogs(t)
	q := cleanupFailingExec{keep: []string{"DELETE FROM orgs WHERE"}}
	if err := NewOrgStore(q, Dialect{}).Delete(context.Background(), "o1"); err != nil {
		t.Fatalf("delete failed on cleanup errors: %v", err)
	}
	for _, stmt := range append(append([]string{}, orgAlertCleanup...), "DELETE FROM monitors WHERE org_id = ?", "DELETE FROM users WHERE org_id = ?") {
		if !strings.Contains(logs.String(), stmt) {
			t.Errorf("cleanup failure not logged: %s", stmt)
		}
	}
}

func TestDeleteExtrasLogFailures(t *testing.T) {
	logs := captureLogs(t)

	runDeleteExtras(context.Background(), failingExec{}, []string{"DELETE FROM legacy_extra WHERE monitor_id = ?"}, "monitor", "m1")
	out := logs.String()
	if !strings.Contains(out, "legacy_extra") || !strings.Contains(out, "m1") || !strings.Contains(out, "level=WARN") {
		t.Fatalf("delete extra failure not logged: %q", out)
	}
}
