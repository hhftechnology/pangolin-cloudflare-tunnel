package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/profiles"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

type fixtureDirectory struct {
	scopes  map[string]ProfileScope
	created []profiles.Profile
}

func (f *fixtureDirectory) List() []ProfileView {
	r := []ProfileView{}
	for _, p := range f.created {
		r = append(r, ProfileInfo(p))
	}
	return r
}

func (f *fixtureDirectory) Create(p profiles.Profile) (ProfileView, error) {
	p.ID = "new-profile"
	f.created = append(f.created, p)
	return ProfileInfo(p), nil
}

func (*fixtureDirectory) Update(string, ProfileEdit) (ProfileView, error) {
	return ProfileView{}, errors.New("not called")
}
func (*fixtureDirectory) SetActive(context.Context, string, bool) (ProfileView, error) {
	return ProfileView{}, errors.New("not called")
}

func (f *fixtureDirectory) With(id string, fn func(ProfileScope)) bool {
	scope, ok := f.scopes[id]
	if ok {
		fn(scope)
	}
	return ok
}

func TestProfileEndpointsShareLoginButKeepScopesSeparate(t *testing.T) {
	cfg := testConfig(config.AuthPassword, password)
	h := newHarness(t, cfg, nil)
	d := &fixtureDirectory{scopes: map[string]ProfileScope{}}
	for _, id := range []string{"alpha", "beta"} {
		s, _, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		deployment := *cfg
		deployment.CloudflareTunnelID = "fixture-" + id
		d.scopes[id] = ProfileScope{Config: &deployment, Store: s, Engine: &fakeEngine{healthy: true}, Active: id == "alpha"}
	}
	h.srv.Close()
	h.srv = httptest.NewServer(New(Options{Config: cfg, Engine: h.engine, Store: h.store, Profiles: d, Now: h.clock}))
	t.Cleanup(h.srv.Close)
	req := func(method, path string, body any, id, origin string, want int) map[string]any {
		t.Helper()
		hdr := map[string]string{}
		if id != "" {
			hdr["X-PCT-Profile"] = id
		}
		if origin != "" {
			hdr["Origin"] = origin
		}
		res, out := h.do(method, path, body, hdr)
		if res.StatusCode != want {
			t.Fatalf("%s %s got %d, want %d: %v", method, path, res.StatusCode, want, out)
		}
		return out
	}
	req("GET", "/api/profiles", nil, "", "", 401)
	req("GET", "/api/state", nil, "alpha", "", 401)
	h.login()
	for _, id := range []string{"alpha", "beta"} {
		out := req("GET", "/api/state", nil, id, "", 200)
		s, ok := out["settings"].(map[string]any)
		if !ok || s["tunnelId"] != "fixture-"+id {
			t.Fatalf("cross-profile state %v", out)
		}
	}
	req("GET", "/api/state", nil, "unknown", "", 404)
	req("GET", "/api/plan", nil, "beta", "", 200)
	req("PUT", "/api/pause", map[string]bool{"paused": true}, "beta", h.srv.URL, 409)
	req("PUT", "/api/pause", map[string]bool{"paused": true}, "alpha", h.srv.URL, 200)
	if !d.scopes["alpha"].Store.Snapshot().Paused || d.scopes["beta"].Store.Snapshot().Paused || h.store.Snapshot().Paused {
		t.Fatal("scoped write affected the wrong tunnel")
	}
	newProfile := map[string]any{"label": "Test", "accountId": "acct", "tunnelId": "test-id",
		"token": "fixture-api-secret", "accessTeam": "test-team", "accessToken": "fixture-access-secret",
		"zones": []map[string]string{{"id": "zone", "domain": "example.org"}}}
	req("POST", "/api/profiles", newProfile, "", "https://external.example", 403)
	req("POST", "/api/profiles", newProfile, "", "", 403)
	out := req("POST", "/api/profiles", newProfile, "", h.srv.URL, 201)
	if got := d.created; len(got) != 1 || got[0].Active || got[0].Token != "fixture-api-secret" {
		t.Fatalf("unexpected saved profile count or privileges")
	}
	catalog := req("GET", "/api/profiles", nil, "beta", "", 200)
	for _, value := range []map[string]any{out, catalog} {
		raw, err := json.Marshal(value)
		if err != nil || slices.ContainsFunc([]string{"fixture-api-secret", "fixture-access-secret"}, func(s string) bool { return strings.Contains(string(raw), s) }) {
			t.Fatal("public profile response leaked a write-only secret")
		}
	}
}
