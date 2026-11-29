package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

type orgReadCounter struct {
	store.OrgStore
	reads *atomic.Int32
}

func (c orgReadCounter) GetByID(ctx context.Context, id string) (*domain.Org, error) {
	c.reads.Add(1)
	return c.OrgStore.GetByID(ctx, id)
}

type orgCountingStore struct {
	store.Store
	reads atomic.Int32
}

func (s *orgCountingStore) Orgs() store.OrgStore {
	return orgReadCounter{OrgStore: s.Store.Orgs(), reads: &s.reads}
}

func TestCreateMonitorReadsTheOrgOnce(t *testing.T) {
	f := newListFixture(t)
	counted := &orgCountingStore{Store: f.s}
	extensions := handlers.NewExtensions()
	if err := extensions.RegisterMonitor(handlers.MonitorExtension{
		Name: "org-read-probe",
		Decode: func(ctx context.Context, orgID string, _ json.RawMessage) (any, error) {
			_, err := handlers.MonitorExtensionOrg(ctx, counted, orgID)
			return nil, err
		},
	}); err != nil {
		t.Fatal(err)
	}

	body := `{"name":"once","type":"heartbeat","interval_seconds":300,"enabled":true}`
	req := httptest.NewRequest(http.MethodPost, "/monitors", strings.NewReader(body)).WithContext(f.ctx())
	w := httptest.NewRecorder()
	h := handlers.NewMonitorHandler(counted)
	h.SetExtensions(extensions)
	h.Create(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if got := counted.reads.Load(); got != 1 {
		t.Fatalf("org reads during create = %d, want 1", got)
	}
}
