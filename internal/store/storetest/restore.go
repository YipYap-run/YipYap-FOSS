package storetest

import (
	"context"
	"testing"
	"time"
)

func testRestoreIfUnchangedComparesTheWholeRow(t *testing.T, f Fixture) {
	s := f.Store
	ctx := context.Background()
	before := f.NewMonitor(t, f.NewOrg(t).ID)
	written := *before
	written.Name = "patched"
	written.RunbookURL = "https://runbooks.example.com/patched"
	written.UpdatedAt = before.UpdatedAt.Add(time.Second)
	if err := s.Monitors().Update(ctx, &written); err != nil {
		t.Fatal(err)
	}
	restored, err := s.Monitors().RestoreIfUnchanged(ctx, before, &written)
	if err != nil || !restored {
		t.Fatalf("restore of an untouched row = %v, %v; want true", restored, err)
	}
	got, err := s.Monitors().GetByID(ctx, before.ID)
	if err != nil || got.Name != before.Name || got.RunbookURL != "" {
		t.Fatalf("restored row %+v, %v; want the row from before the patch", got, err)
	}

	if err := s.Monitors().Update(ctx, &written); err != nil {
		t.Fatal(err)
	}
	concurrent := written
	concurrent.Description = "edited in the same second"
	if err := s.Monitors().Update(ctx, &concurrent); err != nil {
		t.Fatal(err)
	}
	restored, err = s.Monitors().RestoreIfUnchanged(ctx, before, &written)
	if err != nil || restored {
		t.Fatalf("restore over a same-second edit = %v, %v; want false", restored, err)
	}
	got, err = s.Monitors().GetByID(ctx, before.ID)
	if err != nil || got.Description != concurrent.Description {
		t.Fatalf("row %+v, %v; want the concurrent edit kept", got, err)
	}
}
