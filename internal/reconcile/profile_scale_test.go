package reconcile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

type countedRouterSource struct {
	calls atomic.Int32
	rows  []traefik.Router
	err   error
}

func (s *countedRouterSource) Routers(context.Context) ([]traefik.Router, error) {
	s.calls.Add(1)
	return s.rows, s.err
}

func TestTenPangolinTunnelProfilesUseOneRouterSnapshot(t *testing.T) {
	const count = 10
	var routes []traefik.Router
	for i := 0; i < count; i++ {
		routes = append(routes, router(fmt.Sprintf("app-%d", i), fmt.Sprintf("Host(`app%d.domain%d.example.net`)", i, i)))
	}
	routes = append(routes, router("extra", "Host(`second.additional.example.org`)"))
	source := &countedRouterSource{rows: routes}
	shared := NewSharedSource(source, 2*time.Second)
	now := time.Date(2026, time.December, 15, 0, 0, 0, 0, time.UTC)
	shared.now = func() time.Time { return now }
	var engines [count]*Engine
	var providers [count]*fakeCF
	for i := range count {
		cfg := testConfig()
		cfg.PangolinAPIEndpoint = "http://fixture:3001"
		cfg.IsolatedTunnelProfile = true
		cfg.EnableDNSCleanup = false
		cfg.CloudflareTunnelID = fmt.Sprintf("test-tunnel-%02d", i)
		cfg.Zones = []config.Zone{{ID: "shared-zone", Domain: fmt.Sprintf("domain%d.example.net", i)}}
		if i == 0 {
			cfg.Zones = append(cfg.Zones, config.Zone{ID: "another-zone", Domain: "additional.example.org"})
		}
		e, _, cf, _ := newEngine(t, cfg)
		e.src = shared
		engines[i], providers[i] = e, cf
	}
	providers[4].failRead["ingress"] = errors.New("one tunnel provider is unavailable")
	var wg sync.WaitGroup
	for i, e := range engines {
		wg.Go(func() {
			_, err := e.SyncNow(t.Context(), TriggerStartup)
			if (err != nil) != (i == 4) {
				t.Errorf("tunnel %d returned %v", i, err)
			}
		})
	}
	wg.Wait()
	if got := source.calls.Load(); got != 1 {
		t.Fatalf("ten profiles made %d source reads in one window", got)
	}
	for i, cf := range providers {
		if i == 4 {
			if got := cf.takeCalls(); len(got) != 0 {
				t.Fatalf("unavailable tunnel wrote %v", got)
			}
			continue
		}
		want := []string{fmt.Sprintf("app%d.domain%d.example.net", i, i)}
		if i == 0 {
			want = append(want, "second.additional.example.org")
		}
		got := cf.hostnames()
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("tunnel %d published %v; expected %v", i, got, want)
		}
		for _, byZone := range cf.records {
			for _, r := range byZone {
				if !slices.Contains(want, r.Name) || r.Content != engines[i].cfg.TunnelTarget() {
					t.Fatalf("wrong DNS assignment for tunnel %d: %+v", i, r)
				}
			}
		}
		cf.takeCalls()
	}
	now = now.Add(3 * time.Second)
	source.err = errors.New("Pangolin is unavailable")
	for i, e := range engines {
		if _, err := e.SyncNow(t.Context(), TriggerManual); err == nil || len(providers[i].takeCalls()) != 0 {
			t.Fatalf("unexpected stale-snapshot mutation in tunnel %d", i)
		}
	}
	if got := source.calls.Load(); got != 2 {
		t.Fatalf("ten profiles made %d total reads after expiry", got)
	}
	t.Log("10 independent tunnels, 11 domains, 1 source read per window; isolated and shared outages produced no writes")
}

func TestSharedSourceSnapshotsCannotBeMutatedByAnotherProfile(t *testing.T) {
	upstream := &countedRouterSource{rows: []traefik.Router{{
		EntryPoints: []string{"https"}, Middlewares: []string{"auth"},
		TLS: &traefik.RouterTLS{Domains: []traefik.DomainEntry{{SANs: []string{"app.example.com"}}}},
	}}}
	s := NewSharedSource(upstream, time.Minute)
	first, err := s.Routers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	first[0].EntryPoints[0] = "different"
	first[0].Middlewares[0] = "different"
	first[0].TLS.Domains[0].SANs[0] = "different"
	second, err := s.Routers(t.Context())
	if err != nil || second[0].EntryPoints[0] != "https" || second[0].Middlewares[0] != "auth" ||
		second[0].TLS.Domains[0].SANs[0] != "app.example.com" {
		t.Fatal("one consumer modified another profile's router snapshot")
	}
}
