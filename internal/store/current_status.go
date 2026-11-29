package store

import (
	"context"
	"errors"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

func CurrentStatus(ctx context.Context, s Store, monitorID string) (*domain.MonitorStatus, error) {
	provider, ok := s.(MonitorStatusProvider)
	if !ok {
		return statusFromLatestCheck(ctx, s.Checks(), monitorID)
	}
	st, err := provider.MonitorStatus().Get(ctx, monitorID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return st, err
}

func statusFromLatestCheck(ctx context.Context, checks CheckStore, monitorID string) (*domain.MonitorStatus, error) {
	latest, err := checks.GetLatest(ctx, monitorID)
	if errors.Is(err, ErrNoChecks) || (err == nil && latest == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st := &domain.MonitorStatus{
		MonitorID:     monitorID,
		Status:        latest.Status,
		LatencyMS:     latest.LatencyMS,
		StatusCode:    latest.StatusCode,
		Error:         latest.Error,
		LastCheckedAt: latest.CheckedAt,
		StatusSince:   latest.CheckedAt,
	}
	if since, err := checks.GetStatusSince(ctx, monitorID, latest.Status); err == nil && since != nil {
		st.StatusSince = *since
	}
	return st, nil
}

type StatusSinceBatcher interface {
	StatusSinceBatch(ctx context.Context, latest map[string]domain.CheckStatus, notBefore time.Time) (map[string]time.Time, error)
}
