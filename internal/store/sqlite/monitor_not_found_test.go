package sqlite

import (
	"context"
	"errors"
	"testing"

	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

func TestMissingMonitorIsErrNotFound(t *testing.T) {
	s := setupTestDB(t)
	_, err := s.Monitors().GetByID(context.Background(), "missing")
	if !errors.Is(err, store.ErrNotFound) || err.Error() != "monitor not found" {
		t.Fatalf("err = %v, want store.ErrNotFound reading %q", err, "monitor not found")
	}
}
