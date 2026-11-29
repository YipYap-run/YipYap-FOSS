package checker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/bus"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/google/uuid"
)

func TestSchedulerPersistsThroughPersister(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	st := setupTestStore(t)
	orgID := createOrg(t, st)
	eb := bus.NewChannel()
	defer func() { _ = eb.Close() }()

	cfgJSON, _ := json.Marshal(domain.HTTPCheckConfig{URL: srv.URL, ExpectedStatus: 200})
	monitor := &domain.Monitor{
		ID:              uuid.New().String(),
		OrgID:           orgID,
		Name:            "persist",
		Type:            domain.MonitorHTTP,
		Config:          cfgJSON,
		IntervalSeconds: 1,
		TimeoutSeconds:  5,
		Enabled:         true,
		CreatedAt:       time.Now().UTC(),
		UpdatedAt:       time.Now().UTC(),
	}
	ctx := context.Background()
	if err := st.Monitors().Create(ctx, monitor); err != nil {
		t.Fatal(err)
	}

	scheduler := NewScheduler(st, eb, CheckerConfig{})
	if err := scheduler.Start(ctx); err != nil {
		t.Fatal(err)
	}
	scheduler.AddMonitor(monitor)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		checks, err := st.Checks().ListByMonitor(ctx, monitor.ID, defaultCheckFilter())
		if err != nil {
			t.Fatal(err)
		}
		if len(checks) < 2 {
			continue
		}
		scheduler.Stop()

		status, err := st.MonitorStatus().Get(ctx, monitor.ID)
		if err != nil {
			t.Fatalf("monitor_status row missing: %v", err)
		}
		if status.Status != domain.StatusUp || status.OrgID != orgID {
			t.Errorf("status = %+v, want up for org %s", status, orgID)
		}
		if len(status.Recent) < 2 || status.Recent[0] != 'u' {
			t.Errorf("recent = %q, want at least two up marks", status.Recent)
		}
		final, err := st.Checks().ListByMonitor(ctx, monitor.ID, defaultCheckFilter())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range final {
			if !strings.HasPrefix(c.ID, monitor.ID+":") {
				t.Errorf("check id %q is not the deterministic id", c.ID)
			}
		}
		return
	}
	scheduler.Stop()
	t.Fatal("timed out waiting for checks")
}
