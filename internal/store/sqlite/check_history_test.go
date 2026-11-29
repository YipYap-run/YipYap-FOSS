package sqlite

import (
	"context"
	"testing"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

type stubHistory struct {
	store.CheckStore
}

func (stubHistory) CountByMonitor(context.Context, string, store.CheckFilter) (int64, error) {
	return 42, nil
}

func TestWithCheckHistoryServesHistoryAndKeepsProviders(t *testing.T) {
	s := setupTestDB(t)
	wrapped := store.WithCheckHistory(s, stubHistory{CheckStore: s.Checks()})

	n, err := wrapped.Checks().CountByMonitor(context.Background(), "m", store.CheckFilter{})
	if err != nil || n != 42 {
		t.Fatalf("CountByMonitor = %d, %v; want history value 42", n, err)
	}
	if _, ok := wrapped.(store.MonitorStatusProvider); !ok {
		t.Fatal("wrapped store lost MonitorStatusProvider")
	}
	if _, ok := wrapped.(store.OrgSettingsProvider); !ok {
		t.Fatal("wrapped store lost OrgSettingsProvider")
	}
	if n, _ := s.Checks().CountByMonitor(context.Background(), "m", store.CheckFilter{}); n != 0 {
		t.Fatalf("base store changed: CountByMonitor = %d", n)
	}
}

func TestWithCheckHistoryTxUsesSQLChecks(t *testing.T) {
	s := setupTestDB(t)
	wrapped := store.WithCheckHistory(s, stubHistory{CheckStore: s.Checks()})
	err := wrapped.Tx(context.Background(), func(tx store.Store) error {
		n, err := tx.Checks().CountByMonitor(context.Background(), "m", store.CheckFilter{Status: string(domain.StatusUp)})
		if err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("tx CountByMonitor = %d; want SQL value 0", n)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tx: %v", err)
	}
}

type plainStore struct {
	store.Store
}

func TestWithCheckHistoryWrapsStoresWithoutAttacher(t *testing.T) {
	s := setupTestDB(t)
	wrapped := store.WithCheckHistory(plainStore{Store: s}, stubHistory{CheckStore: s.Checks()})
	n, err := wrapped.Checks().CountByMonitor(context.Background(), "m", store.CheckFilter{})
	if err != nil || n != 42 {
		t.Fatalf("CountByMonitor = %d, %v; want history value 42", n, err)
	}
	if _, err := wrapped.Orgs().GetByID(context.Background(), "missing"); err == nil {
		t.Fatal("wrapped store did not delegate Orgs")
	}
}
