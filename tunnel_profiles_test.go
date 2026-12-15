package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/fakes"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/profiles"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/server"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

type offlineProfileSource struct{ reads atomic.Int32 }

func (s *offlineProfileSource) Routers(context.Context) ([]traefik.Router, error) {
	s.reads.Add(1)
	return nil, nil
}

func TestTenProfilesRestoreSeparateStateAndActivationIntent(t *testing.T) {
	cfg := &config.Config{
		CloudflareAPIBase: config.DefaultCloudflareAPI, DataDir: t.TempDir(),
		TunnelProfilesKey: make([]byte, 32), PangolinAPIEndpoint: "http://test-pangolin:3001",
		TraefikServiceEndpoint: "https://test-traefik:443", TraefikEntrypoints: []string{"websecure"},
		Dashboard: config.Dashboard{Addr: "127.0.0.1:8080", Auth: config.AuthPassword, Password: "test-profile-dashboard"},
	}
	upstream := &offlineProfileSource{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d, err := newTunnelDirectory(t.Context(), cfg, upstream, log)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 10 {
		n := i + 1
		p, err := d.Create(profiles.Profile{
			Label: fmt.Sprintf("Tunnel %d", n), AccountID: fmt.Sprintf("%032x", 1),
			TunnelID: fmt.Sprintf("00000000-0000-4000-8000-%012x", n), Token: "fixture-only",
			Zones: []profiles.Zone{{ID: fmt.Sprintf("%032x", 2), Domain: fmt.Sprintf("domain%d.example.net", n)}},
		})
		if err != nil || p.Active {
			t.Fatalf("new profile was not inactive: %v", err)
		}
		ids = append(ids, p.ID)
		if !d.With(p.ID, func(rt server.ProfileScope) {
			if err := rt.Store.Update(func(s *store.State) error { s.Paused = i%2 == 0; return nil }); err != nil {
				t.Fatal(err)
			}
		}) {
			t.Fatal("missing separate store")
		}
		// Seed durable activation intent without starting remote workers in this test.
		if _, err = d.registry.Update(p.ID, func(v *profiles.Profile) error { v.Active = i%3 == 0; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	restored, err := newTunnelDirectory(t.Context(), cfg, upstream, log)
	if err != nil {
		t.Fatal(err)
	}
	if len(restored.List()) != 10 || upstream.reads.Load() != 0 {
		t.Fatal("restoring settings must not start provider traffic")
	}
	for i, id := range ids {
		if !restored.With(id, func(s server.ProfileScope) {
			if s.Active != (i%3 == 0) || s.Store.Snapshot().Paused != (i%2 == 0) || s.Config.Zones[0].Domain != fmt.Sprintf("domain%d.example.net", i+1) {
				t.Fatal("activation, pause, or domain lost profile isolation across restart")
			}
		}) {
			t.Fatal("missing restored profile")
		}
	}
	t.Log("10 profiles restored with independent activation intent, domain maps and pause journals")
}

func TestProfileActivationValidatesBeforeAWorkerCanWrite(t *testing.T) {
	const account = "00000000000000000000000000000001"
	const zone = "00000000000000000000000000000002"
	const tunnel = "00000000-0000-4000-8000-000000000003"
	const secret = "fixture-token"
	cfg := &config.Config{
		CloudflareAPIBase: config.DefaultCloudflareAPI, DataDir: t.TempDir(),
		TunnelProfilesKey: make([]byte, 32), PangolinAPIEndpoint: "http://fixture:3001",
		TraefikServiceEndpoint: "https://fixture:443", TraefikEntrypoints: []string{"websecure"},
		Dashboard:    config.Dashboard{Addr: "127.0.0.1:8080", Auth: config.AuthPassword, Password: "test-profile-dashboard"},
		PollInterval: time.Second,
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	src := &offlineProfileSource{}
	d, err := newTunnelDirectory(ctx, cfg, src, log)
	if err != nil {
		t.Fatal(err)
	}
	view, err := d.Create(profiles.Profile{Label: "Fixture", AccountID: account, TunnelID: tunnel,
		Token: secret, Zones: []profiles.Zone{{ID: zone, Domain: "apps.example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	var mismatch atomic.Bool
	mismatch.Store(true)
	fake := fakes.NewCloudflare(secret, account, tunnel, zone)
	httpd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/zones/"+zone {
			name := "example.com"
			if mismatch.Load() {
				name = "unrelated.example.net"
			}
			w.Header().Set("Content-Type", "application/json")
			if _, err := fmt.Fprintf(w, `{"success":true,"result":{"id":%q,"name":%q,"account":{"id":%q}}}`, zone, name, account); err != nil {
				t.Error(err)
			}
			return
		}
		fake.ServeHTTP(w, r)
	}))
	defer httpd.Close()
	rt := d.runtimes[view.ID]
	rt.cloud = cloudflare.New(httpd.URL, secret, account, tunnel)
	rt.engine = reconcile.New(rt.cfg, src, rt.cloud, rt.state, log)
	if _, err := d.SetActive(ctx, view.ID, true); err == nil || len(fake.Requests()) != 0 || rt.cancel != nil {
		t.Fatal("wrong zone enabled a worker or made provider writes")
	}
	mismatch.Store(false)
	if v, err := d.SetActive(ctx, view.ID, true); err != nil || !v.Active {
		t.Fatalf("valid scope did not activate: %v", err)
	}
	if _, err := d.Update(view.ID, server.ProfileEdit{Token: "replacement-fixture"}); err == nil {
		t.Fatal("live replacement should require deactivation")
	}
	if changed, err := d.Update(view.ID, server.ProfileEdit{AnalyticsToken: "fixture-analytics-only"}); err != nil ||
		!changed.Active || !changed.HasAnalyticsToken || d.runtimes[view.ID] != rt {
		t.Fatalf("analytics rotation should not restart or replace the active tunnel: %v", err)
	}
	if v, err := d.SetActive(ctx, view.ID, false); err != nil || v.Active {
		t.Fatalf("profile not deactivated: %v", err)
	}
	if len(fake.Requests()) != 0 {
		t.Fatal("empty-source activation or deactivation changed Cloudflare")
	}
	if _, err := d.Update(view.ID, server.ProfileEdit{Token: "replacement-fixture"}); err != nil {
		t.Fatalf("inactive rotation failed: %v", err)
	}
	if p, _ := d.registry.Get(view.ID); p.Token != "replacement-fixture" || p.Active {
		t.Fatal("rotation altered activation or used stale token")
	}
	t.Log("wrong zone failed before writes; verified scope activated, stopped, and accepted inactive token replacement")
}
