package handlers_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

func TestHeartbeatPingWhileUpOnlyRecordsThePing(t *testing.T) {
	f := newListFixture(t)
	m := heartbeatMonitor(f)
	f.setStatus(m, domain.StatusUp, 0, "uu")
	before, err := f.s.MonitorStatus().Get(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	live := &transitionLog{}
	h := handlers.NewMonitorHandler(f.s)
	h.SetStatusSink(live)

	pingedAt := time.Now().UTC()
	if code := pingHeartbeat(t, h, m); code != http.StatusOK {
		t.Fatalf("ping status %d", code)
	}

	if len(live.seen) != 0 {
		t.Fatalf("ping while up sent transitions %+v, want none", live.seen)
	}
	after, err := f.s.MonitorStatus().Get(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != domain.StatusUp || after.Recent != before.Recent ||
		!after.StatusSince.Equal(before.StatusSince) || !after.LastCheckedAt.Equal(before.LastCheckedAt) {
		t.Fatalf("status row changed from %+v to %+v, want only the ping time to move", before, after)
	}
	if after.LastPingAt == nil || after.LastPingAt.Before(pingedAt.Truncate(time.Millisecond)) {
		t.Fatalf("last ping %v, want at or after %v", after.LastPingAt, pingedAt)
	}
	checks, err := f.s.Checks().ListByMonitor(context.Background(), m.ID, store.CheckFilter{ListParams: store.ListParams{Limit: 10}})
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != 1 || checks[0].Status != domain.StatusUp {
		t.Fatalf("history rows %+v, want one up check for the ping", checks)
	}
}
