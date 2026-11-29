package handlers_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

const timeoutRangeMessage = "timeout_seconds must be between 1 and 30"

func TestCreateMonitorRejectsTimeoutOver30(t *testing.T) {
	ts, s, _ := setupChannelTestServer(t)
	token := signupAndGetToken(t, ts, "CapCreate", "capcreate@test.com", "supersecret123")
	bumpToProByEmail(t, s, "capcreate@test.com")

	create := func(timeout int) (int, string) {
		resp := doJSONReq(t, http.MethodPost, ts.URL+"/api/v1/monitors", token, map[string]any{
			"name": "hb", "type": "heartbeat", "interval_seconds": 300,
			"timeout_seconds": timeout, "enabled": true,
		})
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode, readCapBody(resp)
	}

	if code, body := create(31); code != http.StatusBadRequest || !strings.Contains(body, timeoutRangeMessage) {
		t.Errorf("timeout 31: %d %s, want 400 with %q", code, body, timeoutRangeMessage)
	}
	if code, body := create(30); code != http.StatusCreated {
		t.Errorf("timeout 30: %d %s, want 201", code, body)
	}
	if code, body := create(0); code != http.StatusCreated || !strings.Contains(body, `"timeout_seconds":10`) {
		t.Errorf("timeout 0: %d %s, want 201 with the default timeout 10", code, body)
	}
	if code, body := create(-1); code != http.StatusBadRequest || !strings.Contains(body, timeoutRangeMessage) {
		t.Errorf("timeout -1: %d %s, want 400 with %q", code, body, timeoutRangeMessage)
	}
}

func TestPatchMonitorRejectsTimeoutOver30(t *testing.T) {
	ts, s, _ := setupChannelTestServer(t)
	token := signupAndGetToken(t, ts, "CapPatch", "cappatch@test.com", "supersecret123")
	bumpToProByEmail(t, s, "cappatch@test.com")
	id := createCapTestMonitor(t, ts.URL, token)

	for _, timeout := range []int{31, 3600, 0, -1} {
		code, _, body := patchMonitor(t, ts.URL, token, id, map[string]any{"timeout_seconds": timeout})
		if code != http.StatusBadRequest || !strings.Contains(body, timeoutRangeMessage) {
			t.Errorf("PATCH timeout %d: %d %s, want 400 with %q", timeout, code, body, timeoutRangeMessage)
		}
	}
	if code, _, body := patchMonitor(t, ts.URL, token, id, map[string]any{"timeout_seconds": 30}); code != http.StatusOK {
		t.Errorf("PATCH timeout 30: %d %s, want 200", code, body)
	}
}

func TestPatchOtherFieldOnLegacyLongTimeoutSucceeds(t *testing.T) {
	ts, s, _ := setupChannelTestServer(t)
	token := signupAndGetToken(t, ts, "CapLegacy", "caplegacy@test.com", "supersecret123")
	orgID := orgIDByEmail(t, s, "caplegacy@test.com")

	now := time.Now().UTC().Truncate(time.Second)
	m := &domain.Monitor{
		ID: uuid.New().String(), OrgID: orgID, Name: "legacy", Type: domain.MonitorHeartbeat,
		HeartbeatToken: uuid.New().String(), IntervalSeconds: 300, TimeoutSeconds: 120,
		Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Monitors().Create(context.Background(), m); err != nil {
		t.Fatal(err)
	}

	code, got, body := patchMonitor(t, ts.URL, token, m.ID, map[string]any{"name": "renamed"})
	if code != http.StatusOK {
		t.Fatalf("PATCH name: %d %s, want 200", code, body)
	}
	if got.Name != "renamed" || got.TimeoutSeconds != 120 {
		t.Errorf("after patch: name %q timeout %d, want renamed and 120", got.Name, got.TimeoutSeconds)
	}
}

func TestBulkImportRejectsTimeoutOver30(t *testing.T) {
	ts, s, _ := setupChannelTestServer(t)
	token := signupAndGetToken(t, ts, "CapImport", "capimport@test.com", "supersecret123")
	orgID := orgIDByEmail(t, s, "capimport@test.com")

	code, res := postImport(t, ts.URL, token, map[string]any{"monitors": []map[string]any{
		{"name": "cron", "type": "heartbeat", "interval_seconds": 300, "timeout_seconds": 31},
	}})
	if code != http.StatusBadRequest {
		t.Fatalf("import: status = %d (%+v), want 400", code, res)
	}
	if !strings.Contains(strings.Join(res.Errors, " "), timeoutRangeMessage) {
		t.Errorf("errors = %v, want one containing %q", res.Errors, timeoutRangeMessage)
	}
	if n := countMonitors(t, s, orgID); n != 0 {
		t.Errorf("monitors created = %d, want 0", n)
	}
}

func createCapTestMonitor(t *testing.T, url, token string) string {
	t.Helper()
	resp := doJSONReq(t, http.MethodPost, url+"/api/v1/monitors", token, map[string]any{
		"name": "hb", "type": "heartbeat", "interval_seconds": 300, "enabled": true,
	})
	defer func() { _ = resp.Body.Close() }()
	var created patchedMonitor
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil || created.ID == "" {
		t.Fatalf("create monitor: %d %v", resp.StatusCode, err)
	}
	return created.ID
}

func readCapBody(resp *http.Response) string {
	raw, _ := io.ReadAll(resp.Body)
	return string(raw)
}
