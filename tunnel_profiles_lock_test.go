package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/profiles"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/server"
)

func lockTestDirectory(t *testing.T) (*tunnelDirectory, string) {
	t.Helper()
	cfg := &config.Config{
		CloudflareAPIBase: config.DefaultCloudflareAPI, DataDir: t.TempDir(),
		TunnelProfilesKey: make([]byte, 32), PangolinAPIEndpoint: "http://fixture:3001",
		TraefikServiceEndpoint: "https://fixture:443", TraefikEntrypoints: []string{"websecure"},
		Dashboard:    config.Dashboard{Addr: "127.0.0.1:8080", Auth: config.AuthPassword, Password: "test-profile-dashboard"},
		PollInterval: time.Second,
	}
	d, err := newTunnelDirectory(t.Context(), cfg, &offlineProfileSource{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	view, err := d.Create(profiles.Profile{Label: "Fixture", AccountID: "00000000000000000000000000000001",
		TunnelID: "00000000-0000-4000-8000-000000000003", Token: "fixture-token",
		Zones: []profiles.Zone{{ID: "00000000000000000000000000000002", Domain: "apps.example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	return d, view.ID
}

// G1: while a deactivated profile's engine finishes its sync, the rest of
// the profile API and the Traffic scopes keep answering.
func TestDeactivateDoesNotHoldTheDirectoryWhileTheEngineStops(t *testing.T) {
	d, id := lockTestDirectory(t)
	if _, err := d.registry.Update(id, func(p *profiles.Profile) error { p.Active = true; return nil }); err != nil {
		t.Fatal(err)
	}
	rt := d.runtimes[id]
	stopped := make(chan struct{})
	rt.cancel, rt.done = func() {}, stopped // an engine still inside a sync

	result := make(chan error, 1)
	go func() {
		v, err := d.SetActive(t.Context(), id, false)
		if err == nil && v.Active {
			err = context.Canceled
		}
		result <- err
	}()
	// Wait until the deactivate has marked the profile and is waiting for
	// the engine.
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if p, _ := d.registry.Get(id); !p.Active {
			break
		}
		if time.Now().After(deadline) {
			close(stopped)
			t.Fatal("profile still active while it stops")
		}
	}
	answered := make(chan struct{})
	go func() {
		d.List()
		d.With(id, func(server.ProfileScope) {})
		trafficScopes(&config.Config{}, nil, d)
		close(answered)
	}()
	select {
	case <-answered:
	case <-time.After(2 * time.Second):
		close(stopped)
		t.Fatal("the profile list waited for the stopping engine")
	}
	// A new activation must not start a second worker on the same engine.
	if _, err := d.SetActive(t.Context(), id, true); err == nil || !strings.Contains(err.Error(), "stopping") {
		t.Errorf("activation while the old worker runs: %v", err)
	}
	close(stopped)
	if err := <-result; err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if rt.cancel != nil {
		t.Error("cancel kept after stop")
	}
}

// G2: a deactivate sent while activation is still checking the provider
// cancels the activation instead of being lost.
func TestDeactivateDuringActivationCancelsIt(t *testing.T) {
	d, id := lockTestDirectory(t)
	reached := make(chan struct{}, 1)
	httpd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reached <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer httpd.Close()
	rt := d.runtimes[id]
	rt.cloud = cloudflare.New(httpd.URL, "fixture-token", rt.cfg.CloudflareAccountID, rt.cfg.CloudflareTunnelID)

	result := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() {
		_, err := d.SetActive(ctx, id, true)
		result <- err
	}()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("activation never reached the provider")
	}
	v, err := d.SetActive(t.Context(), id, false)
	if err != nil || v.Active {
		t.Fatalf("deactivate during activation: %v %+v", err, v)
	}
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "cancel") {
			t.Errorf("activation should report it was cancelled: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("activation did not stop")
	}
	if p, _ := d.registry.Get(id); p.Active || rt.cancel != nil {
		t.Error("the tunnel started after the user deactivated it")
	}
}
