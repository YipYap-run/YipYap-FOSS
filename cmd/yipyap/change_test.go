package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/bus"
	"github.com/YipYap-run/YipYap-FOSS/internal/checker"
	"github.com/YipYap-run/YipYap-FOSS/internal/config"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
	"github.com/YipYap-run/YipYap-FOSS/internal/wiring"
)

func TestCreatedMonitorIsCheckedImmediately(t *testing.T) {
	prev := checker.AllowPrivateTargets
	checker.AllowPrivateTargets = true
	t.Cleanup(func() { checker.AllowPrivateTargets = prev })
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(target.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	db, err := sqlite.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	b := bus.NewChannel()
	t.Cleanup(func() { _ = b.Close() })
	checks := wiring.NewMonolithChecks(db, b, &config.Config{})
	t.Cleanup(checks.Close)
	sched := checks.Scheduler
	if err := sched.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sched.Stop)

	now := time.Now().UTC()
	org := &domain.Org{ID: uuid.NewString(), Name: "Org", Slug: "o-" + uuid.NewString()[:8], Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}
	if err := db.Orgs().Create(ctx, org); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(domain.HTTPCheckConfig{URL: target.URL, ExpectedStatus: 200})
	m := &domain.Monitor{
		ID: uuid.NewString(), OrgID: org.ID, Name: "new", Type: domain.MonitorHTTP, Config: cfg,
		IntervalSeconds: 3600, TimeoutSeconds: 5, Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.Monitors().Create(ctx, m); err != nil {
		t.Fatal(err)
	}
	checks.ApplyChange(ctx)(handlers.MonitorCreated, m.ID)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		n, err := db.Checks().CountByMonitor(ctx, m.ID, store.CheckFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("created monitor with a 1h interval was not checked right away")
}
