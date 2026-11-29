package store_test

import (
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

func TestMonitorCursorRejectsMalformedText(t *testing.T) {
	for name, raw := range map[string]string{
		"invalid utf8": "na\xffme\x00id",
		"nul in id":    "name\x00i\x00d",
		"no separator": "nameid",
		"empty id":     "name\x00",
	} {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(raw))
		if _, err := store.DecodeMonitorCursor(cursor); !errors.Is(err, store.ErrInvalidCursor) {
			t.Errorf("%s: err = %v, want ErrInvalidCursor", name, err)
		}
	}
	got, err := store.DecodeMonitorCursor(store.EncodeMonitorCursor("api gateway", "m-1"))
	if err != nil || got.Name != "api gateway" || got.ID != "m-1" {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
}

func TestAlertCursorRoundTrip(t *testing.T) {
	started := time.Date(2026, 11, 27, 10, 0, 0, 123456000, time.UTC)
	got, err := store.DecodeAlertCursor(store.EncodeAlertCursor(started, "a-1"))
	if err != nil || !got.StartedAt.Equal(started) || got.ID != "a-1" {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	for name, raw := range map[string]string{
		"bad time":     "yesterday\x00a-1",
		"invalid utf8": "2026-11-27T10:00:00Z\x00a\xff",
		"nul in id":    "2026-11-27T10:00:00Z\x00a\x00b",
	} {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(raw))
		if _, err := store.DecodeAlertCursor(cursor); !errors.Is(err, store.ErrInvalidCursor) {
			t.Errorf("%s: err = %v, want ErrInvalidCursor", name, err)
		}
	}
}
