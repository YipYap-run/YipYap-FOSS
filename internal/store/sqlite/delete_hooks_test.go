package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlx"
)

type deletedIDs struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (d *deletedIDs) record(_ context.Context, id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ids[id] = true
}

func (d *deletedIDs) has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ids[id]
}

func TestAfterMonitorDeleteHookRuns(t *testing.T) {
	seen := &deletedIDs{ids: map[string]bool{}}
	t.Cleanup(sqlx.RegisterAfterMonitorDelete(seen.record))

	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	mon := createTestMonitor(t, s, org.ID)

	if err := s.Monitors().Delete(ctx, "missing-monitor"); err == nil {
		t.Fatal("deleting a missing monitor succeeded")
	}
	if seen.has("missing-monitor") {
		t.Fatal("hook ran for a delete that failed")
	}

	if err := s.Monitors().Delete(ctx, mon.ID); err != nil {
		t.Fatalf("delete monitor: %v", err)
	}
	if !seen.has(mon.ID) {
		t.Fatal("hook did not run after monitor delete")
	}
}

func TestAfterOrgDeleteHookRuns(t *testing.T) {
	seen := &deletedIDs{ids: map[string]bool{}}
	t.Cleanup(sqlx.RegisterAfterOrgDelete(seen.record))

	s := setupTestDB(t)
	org := createTestOrg(t, s)

	if err := s.Orgs().Delete(context.Background(), org.ID); err != nil {
		t.Fatalf("delete org: %v", err)
	}
	if !seen.has(org.ID) {
		t.Fatal("hook did not run after org delete")
	}
}

func TestDeleteHookWaitsForTheTransaction(t *testing.T) {
	seen := &deletedIDs{ids: map[string]bool{}}
	t.Cleanup(sqlx.RegisterAfterMonitorDelete(seen.record))

	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	kept := createTestMonitor(t, s, org.ID)
	deleted := createTestMonitor(t, s, org.ID)

	rollback := errors.New("roll back")
	err := s.Tx(ctx, func(tx store.Store) error {
		if err := tx.Monitors().Delete(ctx, kept.ID); err != nil {
			return err
		}
		if seen.has(kept.ID) {
			t.Error("hook ran before the transaction ended")
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("tx err %v, want the rollback", err)
	}
	if seen.has(kept.ID) {
		t.Fatal("hook ran for a delete that was rolled back")
	}
	if _, err := s.Monitors().GetByID(ctx, kept.ID); err != nil {
		t.Fatalf("rolled back monitor missing: %v", err)
	}

	err = s.Tx(ctx, func(tx store.Store) error {
		if err := tx.Monitors().Delete(ctx, deleted.ID); err != nil {
			return err
		}
		if seen.has(deleted.ID) {
			t.Error("hook ran before commit")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !seen.has(deleted.ID) {
		t.Fatal("hook did not run after commit")
	}
}

func TestUnregisteredDeleteHookStopsRunning(t *testing.T) {
	seen := &deletedIDs{ids: map[string]bool{}}
	unregister := sqlx.RegisterAfterOrgDelete(seen.record)
	unregister()

	s := setupTestDB(t)
	org := createTestOrg(t, s)
	if err := s.Orgs().Delete(context.Background(), org.ID); err != nil {
		t.Fatal(err)
	}
	if seen.has(org.ID) {
		t.Fatal("unregistered hook still ran")
	}
}

func TestDeleteRecorderWritesInTheDeleteTransaction(t *testing.T) {
	failFor := ""
	t.Cleanup(sqlx.RecordInMonitorDelete(func(ctx context.Context, state store.JobStateStore, id string) error {
		if id == failFor {
			return errors.New("queue unavailable")
		}
		return state.Set(ctx, "deleted:"+id, "1")
	}))
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	recorded := func(id string) bool {
		_, err := s.JobState().Get(ctx, "deleted:"+id)
		return err == nil
	}

	rolledBack := createTestMonitor(t, s, org.ID)
	rollback := errors.New("roll back")
	if err := s.Tx(ctx, func(tx store.Store) error {
		if err := tx.Monitors().Delete(ctx, rolledBack.ID); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatalf("tx err %v, want the rollback", err)
	}
	if recorded(rolledBack.ID) {
		t.Fatal("a rolled back delete left its record")
	}

	deleted := createTestMonitor(t, s, org.ID)
	if err := s.Monitors().Delete(ctx, deleted.ID); err != nil {
		t.Fatal(err)
	}
	if !recorded(deleted.ID) {
		t.Fatal("a committed delete has no record")
	}

	kept := createTestMonitor(t, s, org.ID)
	failFor = kept.ID
	if err := s.Monitors().Delete(ctx, kept.ID); err == nil {
		t.Fatal("delete succeeded although its record could not be written")
	}
	if _, err := s.Monitors().GetByID(ctx, kept.ID); err != nil {
		t.Fatalf("monitor gone although its delete record failed: %v", err)
	}
}

func TestOrgDeleteRecorderRuns(t *testing.T) {
	var seen []string
	t.Cleanup(sqlx.RecordInOrgDelete(func(ctx context.Context, state store.JobStateStore, id string) error {
		seen = append(seen, id)
		return state.Set(ctx, "deleted-org:"+id, "1")
	}))
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	if err := s.Orgs().Delete(ctx, org.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.JobState().Get(ctx, "deleted-org:"+org.ID); err != nil || len(seen) != 1 {
		t.Fatalf("org delete record %v, seen %v", err, seen)
	}
}

func TestStoreTransactionsCanHoldAfterCommitWork(t *testing.T) {
	s := setupTestDB(t)
	err := s.Tx(context.Background(), func(tx store.Store) error {
		if _, ok := tx.(*SQLiteStore).q.(*sqlx.Tx); !ok {
			t.Fatalf("Store.Tx runs on %T, want *sqlx.Tx so after-commit hooks wait for the commit", tx.(*SQLiteStore).q)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDeleteOnAnUntrackedTransactionRefusesToRunHooksEarly(t *testing.T) {
	seen := &deletedIDs{ids: map[string]bool{}}
	t.Cleanup(sqlx.RegisterAfterMonitorDelete(seen.record))
	s := setupTestDB(t)
	ctx := context.Background()
	mon := createTestMonitor(t, s, createTestOrg(t, s).ID)

	raw, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = sqlx.NewMonitorStore(raw, nil, false, dialect).Delete(ctx, mon.ID)
	_ = raw.Rollback()
	if !errors.Is(err, sqlx.ErrUntrackedTransaction) {
		t.Fatalf("delete on a raw transaction: %v, want ErrUntrackedTransaction", err)
	}
	if seen.has(mon.ID) {
		t.Fatal("hook ran inside a transaction that was never committed")
	}
	if _, err := s.Monitors().GetByID(ctx, mon.ID); err != nil {
		t.Fatalf("monitor gone after the refused delete: %v", err)
	}
}

func TestOrgDeleteStopsBeforeRemovingAnythingWhenItsRecordFails(t *testing.T) {
	t.Cleanup(sqlx.RecordInOrgDelete(func(context.Context, store.JobStateStore, string) error {
		return errors.New("queue unavailable")
	}))
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	mon := createTestMonitor(t, s, org.ID)

	if err := s.Orgs().Delete(ctx, org.ID); err == nil {
		t.Fatal("org delete succeeded although its record could not be written")
	}
	if _, err := s.Orgs().GetByID(ctx, org.ID); err != nil {
		t.Fatalf("org gone after a failed record: %v", err)
	}
	if _, err := s.Monitors().GetByID(ctx, mon.ID); err != nil {
		t.Fatalf("monitor gone after a failed record: %v", err)
	}
}

type failingOrgRowDelete struct {
	sqlx.Queryable
}

func (q failingOrgRowDelete) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.HasPrefix(query, "DELETE FROM orgs WHERE") {
		return nil, errors.New("connection lost")
	}
	return q.Queryable.ExecContext(ctx, query, args...)
}

func (q failingOrgRowDelete) Unwrap() sqlx.Queryable { return q.Queryable }

func TestOrgDeleteFailingMidwayKeepsItsRecord(t *testing.T) {
	t.Cleanup(sqlx.RecordInOrgDelete(func(ctx context.Context, state store.JobStateStore, id string) error {
		return state.Set(ctx, "purge-org:"+id, "1")
	}))
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	mon := createTestMonitor(t, s, org.ID)

	if err := sqlx.NewOrgStore(failingOrgRowDelete{Queryable: s.db}, dialect).Delete(ctx, org.ID); err == nil {
		t.Fatal("org delete succeeded although its last statement failed")
	}
	if _, err := s.Monitors().GetByID(ctx, mon.ID); err == nil {
		t.Fatal("the org's monitors were not deleted before the failing statement")
	}
	if _, err := s.JobState().Get(ctx, "purge-org:"+org.ID); err != nil {
		t.Fatalf("org record missing after a delete that failed midway: %v", err)
	}
	if err := s.Orgs().Delete(ctx, org.ID); err != nil {
		t.Fatalf("retried delete: %v", err)
	}
	if _, err := s.Orgs().GetByID(ctx, org.ID); err == nil {
		t.Fatal("org still present after the retried delete")
	}
}
