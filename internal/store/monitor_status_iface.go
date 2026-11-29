package store

import (
	"context"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

type MonitorStatusStore interface {
	UpsertBatch(ctx context.Context, statuses []*domain.MonitorStatus) error
	UpsertBatchAllowingSameTime(ctx context.Context, statuses []*domain.MonitorStatus) error
	GetByMonitors(ctx context.Context, monitorIDs []string) (map[string]*domain.MonitorStatus, error)
	Get(ctx context.Context, monitorID string) (*domain.MonitorStatus, error)
	CountByStatus(ctx context.Context, orgID string) (map[domain.CheckStatus]int, error)
	TouchPing(ctx context.Context, monitorID, orgID string, at time.Time) error
}

type MonitorStatusProvider interface {
	MonitorStatus() MonitorStatusStore
}

type JobStateStore interface {
	Get(ctx context.Context, name string) (string, error)
	Set(ctx context.Context, name, value string) error
}

type JobStateLister interface {
	ListPrefix(ctx context.Context, prefix string) (map[string]string, error)
	Delete(ctx context.Context, name string) error
}

type JobStateProvider interface {
	JobState() JobStateStore
}
