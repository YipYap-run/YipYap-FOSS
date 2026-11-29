package checker

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
)

func setupTestStore(t *testing.T) *sqlite.SQLiteStore {
	t.Helper()
	s, err := sqlite.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func createOrg(t *testing.T, s *sqlite.SQLiteStore) string {
	t.Helper()
	org := &domain.Org{
		ID:        uuid.New().String(),
		Name:      "Test Org",
		Slug:      "test-" + uuid.New().String()[:8],
		Plan:      domain.PlanFree,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := s.Orgs().Create(context.Background(), org); err != nil {
		t.Fatal(err)
	}
	return org.ID
}

func defaultCheckFilter() store.CheckFilter {
	return store.CheckFilter{
		ListParams: store.ListParams{Limit: 1000},
	}
}
