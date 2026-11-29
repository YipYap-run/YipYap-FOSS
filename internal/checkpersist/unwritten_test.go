package checkpersist

import (
	"testing"
	"time"

	"github.com/YipYap-run/YipYap-FOSS/internal/domain"
)

func TestUnwrittenStatesExpireAndEvictOldestAtCap(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	checkedAt := now.Add(-time.Hour)
	u := newUnwrittenStates(2)
	u.now = func() time.Time { return now }
	keep := func(id string) stateKey {
		key := keyOf(id, checkedAt)
		u.keep(map[stateKey]domain.MonitorStatus{key: {MonitorID: id}})
		now = now.Add(time.Minute)
		return key
	}
	a, b, c := keep("a"), keep("b"), keep("c")
	if _, ok := u.get(a); ok {
		t.Fatal("oldest entry kept past the cap")
	}
	if _, ok := u.get(c); !ok {
		t.Fatal("newest entry refused at the cap")
	}
	if _, ok := u.get(b); !ok {
		t.Fatal("second entry evicted before the oldest")
	}
	now = now.Add(unwrittenMaxAge)
	d := keep("d")
	if _, ok := u.get(b); ok {
		t.Fatal("entry older than the results stream max age kept")
	}
	if _, ok := u.get(d); !ok {
		t.Fatal("fresh entry missing")
	}
}

func TestUnwrittenStatesStayCompactUnderChurn(t *testing.T) {
	u := newUnwrittenStates(10)
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for i := range 50_000 {
		batch := map[stateKey]domain.MonitorStatus{keyOf("m", at.Add(time.Duration(i)*time.Millisecond)): {MonitorID: "m"}}
		u.keep(batch)
		u.drop(batch)
	}
	if n := len(u.states.order); n > 2*orderSlack {
		t.Fatalf("order queue holds %d entries after churn, want it compacted", n)
	}
}
