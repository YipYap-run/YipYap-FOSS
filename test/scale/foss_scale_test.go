//go:build scale

package scale_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/api"
	"github.com/YipYap-run/YipYap-FOSS/internal/auth"
	"github.com/YipYap-run/YipYap-FOSS/internal/bus"
	"github.com/YipYap-run/YipYap-FOSS/internal/checker"
	"github.com/YipYap-run/YipYap-FOSS/internal/checkpersist"
	"github.com/YipYap-run/YipYap-FOSS/internal/config"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/escalation"
	"github.com/YipYap-run/YipYap-FOSS/internal/jobs"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
	"github.com/YipYap-run/YipYap-FOSS/internal/store/sqlite"
	"github.com/YipYap-run/YipYap-FOSS/internal/wiring"
)

const (
	monitorCount         = 10000
	importBatchSize      = 1000
	checkInterval        = 60 * time.Second
	checkTimeoutSeconds  = 10
	listPageSize         = 100
	readLatencyBudget    = 300 * time.Millisecond
	defaultRunDuration   = 10 * time.Minute
	runDurationEnv       = "YIPYAP_SCALE_DURATION"
	pauseBetweenReads    = 100 * time.Millisecond
	listReadsPerSummary  = 5
	schedulingDeadline   = 2 * time.Minute
	minimumRunDuration   = 3 * checkInterval
	ownerEmail           = "scale-owner@example.com"
	ownerPassword        = "scale-test-password-1"
	unlimitedMonitorPlan = domain.OrgPlan("enterprise")
)

func TestFOSSTenThousandMonitorsListUnder300ms(t *testing.T) {
	runFor := scaleRunDuration(t)
	logWarningsOnly(t)
	target := startCheckTarget(t)
	app := startMonolith(t)

	token := app.registerOwner(t)
	app.liftMonitorCap(t)
	importStarted := time.Now()
	app.importMonitors(t, token, target.URL)
	t.Logf("imported %d monitors in %s", monitorCount, time.Since(importStarted).Round(time.Millisecond))
	app.waitUntilScheduled(t, monitorCount)

	reads := app.measureReads(t, token, runFor)
	app.stop()

	listP95 := percentile(reads.list, 0.95)
	summaryP95 := percentile(reads.summary, 0.95)
	t.Logf("list: %d requests, %d full walks, p50 %s, p95 %s, max %s",
		len(reads.list), reads.walks, percentile(reads.list, 0.50), listP95, slices.Max(reads.list))
	t.Logf("summary: %d requests, p50 %s, p95 %s, max %s",
		len(reads.summary), percentile(reads.summary, 0.50), summaryP95, slices.Max(reads.summary))

	if listP95 >= readLatencyBudget {
		t.Errorf("monitor list p95 %s, want under %s", listP95, readLatencyBudget)
	}
	if summaryP95 >= readLatencyBudget {
		t.Errorf("monitor summary p95 %s, want under %s", summaryP95, readLatencyBudget)
	}
	if skipped := app.sched.Skipped(); skipped != 0 {
		t.Errorf("scheduler skipped %d due checks, want 0", skipped)
	}
	app.assertEveryMonitorChecked(t, reads.monitorIDs, minimumChecksPerMonitor(runFor))
}

func scaleRunDuration(t *testing.T) time.Duration {
	t.Helper()
	raw := os.Getenv(runDurationEnv)
	if raw == "" {
		return defaultRunDuration
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < minimumRunDuration {
		t.Fatalf("%s=%q: want a duration of at least %s", runDurationEnv, raw, minimumRunDuration)
	}
	return d
}

func logWarningsOnly(t *testing.T) {
	t.Helper()
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })
}

func minimumChecksPerMonitor(runFor time.Duration) int64 {
	return int64(runFor/checkInterval) - 1
}

func startCheckTarget(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type monolith struct {
	db      *sqlite.SQLiteStore
	checks  *wiring.MonolithChecks
	sched   *checker.Scheduler
	engine  *escalation.Engine
	http    *httptest.Server
	cancel  context.CancelFunc
	stopped bool
}

func startMonolith(t *testing.T) *monolith {
	t.Helper()
	cfg := config.Load()
	allowLocalCheckTargets(t)

	db, err := sqlite.New(filepath.Join(t.TempDir(), "yipyap.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	msgBus := bus.NewChannel()
	t.Cleanup(func() { _ = msgBus.Close() })

	runCtx, cancel := context.WithCancel(context.Background())
	app := &monolith{db: db, cancel: cancel}
	t.Cleanup(app.stop)

	if err := checkpersist.SeedStatuses(context.Background(), db, nil); err != nil {
		t.Fatalf("seed monitor status: %v", err)
	}
	app.checks = wiring.NewMonolithChecks(db, msgBus, cfg)
	app.sched = app.checks.Scheduler
	app.engine = escalation.NewEngine(db, msgBus, nil, nil)

	wsHub := api.NewHub("")
	if err := wsHub.SubscribeToBus(msgBus); err != nil {
		t.Fatalf("ws hub subscribe: %v", err)
	}
	app.checks.SendChecksOnlyWhenWatched(wsHub.WatchesMonitor)

	handler := api.NewServer(db, auth.NewJWTIssuer(randomSecret(t), cfg.JWTExpiry), msgBus, wsHub, nil, "", "", api.ServerOptions{
		RegistrationEnabled: true,
		APIKeyHasher:        auth.NewAPIKeyHasher(randomSecret(t)),
		LifecycleCtx:        runCtx,
		OnMonitorChange:     app.checks.ApplyChange(runCtx),
		StatusSink:          app.checks.Live,
		MonitorSummaries:    app.checks.Live,
	})
	app.http = httptest.NewServer(handler)

	if err := app.sched.Start(runCtx); err != nil {
		t.Fatalf("scheduler start: %v", err)
	}
	if err := app.engine.Start(runCtx); err != nil {
		t.Fatalf("escalation engine start: %v", err)
	}
	jobs.StartRetentionPruner(runCtx, db)
	jobs.StartRollupAggregator(runCtx, db)
	return app
}

func allowLocalCheckTargets(t *testing.T) {
	t.Helper()
	previous := checker.AllowPrivateTargets
	checker.AllowPrivateTargets = true
	t.Cleanup(func() { checker.AllowPrivateTargets = previous })
}

func randomSecret(t *testing.T) []byte {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("random secret: %v", err)
	}
	return []byte(hex.EncodeToString(b))
}

func (m *monolith) stop() {
	if m.stopped {
		return
	}
	m.stopped = true
	if m.http != nil {
		m.http.Close()
	}
	m.cancel()
	if m.sched != nil {
		m.sched.Stop()
	}
	if m.engine != nil {
		m.engine.Stop()
	}
	if m.checks != nil {
		m.checks.Close()
	}
}

func (m *monolith) registerOwner(t *testing.T) string {
	t.Helper()
	body := map[string]string{"org_name": "Scale Org", "email": ownerEmail, "password": ownerPassword}
	resp := m.do(t, http.MethodPost, "/api/v1/auth/register", "", body)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register: status %d: %s", resp.StatusCode, readAll(resp))
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Token == "" {
		t.Fatalf("register: no session token (%v)", err)
	}
	return out.Token
}

func (m *monolith) liftMonitorCap(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	owner, err := m.db.Users().GetByEmail(ctx, ownerEmail)
	if err != nil {
		t.Fatalf("owner lookup: %v", err)
	}
	org, err := m.db.Orgs().GetByID(ctx, owner.OrgID)
	if err != nil {
		t.Fatalf("org lookup: %v", err)
	}
	org.Plan = unlimitedMonitorPlan
	if err := m.db.Orgs().Update(ctx, org); err != nil {
		t.Fatalf("org update: %v", err)
	}
}

type importedMonitor struct {
	Name            string         `json:"name"`
	Type            string         `json:"type"`
	Config          map[string]any `json:"config"`
	IntervalSeconds int            `json:"interval_seconds"`
	TimeoutSeconds  int            `json:"timeout_seconds"`
}

func (m *monolith) importMonitors(t *testing.T, token, targetURL string) {
	t.Helper()
	for first := 0; first < monitorCount; first += importBatchSize {
		batch := make([]importedMonitor, 0, importBatchSize)
		for i := first; i < first+importBatchSize; i++ {
			batch = append(batch, importedMonitor{
				Name: fmt.Sprintf("scale-%05d", i),
				Type: string(domain.MonitorHTTP),
				Config: map[string]any{
					"method":          http.MethodGet,
					"url":             fmt.Sprintf("%s/m/%05d", targetURL, i),
					"expected_status": http.StatusOK,
				},
				IntervalSeconds: int(checkInterval / time.Second),
				TimeoutSeconds:  checkTimeoutSeconds,
			})
		}
		m.importBatch(t, token, batch)
	}
}

func (m *monolith) importBatch(t *testing.T, token string, batch []importedMonitor) {
	t.Helper()
	resp := m.do(t, http.MethodPost, "/api/v1/import", token, map[string]any{"monitors": batch})
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("import: status %d: %s", resp.StatusCode, readAll(resp))
	}
	var out struct {
		Created map[string]int `json:"created"`
		Errors  []string       `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("import: decode: %v", err)
	}
	if out.Created["monitors"] != len(batch) || len(out.Errors) > 0 {
		t.Fatalf("import: created %d of %d monitors, errors %v", out.Created["monitors"], len(batch), out.Errors)
	}
}

func (m *monolith) waitUntilScheduled(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(schedulingDeadline)
	for m.sched.ScheduledMonitors() < want {
		if time.Now().After(deadline) {
			t.Fatalf("scheduler holds %d monitors after %s, want %d", m.sched.ScheduledMonitors(), schedulingDeadline, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type readSamples struct {
	list       []time.Duration
	summary    []time.Duration
	walks      int
	monitorIDs []string
}

func (m *monolith) measureReads(t *testing.T, token string, runFor time.Duration) readSamples {
	t.Helper()
	var samples readSamples
	var walkIDs []string
	cursor := ""
	deadline := time.Now().Add(runFor)
	for time.Now().Before(deadline) {
		ids, next, took := m.listPage(t, token, cursor)
		samples.list = append(samples.list, took)
		walkIDs = append(walkIDs, ids...)
		cursor = next
		if cursor == "" {
			m.requireCompleteWalk(t, walkIDs)
			samples.monitorIDs = walkIDs
			samples.walks++
			walkIDs = nil
		}
		if len(samples.list)%listReadsPerSummary == 0 {
			samples.summary = append(samples.summary, m.summary(t, token))
		}
		time.Sleep(pauseBetweenReads)
	}
	if samples.walks == 0 || len(samples.summary) == 0 {
		t.Fatalf("in %s: %d full walks of the monitor list and %d summary reads, want at least one of each", runFor, samples.walks, len(samples.summary))
	}
	return samples
}

func (m *monolith) listPage(t *testing.T, token, cursor string) ([]string, string, time.Duration) {
	t.Helper()
	path := fmt.Sprintf("/api/v1/monitors?limit=%d", listPageSize)
	if cursor != "" {
		path += "&cursor=" + cursor
	}
	started := time.Now()
	resp := m.do(t, http.MethodGet, path, token, nil)
	body := readAll(resp)
	took := time.Since(started)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list monitors: status %d: %s", resp.StatusCode, body)
	}
	var page []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("list monitors: decode: %v", err)
	}
	ids := make([]string, len(page))
	for i, p := range page {
		ids[i] = p.ID
	}
	return ids, resp.Header.Get("X-Next-Cursor"), took
}

func (m *monolith) requireCompleteWalk(t *testing.T, ids []string) {
	t.Helper()
	unique := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		unique[id] = struct{}{}
	}
	if len(ids) != monitorCount || len(unique) != monitorCount {
		t.Fatalf("cursor walk returned %d monitors (%d unique), want %d", len(ids), len(unique), monitorCount)
	}
}

func (m *monolith) summary(t *testing.T, token string) time.Duration {
	t.Helper()
	started := time.Now()
	resp := m.do(t, http.MethodGet, "/api/v1/monitors/summary", token, nil)
	body := readAll(resp)
	took := time.Since(started)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("monitor summary: status %d: %s", resp.StatusCode, body)
	}
	var counts struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(body, &counts); err != nil || counts.Total != monitorCount {
		t.Fatalf("monitor summary: total %d, want %d (%v)", counts.Total, monitorCount, err)
	}
	return took
}

func (m *monolith) assertEveryMonitorChecked(t *testing.T, ids []string, minChecks int64) {
	t.Helper()
	ctx := context.Background()
	statuses, err := m.db.MonitorStatus().GetByMonitors(ctx, ids)
	if err != nil {
		t.Fatalf("read monitor status: %v", err)
	}
	fewest := int64(math.MaxInt64)
	var short, unchecked int
	for _, id := range ids {
		if st := statuses[id]; st == nil || st.Status != domain.StatusUp {
			unchecked++
		}
		n, err := m.db.Checks().CountByMonitor(ctx, id, store.CheckFilter{})
		if err != nil {
			t.Fatalf("count checks for %s: %v", id, err)
		}
		fewest = min(fewest, n)
		if n < minChecks {
			short++
		}
	}
	t.Logf("check history: fewest checks for one monitor %d, want at least %d", fewest, minChecks)
	if unchecked > 0 {
		t.Errorf("%d monitors have no up status in monitor_status", unchecked)
	}
	if short > 0 {
		t.Errorf("%d monitors have fewer than %d recorded checks (fewest %d)", short, minChecks, fewest)
	}
}

func (m *monolith) do(t *testing.T, method, path, token string, body any) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, path, err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, m.http.URL+path, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func readAll(resp *http.Response) []byte {
	b, _ := io.ReadAll(resp.Body)
	return b
}

func percentile(samples []time.Duration, p float64) time.Duration {
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	rank := int(math.Ceil(p*float64(len(sorted)))) - 1
	return sorted[max(rank, 0)]
}
