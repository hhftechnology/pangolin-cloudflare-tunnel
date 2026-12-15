package profiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

func key(fill byte) []byte { return bytes.Repeat([]byte{fill}, 32) }

func fixture(n int, domain string) Profile {
	return Profile{
		Label: fmt.Sprintf("Lab %d", n), AccountID: strings.Repeat("A", 32),
		TunnelID: fmt.Sprintf("00000000-0000-4000-8000-%012x", n),
		Zones:    []Zone{{ID: strings.Repeat("B", 32), Domain: domain}},
		Token:    "synthetic-tunnel-credential",
	}
}

func temporary(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "profiles.json")
	s, err := Open(path, key(1))
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func TestPrivatePersistedProfilesUseFreshNonces(t *testing.T) {
	s, path := temporary(t)
	in := fixture(1, " Tunnel.Example.COM. ")
	in.Label = "  Lab A  "
	in.AccessTeam, in.AccessToken = " Team.CloudflareAccess.COM. ", "synthetic-access-credential"
	created, err := s.Create(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Label != "Lab A" || created.AccountID != strings.Repeat("a", 32) ||
		created.Zones[0] != (Zone{ID: strings.Repeat("b", 32), Domain: "tunnel.example.com"}) ||
		created.AccessTeam != "team" || created.AccessToken != in.AccessToken {
		t.Fatalf("profile fields were not normalized as expected")
	}
	if got := in.Zones[0].Domain; got != " Tunnel.Example.COM. " {
		t.Fatal("create modified caller input")
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, phrase := range []string{in.Token, in.AccessToken, created.Label, created.Zones[0].Domain, created.TunnelID, created.ID} {
		if bytes.Contains(before, []byte(phrase)) {
			t.Fatal("private data persisted in plaintext")
		}
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("registry file is not private: %v", err)
	}
	updated, err := s.Update(created.ID, func(p *Profile) error { p.Active = true; return nil })
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var a, b envelope
	if json.Unmarshal(before, &a) != nil || json.Unmarshal(after, &b) != nil || bytes.Equal(a.Nonce, b.Nonce) {
		t.Fatal("registry writes must use independently generated nonces")
	}
	reopened, err := Open(path, key(1))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reopened.Get(created.ID); !ok || !reflect.DeepEqual(got, updated) {
		t.Fatal("encrypted profile did not round trip")
	}
}

func TestWrongKeyAndTamperingFailClosed(t *testing.T) {
	s, path := temporary(t)
	if _, err := s.Create(fixture(1, "a.example.com"), nil); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const credential = "synthetic-tunnel-credential"
	assertRejected := func(k []byte) {
		t.Helper()
		got, err := Open(path, k)
		if got != nil || err == nil || strings.Contains(err.Error(), credential) {
			t.Fatalf("invalid registry did not fail closed")
		}
	}
	assertRejected(key(2))
	unchanged, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, unchanged) {
		t.Fatal("wrong-key attempt altered registry")
	}
	for _, mutate := range []func(*envelope){
		func(e *envelope) { e.Version++ },
		func(e *envelope) { e.Nonce[0] ^= 1 },
		func(e *envelope) { e.Ciphertext[0] ^= 1 },
		func(e *envelope) { e.Nonce = nil },
	} {
		var e envelope
		if err := json.Unmarshal(before, &e); err != nil {
			t.Fatal(err)
		}
		mutate(&e)
		bad, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		assertRejected(key(1))
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(after, bad) {
			t.Fatal("opening corrupt data must not rewrite it")
		}
	}
}

func TestUnsafeFilesAndOversizeFilesAreRejected(t *testing.T) {
	_, path := temporary(t)
	if _, err := Open(path, key(1)[:31]); err == nil {
		t.Fatal("weak encryption key accepted")
	}
	data := bytes.Repeat([]byte{'x'}, maxFileBytes+1)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, key(1)); err == nil || !strings.Contains(err.Error(), "size") {
		t.Fatal("oversize registry not rejected")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, key(1)); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatal("world-readable registry not rejected")
	}
	link := path + ".link"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link, key(1)); err == nil || !strings.Contains(err.Error(), "regular") {
		t.Fatal("symlink registry not rejected")
	}
}

func TestProfilesRejectDuplicateScopesAndLegacyConflicts(t *testing.T) {
	s, _ := temporary(t)
	initial := fixture(1, "one.example.com")
	if _, err := s.Create(initial, nil); err != nil {
		t.Fatal(err)
	}
	// Two siblings may use the same zone ID; they may not overlap by label.
	sibling := fixture(2, "two.example.com")
	if _, err := s.Create(sibling, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		n      int
		domain string
		want   error
	}{
		{1, "unrelated.test", ErrDuplicate},
		{3, "one.example.com", ErrOverlap},
		{3, "sub.one.example.com", ErrOverlap},
		{3, "example.com", ErrOverlap},
	} {
		if _, err := s.Create(fixture(tc.n, tc.domain), nil); !errors.Is(err, tc.want) {
			t.Fatalf("%s: expected scope conflict, got %v", tc.domain, err)
		}
	}
	legacy := fixture(9, " EXAMPLE.ORG. ")
	if _, err := s.Create(fixture(9, "different.test"), &legacy); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("did not reject same environment tunnel: %v", err)
	}
	if _, err := s.Create(fixture(8, "sub.example.org"), &legacy); !errors.Is(err, ErrOverlap) {
		t.Fatalf("did not reject overlap with environment profile: %v", err)
	}
	if err := s.CheckLegacy(&initial); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("existing profile collision not detected: %v", err)
	}
	legacy.Zones[0].Domain = " example.COM. "
	if err := s.CheckLegacy(&legacy); !errors.Is(err, ErrOverlap) {
		t.Fatalf("existing scope overlap not detected: %v", err)
	}
	legacy.Zones[0].Domain = ""
	if err := s.CheckLegacy(&legacy); !errors.Is(err, ErrOverlap) {
		t.Fatalf("unrestricted environment scope did not block saved profiles: %v", err)
	}
	if _, err := s.Create(fixture(4, "different.test"), &legacy); !errors.Is(err, ErrOverlap) {
		t.Fatalf("unrestricted environment scope did not block new profiles: %v", err)
	}
	if len(s.List()) != 2 {
		t.Fatal("rejected profile changed registry")
	}
}

func TestValidationKeepsSecretsOutOfErrors(t *testing.T) {
	s, _ := temporary(t)
	const untrusted = "test-secret-marker"
	for name, mutate := range map[string]func(*Profile){
		"bad ID":       func(p *Profile) { p.ID = untrusted },
		"bad account":  func(p *Profile) { p.AccountID = untrusted },
		"bad tunnel":   func(p *Profile) { p.TunnelID = untrusted },
		"bad domain":   func(p *Profile) { p.Zones[0].Domain = "*." + untrusted + ".com" },
		"bad label":    func(p *Profile) { p.Label = untrusted + "\x01" },
		"bad zone":     func(p *Profile) { p.Zones[0].ID = untrusted },
		"too long":     func(p *Profile) { p.Token = untrusted + strings.Repeat("x", maxTokenBytes) },
		"header chars": func(p *Profile) { p.Token = untrusted + "\r\n" },
		"bad team":     func(p *Profile) { p.AccessTeam, p.AccessToken = untrusted+".test", p.Token },
		"equal tokens": func(p *Profile) { p.AccessTeam, p.AccessToken = "team", p.Token },
		"missing team": func(p *Profile) { p.AccessToken = untrusted },
		"no zones":     func(p *Profile) { p.Zones = nil },
		"too many":     func(p *Profile) { p.Zones = make([]Zone, maxZones+1) },
		"overlap": func(p *Profile) {
			p.Zones = append(p.Zones, Zone{ID: strings.Repeat("b", 32), Domain: "sub.one.example.com"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := fixture(1, "one.example.com")
			mutate(&p)
			if _, err := s.Create(p, nil); err == nil || strings.Contains(err.Error(), untrusted) {
				t.Fatal("invalid profile was accepted or its contents were disclosed")
			}
		})
	}
}

func TestUpdateIsImmutableAndReturnsCopies(t *testing.T) {
	s, _ := temporary(t)
	p := fixture(1, "one.example.com")
	p.Active = true
	created, err := s.Create(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	listed := s.List()
	listed[0].Zones[0].Domain = "other.example.com"
	fetched, _ := s.Get(created.ID)
	fetched.Zones[0].Domain = "other.example.com"
	created.Zones[0].Domain = "different.example.com"
	got, _ := s.Get(created.ID)
	if got.Zones[0].Domain != p.Zones[0].Domain {
		t.Fatal("returned profile aliases the store")
	}
	if _, err := s.Update(created.ID, func(q *Profile) error {
		q.Zones[0].Domain = "different.example.com"
		return nil
	}); err == nil {
		t.Fatal("changed assigned DNS scope")
	}
	if _, err := s.Update(created.ID, func(q *Profile) error {
		q.Active = false
		q.Token = "new-synthetic-credential"
		return nil
	}); err == nil {
		t.Fatal("credentials changed while previously active")
	}
	callbackErr := errors.New("callback declined")
	if _, err := s.Update(created.ID, func(q *Profile) error { q.Active = false; return callbackErr }); !errors.Is(err, callbackErr) {
		t.Fatal("lost callback error")
	}
	if got, _ := s.Get(created.ID); !got.Active || got.Token != p.Token {
		t.Fatal("failed edit changed profile")
	}
	if _, err := s.Update(created.ID, func(q *Profile) error { q.Active = false; q.Label = "Testing"; return nil }); err != nil {
		t.Fatal(err)
	}
	var escaped *Profile
	updated, err := s.Update(created.ID, func(q *Profile) error {
		q.Token = "new-synthetic-credential"
		escaped = q
		return nil
	})
	if err != nil || updated.Token == p.Token || updated.Label != "Testing" {
		t.Fatal("disabled profile did not accept valid changes")
	}
	escaped.Zones[0].Domain = "escaped.example.com"
	got, _ = s.Get(created.ID)
	if got.Zones[0].Domain != p.Zones[0].Domain {
		t.Fatal("edit callback could mutate saved profile later")
	}
	if _, err := s.Update("missing", func(*Profile) error { return nil }); !errors.Is(err, ErrNotFound) {
		t.Fatal("missing profile not reported")
	}
}

func TestFailedWriteDoesNotChangeVisibleRegistry(t *testing.T) {
	s, path := temporary(t)
	p, err := s.Create(fixture(1, "a.example.com"), nil)
	if err != nil {
		t.Fatal(err)
	}
	backup := path + ".backup"
	if err := os.Rename(path, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(p.ID, func(q *Profile) error { q.Label = "Failed update"; return nil }); err == nil {
		t.Fatal("atomic rename over a directory appeared to succeed")
	}
	still, _ := s.Get(p.ID)
	if still.Label != p.Label {
		t.Fatal("failed write modified in-memory profile")
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || slices.ContainsFunc(files, func(x os.DirEntry) bool { return strings.HasPrefix(x.Name(), ".profiles-") }) {
		t.Fatal("failed write did not clean up its private temporary file")
	}
	unchanged, err := Open(backup, key(1))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := unchanged.Get(p.ID); !reflect.DeepEqual(got, p) {
		t.Fatal("failed write altered saved profile")
	}
}

func TestLimitAndConcurrentConflictsAreAtomic(t *testing.T) {
	s, path := temporary(t)
	var wg sync.WaitGroup
	ch := make(chan error, MaxProfiles+4)
	for n := 1; n <= cap(ch); n++ {
		wg.Go(func() {
			_, err := s.Create(fixture(n, fmt.Sprintf("t%d.example.com", n)), nil)
			ch <- err
		})
	}
	wg.Wait()
	close(ch)
	succeeded := 0
	for err := range ch {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrCapacity) {
			t.Fatalf("unexpected concurrent write error: %v", err)
		}
	}
	if succeeded != MaxProfiles {
		t.Fatalf("created %d profiles", succeeded)
	}
	got, err := Open(path, key(1))
	if err != nil || !reflect.DeepEqual(got.List(), s.List()) {
		t.Fatalf("memory and disk disagree: %v", err)
	}
}
