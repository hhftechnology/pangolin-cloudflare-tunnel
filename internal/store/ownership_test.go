package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestManagedOwnershipLedger(t *testing.T) {
	dir := t.TempDir()
	old := []byte(`{"version":1,"managed":["app.example.com"]}`)
	if err := os.WriteFile(filepath.Join(dir, FileName), old, 0600); err != nil {
		t.Fatal(err)
	}
	s, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.ManagedOwnership(); len(got) != 0 {
		t.Fatal("older state invented a historical ownership date")
	}
	changed := 0
	s.SetManagedChangeHook(func() { changed++ })
	t0 := time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC)
	track := func(hosts []string, at time.Time) {
		t.Helper()
		if err := s.Update(func(st *State) error { st.TrackManaged(hosts, at); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	track([]string{"app.example.com"}, t0)
	track([]string{"app.example.com"}, t0.Add(time.Minute))
	if got := s.ManagedOwnership(); !got["app.example.com"].Equal(t0) || changed != 1 {
		t.Fatalf("resync replaced start time or invalidated a stable snapshot: %v, %d", got, changed)
	}
	track(nil, t0.Add(2*time.Minute))
	if len(s.ManagedOwnership()) != 0 || changed != 2 {
		t.Fatal("removing a host must clear its attribution while invalidating")
	}
	readded := t0.Add(3 * time.Minute)
	track([]string{"app.example.com"}, readded)
	reopened, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.ManagedOwnership(); !got["app.example.com"].Equal(readded) || changed != 3 {
		t.Fatal("re-added host did not get a new persisted ownership date")
	}
}
