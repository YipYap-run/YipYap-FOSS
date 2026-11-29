package sqlite

import (
	"context"
	"strings"
	"testing"
)

func TestMonitorsUsingStateLookupUsesTheStateIndex(t *testing.T) {
	s := setupTestDB(t)
	rows, err := s.db.QueryContext(context.Background(),
		`EXPLAIN QUERY PLAN SELECT DISTINCT monitor_id FROM monitor_match_rules WHERE state_id = ? ORDER BY monitor_id`, "state-1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if joined := strings.Join(plan, "; "); !strings.Contains(joined, "idx_match_rules_state") {
		t.Fatalf("query plan %q does not use idx_match_rules_state", joined)
	}
}
