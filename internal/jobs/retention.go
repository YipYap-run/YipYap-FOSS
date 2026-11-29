package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

const fossRetentionDays = 30

func retentionDays(*domain.Org) int {
	return fossRetentionDays
}

func StartRetentionPruner(ctx context.Context, s store.Store, opts ...Option) {
	if resolveOptions(opts).disabled {
		return
	}
	go func() {
		ticker := time.NewTicker(retentionPruneInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				pruneAll(ctx, s)
			}
		}
	}()
	slog.Info("retention pruner started (foss)", "interval", retentionPruneInterval.String(), "retention_days", fossRetentionDays)
}
