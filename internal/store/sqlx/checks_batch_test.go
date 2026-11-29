package sqlx_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlx"
)

type fakeResult struct{}

func (fakeResult) LastInsertId() (int64, error) { return 0, nil }
func (fakeResult) RowsAffected() (int64, error) { return 1, nil }

type recordingQueryable struct {
	sqlx.Queryable
	argCounts []int
}

func (r *recordingQueryable) ExecContext(_ context.Context, _ string, args ...any) (sql.Result, error) {
	r.argCounts = append(r.argCounts, len(args))
	return fakeResult{}, nil
}

func TestDeleteOlderThanBatchChunksBy500(t *testing.T) {
	recorder := &recordingQueryable{}
	dialect := sqlx.Dialect{TimeArg: func(t time.Time) any { return t }}
	checks := sqlx.NewCheckStore(recorder, nil, false, dialect)
	ids := make([]string, 1200)
	for i := range ids {
		ids[i] = fmt.Sprintf("m-%d", i)
	}

	deleted, err := checks.DeleteOlderThanBatch(context.Background(), ids, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(recorder.argCounts) != 3 {
		t.Fatalf("DELETE statements = %d, want 3", len(recorder.argCounts))
	}
	if recorder.argCounts[0] != 501 || recorder.argCounts[1] != 501 || recorder.argCounts[2] != 201 {
		t.Fatalf("statement arg counts = %v, want [501 501 201]", recorder.argCounts)
	}
	if deleted != 3 {
		t.Fatalf("deleted = %d", deleted)
	}
}
