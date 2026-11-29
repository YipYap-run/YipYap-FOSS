package handlers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/handlers"
	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

type namedMonitor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func lookupNames(t *testing.T, f *listFixture, ctx context.Context, ids ...string) (int, []namedMonitor) {
	t.Helper()
	q := url.Values{}
	for _, id := range ids {
		q.Add("id", id)
	}
	w := httptest.NewRecorder()
	handlers.NewMonitorLookupHandler(f.s).Names(w, httptest.NewRequest("GET", "/monitors/names?"+q.Encode(), nil).WithContext(ctx))
	var out []namedMonitor
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return w.Code, out
}

func (f *listFixture) foreignMonitor() *domain.Monitor {
	f.t.Helper()
	org := &domain.Org{ID: uuid.NewString(), Name: "Other", Slug: "x-" + uuid.NewString()[:8], Plan: domain.PlanFree, CreatedAt: f.now, UpdatedAt: f.now}
	if err := f.s.Orgs().Create(context.Background(), org); err != nil {
		f.t.Fatal(err)
	}
	return f.addMonitor("Theirs", domain.MonitorHTTP, func(m *domain.Monitor) { m.OrgID = org.ID })
}

func TestMonitorNamesResolvesRequestedIDsInOrder(t *testing.T) {
	f := newListFixture(t)
	a := f.addMonitor("Alpha", domain.MonitorHTTP, nil)
	b := f.addMonitor("Beta", domain.MonitorHTTP, nil)
	code, got := lookupNames(t, f, f.ctx(), b.ID, uuid.NewString(), a.ID, b.ID)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want := []namedMonitor{{b.ID, "Beta"}, {a.ID, "Alpha"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("names %+v, want %+v", got, want)
	}
}

func TestMonitorNamesStayInsideTheOrg(t *testing.T) {
	f := newListFixture(t)
	mine := f.addMonitor("Mine", domain.MonitorHTTP, nil)
	theirs := f.foreignMonitor()
	_, got := lookupNames(t, f, f.ctx(), mine.ID, theirs.ID)
	if len(got) != 1 || got[0].ID != mine.ID {
		t.Fatalf("names %+v, want only the org's own monitor", got)
	}
}

func TestMonitorNamesRejectsTooManyIDs(t *testing.T) {
	f := newListFixture(t)
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = fmt.Sprintf("id-%d", i)
	}
	if code, _ := lookupNames(t, f, f.ctx(), ids...); code != http.StatusBadRequest {
		t.Fatalf("status %d for 101 ids, want 400", code)
	}
	if code, got := lookupNames(t, f, f.ctx()); code != http.StatusOK || len(got) != 0 {
		t.Fatalf("status %d names %+v for no ids", code, got)
	}
}

type labelPair struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func listLabels(t *testing.T, f *listFixture, ctx context.Context) []labelPair {
	t.Helper()
	w := httptest.NewRecorder()
	handlers.NewMonitorLookupHandler(f.s).Labels(w, httptest.NewRequest("GET", "/monitors/labels", nil).WithContext(ctx))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	var out []labelPair
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMonitorLabelsListsDistinctPairsForTheOrg(t *testing.T) {
	f := newListFixture(t)
	a := f.addMonitor("a", domain.MonitorHTTP, nil)
	b := f.addMonitor("b", domain.MonitorHTTP, nil)
	f.label(a, map[string]string{"env": "prod", "team": "api"})
	f.label(b, map[string]string{"env": "prod", "critical": ""})
	f.label(f.foreignMonitor(), map[string]string{"secret": "1"})
	got := listLabels(t, f, f.ctx())
	want := []labelPair{{"critical", ""}, {"env", "prod"}, {"team", "api"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("labels %+v, want %+v", got, want)
	}
}

func TestMonitorLabelsCapsTheList(t *testing.T) {
	f := newListFixture(t)
	m := f.addMonitor("a", domain.MonitorHTTP, nil)
	labels := make(map[string]string, 250)
	for i := range 250 {
		labels[fmt.Sprintf("k%03d", i)] = "v"
	}
	f.label(m, labels)
	if got := listLabels(t, f, f.ctx()); len(got) != 200 {
		t.Fatalf("%d labels, want the 200 cap", len(got))
	}
}

func TestListRejectsRepeatedLabelKeys(t *testing.T) {
	f := newListFixture(t)
	f.addMonitor("a", domain.MonitorHTTP, nil)
	list := handlers.NewMonitorHandler(f.s).List
	for query, want := range map[string]int{
		"label=env:prod&label=env:dev":  http.StatusBadRequest,
		"label=env&label=+env+:dev":     http.StatusBadRequest,
		"label=env:prod&label=team:api": http.StatusOK,
		"":                              http.StatusOK,
	} {
		w := httptest.NewRecorder()
		list(w, httptest.NewRequest("GET", "/monitors?"+query, nil).WithContext(f.ctx()))
		if w.Code != want {
			t.Fatalf("%q: status %d, want %d body=%s", query, w.Code, want, w.Body.String())
		}
		if want == http.StatusBadRequest && !strings.Contains(w.Body.String(), "env") {
			t.Fatalf("%q: error %s does not name the key", query, w.Body.String())
		}
	}
}
