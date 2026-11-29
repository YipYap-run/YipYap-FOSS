package checker

import (
	"context"
	"encoding/json"
	"runtime"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/bus"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

func TestMonolithStartsWithoutPerMonitorGoroutines(t *testing.T) {
	const monitors = 10000
	st := setupTestStore(t)
	orgID := createOrg(t, st)
	ctx := context.Background()
	cfgJSON, _ := json.Marshal(domain.HTTPCheckConfig{URL: "http://127.0.0.1:1", ExpectedStatus: 200})
	now := time.Now().UTC()
	for range monitors {
		m := &domain.Monitor{
			ID:              uuid.NewString(),
			OrgID:           orgID,
			Name:            "bulk",
			Type:            domain.MonitorHTTP,
			Config:          cfgJSON,
			IntervalSeconds: 3600,
			TimeoutSeconds:  5,
			Enabled:         true,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if err := st.Monitors().Create(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	eb := bus.NewChannel()
	defer func() { _ = eb.Close() }()

	before := runtime.NumGoroutine()
	s := NewScheduler(st, eb, CheckerConfig{})
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()

	deadline := time.Now().Add(30 * time.Second)
	for s.ScheduledMonitors() < monitors {
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d monitors scheduled", s.ScheduledMonitors(), monitors)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if delta := runtime.NumGoroutine() - before; delta >= 700 {
		t.Fatalf("starting %d monitors added %d goroutines, want < 700", monitors, delta)
	}
}
