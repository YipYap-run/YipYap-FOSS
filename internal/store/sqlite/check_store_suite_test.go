package sqlite

import (
	"testing"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/storetest"
)

func TestCheckStoreSuite(t *testing.T) {
	storetest.RunCheckStoreSuite(t, func(t *testing.T) storetest.Fixture {
		s := setupTestDB(t)
		return storetest.Fixture{
			Store:      s,
			NewOrg:     func(t *testing.T) *domain.Org { return createTestOrg(t, s) },
			NewMonitor: func(t *testing.T, orgID string) *domain.Monitor { return createTestMonitor(t, s, orgID) },
		}
	})
}
