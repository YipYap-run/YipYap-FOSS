package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

const (
	retentionPruneInterval = time.Hour
	retentionOrgPage       = 200
	retentionMonitorPage   = 500
)

func pruneAll(ctx context.Context, s store.Store) {
	pending := retentionBatches{s: s, now: time.Now().UTC(), byDays: map[int][]string{}}
	afterOrg := ""
	for ctx.Err() == nil {
		orgs, err := s.Orgs().ListPage(ctx, afterOrg, retentionOrgPage)
		if err != nil {
			slog.Error("retention: list orgs failed", "error", err)
			break
		}
		if len(orgs) == 0 {
			break
		}
		for _, org := range orgs {
			pending.addOrg(ctx, org)
		}
		afterOrg = orgs[len(orgs)-1].ID
	}
	pending.flushAll(ctx)
}

type retentionBatches struct {
	s      store.Store
	now    time.Time
	byDays map[int][]string
}

func (b *retentionBatches) addOrg(ctx context.Context, org *domain.Org) {
	days := retentionDays(org)
	after := ""
	for ctx.Err() == nil {
		page, err := b.s.Monitors().ListIDsByOrg(ctx, org.ID, after, retentionMonitorPage)
		if err != nil {
			slog.Error("retention: list monitors failed", "org", org.ID, "error", err)
			return
		}
		if len(page) == 0 {
			return
		}
		b.add(ctx, days, page)
		after = page[len(page)-1]
	}
}

func (b *retentionBatches) add(ctx context.Context, days int, ids []string) {
	pending := append(b.byDays[days], ids...)
	for len(pending) >= retentionMonitorPage {
		b.prune(ctx, days, pending[:retentionMonitorPage])
		pending = pending[retentionMonitorPage:]
	}
	b.byDays[days] = append([]string(nil), pending...)
}

func (b *retentionBatches) flushAll(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	for days, ids := range b.byDays {
		if len(ids) > 0 {
			b.prune(ctx, days, ids)
		}
	}
	clear(b.byDays)
}

func (b *retentionBatches) prune(ctx context.Context, days int, ids []string) {
	pruned, err := b.s.Checks().DeleteOlderThanBatch(ctx, ids, b.now.AddDate(0, 0, -days))
	if err != nil {
		slog.Error("retention: prune failed", "monitors", len(ids), "cutoff_days", days, "error", err)
		return
	}
	if pruned > 0 {
		slog.Debug("retention: pruned checks", "monitors", len(ids), "count", pruned, "cutoff_days", days)
	}
}
