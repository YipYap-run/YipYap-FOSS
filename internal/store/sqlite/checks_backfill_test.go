package sqlite

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlx"
)

func walkBackfill(t *testing.T, checks *sqlx.CheckStore, since time.Time, limit int) []string {
	t.Helper()
	var ids []string
	var cursor sqlx.BackfillCursor
	for {
		batch, err := checks.ListChecksAfter(context.Background(), cursor, since, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch) == 0 {
			return ids
		}
		for _, c := range batch {
			ids = append(ids, c.ID)
		}
		last := batch[len(batch)-1]
		cursor = sqlx.BackfillCursor{MonitorID: last.MonitorID, CheckedAt: last.CheckedAt, ID: last.ID}
	}
}

func TestListChecksAfterPathsAgree(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	for m := 0; m < 5; m++ {
		mon := createTestMonitor(t, s, org.ID)
		rows := make([]*domain.MonitorCheck, 0, 40)
		for i := 0; i < 40; i++ {
			at := base.Add(time.Duration(i) * time.Second)
			rows = append(rows, &domain.MonitorCheck{ID: domain.CheckID(mon.ID, at), MonitorID: mon.ID, Status: domain.StatusUp, CheckedAt: at})
		}
		if err := s.Checks().CreateBatch(ctx, rows); err != nil {
			t.Fatal(err)
		}
	}
	ordered := sqlx.NewCheckStore(s.q, s.db, false, dialect)
	perMonitor := sqlx.NewCheckStore(s.q, s.db, true, dialect)

	for _, since := range []time.Time{{}, base.Add(10 * time.Second)} {
		for _, limit := range []int{7, 40, 1000} {
			want := walkBackfill(t, ordered, since, limit)
			got := walkBackfill(t, perMonitor, since, limit)
			if len(want) == 0 || len(got) != len(want) {
				t.Fatalf("since %v limit %d: got %d ids, want %d", since, limit, len(got), len(want))
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("since %v limit %d: id %d differs: %s vs %s", since, limit, i, got[i], want[i])
				}
			}
		}
	}
}

func addBackfillChecks(t *testing.T, s *SQLiteStore, monitorID string, base time.Time, n int) []string {
	t.Helper()
	rows := make([]*domain.MonitorCheck, 0, n)
	ids := make([]string, 0, n)
	for i := range n {
		at := base.Add(time.Duration(i) * time.Second)
		id := domain.CheckID(monitorID, at)
		rows = append(rows, &domain.MonitorCheck{ID: id, MonitorID: monitorID, Status: domain.StatusUp, CheckedAt: at})
		ids = append(ids, id)
	}
	if err := s.Checks().CreateBatch(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestPerMonitorBackfillSkipsEmptyAndOrphanedMonitors(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	var want []string
	for range 3 {
		createTestMonitor(t, s, org.ID)
		mon := createTestMonitor(t, s, org.ID)
		want = append(want, addBackfillChecks(t, s, mon.ID, base, 5)...)
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	addBackfillChecks(t, s, "zz-deleted-monitor", base, 3)
	if _, err := s.db.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}

	var checkQueries int
	observed := s.WithQueryObserver(func(q string) {
		if strings.Contains(q, "FROM monitor_checks WHERE monitor_id = ?") {
			checkQueries++
		}
	})
	perMonitor := sqlx.NewCheckStore(observed.q, observed.db, true, dialect)
	got := walkBackfill(t, perMonitor, time.Time{}, 4)
	slices.Sort(want)
	sorted := slices.Sorted(slices.Values(got))
	if !slices.Equal(sorted, want) || len(got) != len(want) {
		t.Fatalf("per-monitor walk returned %d ids, want the %d checks of existing monitors only", len(got), len(want))
	}
	if checkQueries > 7 {
		t.Fatalf("per-monitor walk ran %d check queries, want no query for the empty monitors", checkQueries)
	}
}

func TestPerMonitorBackfillResumesMidMonitor(t *testing.T) {
	s := setupTestDB(t)
	ctx := context.Background()
	org := createTestOrg(t, s)
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	first := createTestMonitor(t, s, org.ID)
	second := createTestMonitor(t, s, org.ID)
	if first.ID > second.ID {
		first, second = second, first
	}
	firstIDs := addBackfillChecks(t, s, first.ID, base, 6)
	secondIDs := addBackfillChecks(t, s, second.ID, base, 2)
	perMonitor := sqlx.NewCheckStore(s.q, s.db, true, dialect)
	resumeAt := base.Add(2 * time.Second)
	cursor := sqlx.BackfillCursor{MonitorID: first.ID, CheckedAt: resumeAt, ID: domain.CheckID(first.ID, resumeAt)}
	batch, err := perMonitor.ListChecksAfter(ctx, cursor, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range batch {
		got = append(got, c.ID)
	}
	want := append(append([]string{}, firstIDs[3:]...), secondIDs...)
	if !slices.Equal(got, want) {
		t.Fatalf("resumed walk %v, want the rest of the first monitor then the second %v", got, want)
	}
}
