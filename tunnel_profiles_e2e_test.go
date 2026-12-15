package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/fakes"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/server"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

type staticSource []traefik.Router

func (s staticSource) Routers(context.Context) ([]traefik.Router, error) { return slices.Clone(s), nil }

// dashboardClient signs in to the real dashboard handler and sends
// requests the way the browser does: session cookie, same origin, CSRF.
type dashboardClient struct {
	t    *testing.T
	base string
	http *http.Client
	csrf string
}

func (c *dashboardClient) do(method, path, profile string, body any, out any) int {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, r)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Origin", c.base)
	req.Header.Set("Content-Type", "application/json")
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	if profile != "" {
		req.Header.Set("X-PCT-Profile", profile)
	}
	res, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if out != nil && res.StatusCode < 300 {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			c.t.Fatal(err)
		}
	}
	return res.StatusCode
}

// E1: a tunnel profile is created, activated, synced and deactivated
// through the dashboard API with the real encrypted profile store and a
// per-profile engine against the fake Cloudflare API.
func TestTunnelProfileLifecycleThroughTheDashboard(t *testing.T) {
	const account = "00000000000000000000000000000001"
	const zone = "00000000000000000000000000000002"
	const tunnel = "00000000-0000-4000-8000-000000000003"
	const secret = "fixture-token"
	cfg := &config.Config{
		CloudflareAPIBase: config.DefaultCloudflareAPI, DataDir: t.TempDir(),
		TunnelProfilesKey: make([]byte, 32), TraefikAPIEndpoint: "http://fixture:8080/api",
		TraefikServiceEndpoint: "https://fixture:443", TraefikEntrypoints: []string{"websecure"},
		Dashboard:    config.Dashboard{Addr: "127.0.0.1:8080", Auth: config.AuthPassword, Password: "test-profile-dashboard"},
		PollInterval: 100 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	src := staticSource{{Name: "web@file", Provider: "file", Rule: "Host(`web.apps.example.com`)", Status: "enabled",
		EntryPoints: []string{"websecure"}, Service: "web@file", TLS: &traefik.RouterTLS{}}}
	d, err := newTunnelDirectory(ctx, cfg, src, log)
	if err != nil {
		t.Fatal(err)
	}
	fake := fakes.NewCloudflare(secret, account, tunnel, zone)
	cf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/zones/"+zone {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"success":true,"result":{"id":%q,"name":"example.com","account":{"id":%q}}}`, zone, account)
			return
		}
		fake.ServeHTTP(w, r)
	}))
	defer cf.Close()

	dash := httptest.NewServer(server.New(server.Options{Config: cfg, Engine: dashboardOnlyEngine{}, Log: log,
		Version: "test", Profiles: d}))
	defer dash.Close()
	jar, _ := cookiejar.New(nil)
	c := &dashboardClient{t: t, base: dash.URL, http: &http.Client{Jar: jar, Timeout: 20 * time.Second}}
	var session struct {
		CSRFToken string `json:"csrfToken"`
	}
	if code := c.do("POST", "/api/login", "", map[string]string{"password": cfg.Dashboard.Password}, &session); code != 200 {
		t.Fatalf("sign-in: %d", code)
	}
	c.csrf = session.CSRFToken

	var created struct {
		ID     string `json:"id"`
		Active bool   `json:"active"`
	}
	if code := c.do("POST", "/api/profiles", "", map[string]any{"label": "Lab", "accountId": account, "tunnelId": tunnel,
		"token": secret, "zones": []map[string]string{{"id": zone, "domain": "apps.example.com"}}}, &created); code != 201 {
		t.Fatalf("create profile: %d", code)
	}
	if created.ID == "" || created.Active {
		t.Fatalf("created %+v", created)
	}
	// Point this profile at the fake API; profiles always use the real one.
	rt := d.runtimes[created.ID]
	rt.cloud = cloudflare.New(cf.URL, secret, account, tunnel)
	rt.engine = reconcile.New(rt.cfg, src, rt.cloud, rt.state, log)

	if code := c.do("POST", "/api/sync", created.ID, nil, nil); code != http.StatusConflict {
		t.Fatalf("sync on an inactive profile: %d", code)
	}
	if code := c.do("POST", "/api/profiles/"+created.ID+"/activate", "", nil, &created); code != 200 || !created.Active {
		t.Fatalf("activate: %d %+v", code, created)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !slices.ContainsFunc(fake.Ingress(), func(r cloudflare.IngressRule) bool { return r.Hostname == "web.apps.example.com" }) {
		if time.Now().After(deadline) {
			t.Fatalf("the profile's engine never published its route: %+v", fake.Ingress())
		}
		time.Sleep(50 * time.Millisecond)
	}
	var state struct {
		Status struct {
			Hosts []struct {
				Hostname string `json:"hostname"`
			} `json:"hosts"`
		} `json:"status"`
	}
	if code := c.do("GET", "/api/state", created.ID, nil, &state); code != 200 || len(state.Status.Hosts) != 1 ||
		state.Status.Hosts[0].Hostname != "web.apps.example.com" {
		t.Fatalf("profile state: %d %+v", code, state)
	}
	if code := c.do("POST", "/api/profiles/"+created.ID+"/deactivate", "", nil, &created); code != 200 || created.Active {
		t.Fatalf("deactivate: %d %+v", code, created)
	}
	if code := c.do("PUT", "/api/pause", created.ID, map[string]bool{"paused": true}, nil); code != http.StatusConflict {
		t.Fatalf("write to a deactivated profile: %d", code)
	}
	var list struct {
		Profiles []struct {
			ID     string `json:"id"`
			Active bool   `json:"active"`
			Token  string `json:"token"`
		} `json:"profiles"`
	}
	if code := c.do("GET", "/api/profiles", "", nil, &list); code != 200 || len(list.Profiles) != 1 || list.Profiles[0].Active || list.Profiles[0].Token != "" {
		t.Fatalf("profile list: %d %+v", code, list)
	}
}
