package api

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/YipYap-run/YipYap-FOSS/internal/bus"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

func expectFrame(t *testing.T, c *client) []byte {
	t.Helper()
	select {
	case frame := <-c.send:
		return frame
	case <-time.After(2 * time.Second):
		t.Fatal("client got no frame")
		return nil
	}
}

func expectNoFrame(t *testing.T, c *client) {
	t.Helper()
	select {
	case frame := <-c.send:
		t.Fatalf("unexpected frame: %s", frame)
	case <-time.After(100 * time.Millisecond):
	}
}

func subscribedHub(t *testing.T) (*Hub, *bus.ChannelBus) {
	t.Helper()
	b := bus.NewChannel()
	t.Cleanup(func() { _ = b.Close() })
	h := NewHub("")
	if err := h.SubscribeToBus(b); err != nil {
		t.Fatal(err)
	}
	return h, b
}

func TestHubForwardsMonitorFrameToOrgOnly(t *testing.T) {
	h, b := subscribedHub(t)
	mine, other := newClient("org-1"), newClient("org-2")
	h.register(mine)
	h.register(other)

	frame := []byte(`{"type":"monitor","monitor_id":"m-1","status":"down"}`)
	if err := b.Publish(context.Background(), bus.MonitorBroadcastSubject("org-1"), frame); err != nil {
		t.Fatal(err)
	}

	if got := expectFrame(t, mine); string(got) != string(frame) {
		t.Fatalf("frame = %s", got)
	}
	expectNoFrame(t, other)
}

func seedWSMonitor(t *testing.T, f *wsFixture, orgID, id string) {
	t.Helper()
	cfg, _ := json.Marshal(domain.HTTPCheckConfig{URL: "http://example.com", ExpectedStatus: 200})
	now := time.Now().UTC()
	m := &domain.Monitor{
		ID: id, OrgID: orgID, Name: id, Type: domain.MonitorHTTP, Config: cfg,
		IntervalSeconds: 60, TimeoutSeconds: 5, Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := f.store.Monitors().Create(context.Background(), m); err != nil {
		t.Fatal(err)
	}
}

func seedOtherOrg(t *testing.T, f *wsFixture) string {
	t.Helper()
	now := time.Now().UTC()
	org := &domain.Org{ID: "org-other", Name: "Other", Slug: "other", Plan: domain.PlanFree, CreatedAt: now, UpdatedAt: now}
	if err := f.store.Orgs().Create(context.Background(), org); err != nil {
		t.Fatal(err)
	}
	return org.ID
}

func liveConn(t *testing.T, f *wsFixture) (*websocket.Conn, *bus.ChannelBus) {
	t.Helper()
	b := bus.NewChannel()
	t.Cleanup(func() { _ = b.Close() })
	if err := f.hub.SubscribeToBus(b); err != nil {
		t.Fatal(err)
	}
	u := f.addUser(t, "live", nil)
	conn, _, err := f.dial(t, f.token(t, u), "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn, b
}

func sendJSON(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	data, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatal(err)
	}
}

func readJSON(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("frame %s: %v", data, err)
	}
	return out
}

func waitWatching(t *testing.T, h *Hub, monitorID string, want bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for h.WatchesMonitor(monitorID) != want {
		if time.Now().After(deadline) {
			t.Fatalf("WatchesMonitor(%s) never became %v", monitorID, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDetailSubscriptionReceivesChecks(t *testing.T) {
	f := newWSFixture(t)
	seedWSMonitor(t, f, f.org.ID, "mine")
	seedWSMonitor(t, f, seedOtherOrg(t, f), "foreign")
	conn, b := liveConn(t, f)
	ctx := context.Background()

	sendJSON(t, conn, map[string]string{"subscribe": "monitor", "id": "foreign"})
	if got := readJSON(t, conn); got["type"] != "error" || got["code"] != "monitor_not_found" {
		t.Fatalf("foreign subscribe answered %v", got)
	}
	if f.hub.WatchesMonitor("foreign") {
		t.Fatal("hub watches another org's monitor")
	}

	sendJSON(t, conn, map[string]string{"subscribe": "monitor", "id": "mine"})
	waitWatching(t, f.hub, "mine", true)
	bystander := newClient(f.org.ID)
	f.hub.register(bystander)
	t.Cleanup(func() { f.hub.unregister(bystander) })

	check := []byte(`{"type":"check","monitor_id":"mine","check":{"status":"up"}}`)
	if err := b.Publish(ctx, bus.CheckBroadcastSubject("mine"), check); err != nil {
		t.Fatal(err)
	}
	if got := readJSON(t, conn); got["type"] != "check" || got["monitor_id"] != "mine" {
		t.Fatalf("check frame = %v", got)
	}
	expectNoFrame(t, bystander)

	sendJSON(t, conn, map[string]string{"unsubscribe": "monitor", "id": "mine"})
	waitWatching(t, f.hub, "mine", false)
}

func TestSubscriptionLimitFive(t *testing.T) {
	f := newWSFixture(t)
	for i := range 6 {
		seedWSMonitor(t, f, f.org.ID, fmt.Sprintf("m-%d", i))
	}
	conn, _ := liveConn(t, f)

	for i := range 5 {
		sendJSON(t, conn, map[string]string{"subscribe": "monitor", "id": fmt.Sprintf("m-%d", i)})
		waitWatching(t, f.hub, fmt.Sprintf("m-%d", i), true)
	}
	sendJSON(t, conn, map[string]string{"subscribe": "monitor", "id": "m-0"})
	sendJSON(t, conn, map[string]string{"subscribe": "monitor", "id": "m-5"})
	if got := readJSON(t, conn); got["type"] != "error" || got["code"] != "too_many_subscriptions" {
		t.Fatalf("sixth subscribe answered %v", got)
	}
	if f.hub.WatchesMonitor("m-5") {
		t.Fatal("sixth subscription was registered")
	}

	sendJSON(t, conn, map[string]string{"unsubscribe": "monitor", "id": "m-0"})
	waitWatching(t, f.hub, "m-0", false)
	sendJSON(t, conn, map[string]string{"subscribe": "monitor", "id": "m-5"})
	waitWatching(t, f.hub, "m-5", true)
}

func TestAlertFrameCarriesAlert(t *testing.T) {
	h, b := subscribedHub(t)
	c := newClient("org-1")
	h.register(c)
	ctx := context.Background()
	alert := &domain.Alert{ID: "a-1", MonitorID: "m-1", OrgID: "org-1", Status: domain.AlertFiring, Severity: domain.SeverityCritical}

	changed, _ := json.Marshal(domain.NewAlertChanged(alert))
	if err := b.Publish(ctx, domain.SubjectAlertChanged, changed); err != nil {
		t.Fatal(err)
	}
	assertAlertFrame(t, expectFrame(t, c), "alert.changed", "firing")

	acked := *alert
	acked.Status = domain.AlertAcknowledged
	ackMsg, _ := json.Marshal(domain.AlertAckedMessage{OrgID: "org-1", AlertID: "a-1", MonitorID: "m-1", Status: "acknowledged", Alert: &acked})
	if err := b.Publish(ctx, "alert.acknowledged", ackMsg); err != nil {
		t.Fatal(err)
	}
	assertAlertFrame(t, expectFrame(t, c), "alert.acknowledged", "acknowledged")
}

func assertAlertFrame(t *testing.T, frame []byte, wantType, wantStatus string) {
	t.Helper()
	var msg struct {
		Type    string        `json:"type"`
		AlertID string        `json:"alert_id"`
		Status  string        `json:"status"`
		Alert   *domain.Alert `json:"alert"`
	}
	if err := json.Unmarshal(frame, &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Type != wantType || msg.AlertID != "a-1" || msg.Status != wantStatus {
		t.Fatalf("frame = %s", frame)
	}
	if msg.Alert == nil || msg.Alert.ID != "a-1" || string(msg.Alert.Status) != wantStatus || msg.Alert.Severity != domain.SeverityCritical {
		t.Fatalf("frame alert = %s", frame)
	}
}

type countedMonitorLookups struct {
	store.MonitorStore
	calls int
}

func (c *countedMonitorLookups) GetByID(ctx context.Context, id string) (*domain.Monitor, error) {
	c.calls++
	return c.MonitorStore.GetByID(ctx, id)
}

type countedLookupStore struct {
	store.Store
	monitors *countedMonitorLookups
}

func (s countedLookupStore) Monitors() store.MonitorStore { return s.monitors }

func TestSubscribeRateLimitedBeforeLookup(t *testing.T) {
	f := newWSFixture(t)
	seedWSMonitor(t, f, f.org.ID, "mine")
	lookups := &countedMonitorLookups{MonitorStore: f.store.Monitors()}
	s := countedLookupStore{Store: f.store, monitors: lookups}
	clock := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	f.hub.now = func() time.Time { return clock }
	c := newClient(f.org.ID)
	subscribe := []byte(`{"subscribe":"monitor","id":"mine"}`)
	unsubscribe := []byte(`{"unsubscribe":"monitor","id":"mine"}`)

	if wsSubscribeBurst != 20 || wsSubscribeRefill != 6*time.Second {
		t.Fatalf("burst %d refill %v, want 20 and 6s", wsSubscribeBurst, wsSubscribeRefill)
	}
	for range wsSubscribeBurst {
		f.hub.handleClientMessage(context.Background(), s, c, subscribe)
		f.hub.handleClientMessage(context.Background(), s, c, unsubscribe)
	}
	f.hub.handleClientMessage(context.Background(), s, c, subscribe)
	if lookups.calls != wsSubscribeBurst {
		t.Fatalf("%d monitor lookups, want %d before the limit", lookups.calls, wsSubscribeBurst)
	}
	var limited wsErrorFrame
	if err := json.Unmarshal(expectFrame(t, c), &limited); err != nil {
		t.Fatal(err)
	}
	if limited.Code != "rate_limited" || limited.RetryAfter != 6 || limited.ID != "mine" {
		t.Fatalf("over-limit subscribe answered %+v, want rate_limited with retry_after 6", limited)
	}

	clock = clock.Add(wsSubscribeRefill)
	f.hub.handleClientMessage(context.Background(), s, c, subscribe)
	if lookups.calls != wsSubscribeBurst+1 {
		t.Fatalf("%d lookups after a refill, want %d", lookups.calls, wsSubscribeBurst+1)
	}
}
