package handlers

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

func extensionsWith(t *testing.T, exts ...MetaExtension) *Extensions {
	t.Helper()
	x := NewExtensions()
	for _, ext := range exts {
		if err := x.RegisterMeta(ext); err != nil {
			t.Fatal(err)
		}
	}
	return x
}

func TestMetaExtensionsAddFieldsWithoutReplacingBaseFields(t *testing.T) {
	var seen *domain.Org
	x := extensionsWith(t,
		MetaExtension{Name: "sample", Fields: func(_ context.Context, org *domain.Org) map[string]any {
			seen = org
			return map[string]any{"edition": "other", "sample": 1}
		}},
		MetaExtension{Name: "empty"},
	)
	org := &domain.Org{ID: "o1"}
	resp := map[string]any{"edition": "saas"}
	x.addMetaFields(context.Background(), org, resp)
	if want := map[string]any{"edition": "saas", "sample": 1}; !reflect.DeepEqual(resp, want) {
		t.Fatalf("got %v, want %v", resp, want)
	}
	if seen != org {
		t.Fatal("extension did not receive the org")
	}
}

func TestRegisteringAnExtensionNameTwiceFails(t *testing.T) {
	x := extensionsWith(t, MetaExtension{Name: "sample"})
	if err := x.RegisterMeta(MetaExtension{Name: "sample"}); !errors.Is(err, ErrExtensionRegistered) {
		t.Fatalf("second meta registration: %v, want ErrExtensionRegistered", err)
	}
	if err := x.RegisterMonitor(MonitorExtension{Name: "fields"}); err != nil {
		t.Fatal(err)
	}
	if err := x.RegisterMonitor(MonitorExtension{Name: "fields"}); !errors.Is(err, ErrExtensionRegistered) {
		t.Fatalf("second monitor registration: %v, want ErrExtensionRegistered", err)
	}
	if len(x.metaExtensions()) != 1 || len(x.monitorExtensions()) != 1 {
		t.Fatal("a rejected registration was kept")
	}
}

func TestNilExtensionsAreEmpty(t *testing.T) {
	var x *Extensions
	resp := map[string]any{}
	x.addMetaFields(context.Background(), nil, resp)
	if len(resp) != 0 || x.hasMonitorExtensions() {
		t.Fatal("nil extensions added fields")
	}
}
