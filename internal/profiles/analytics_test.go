package profiles

import (
	"bytes"
	"os"
	"testing"
)

func TestActiveAnalyticsRotationIsIndependentAndEncrypted(t *testing.T) {
	s, path := temporary(t)
	p := fixture(1, "example.com")
	p.AnalyticsToken = "fixture-analytics-first"
	saved, err := s.Create(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Update(saved.ID, func(next *Profile) error { next.Active = true; return nil }); err != nil {
		t.Fatal(err)
	}
	replacement := "fixture-analytics-replacement"
	if _, err = s.Update(saved.ID, func(next *Profile) error { next.AnalyticsToken = replacement; return nil }); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path, key(1))
	if err != nil {
		t.Fatal(err)
	}
	if next, ok := reopened.Get(saved.ID); !ok || !next.Active || next.AnalyticsToken != replacement || next.Token != p.Token {
		t.Fatal("rotation did not preserve the active profile and existing tunnel token")
	}
	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte(replacement)) {
		t.Fatal("analytics token was readable in the state file")
	}
	if _, err = s.Update(saved.ID, func(next *Profile) error { next.AnalyticsToken = next.Token; return nil }); err == nil {
		t.Fatal("accepted the tunnel write token for analytics")
	}
}
