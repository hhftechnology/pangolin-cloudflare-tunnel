package reconcile

import (
	"errors"
	"slices"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

func TestOnePangolinSourcePublishesDisjointTunnelProfiles(t *testing.T) {
	routers := []traefik.Router{
		router("a", "Host(`a.example.com`)"),
		router("b", "Host(`b.example.org`)"),
		router("c", "Host(`c.example.net`)"),
	}
	for _, tc := range []struct {
		zones []config.Zone
		want  []string
	}{
		{[]config.Zone{{ID: "zone1", Domain: "example.com"}, {ID: "zone2", Domain: "example.org"}}, []string{"a.example.com", "b.example.org"}},
		{[]config.Zone{{ID: "zone3", Domain: "example.net"}}, []string{"c.example.net"}},
	} {
		cfg := testConfig()
		cfg.PangolinAPIEndpoint = "http://pangolin:3001"
		cfg.Zones = tc.zones
		cfg.IsolatedTunnelProfile = true
		cfg.EnableDNSCleanup = false
		e, src, cf, _ := newEngine(t, cfg)
		src.set(routers, nil)
		manual := cloudflare.IngressRule{Hostname: "operator.example.edu", Service: cfg.TraefikServiceEndpoint}
		cf.ingress = slices.Insert(cf.ingress, 0, manual)
		if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
			t.Fatal(err)
		}
		hosts := e.Status().Hosts
		if len(hosts) != len(tc.want) {
			t.Fatalf("wrong host count: %v", hosts)
		}
		for i, host := range hosts {
			if host.Hostname != tc.want[i] || host.Source != "pangolin" {
				t.Fatalf("leaked route across scopes: %+v", host)
			}
		}
		if !cloudflare.SameIngress(cf.ingress[:1], []cloudflare.IngressRule{manual}) {
			t.Fatal("a profile adopted an unrelated route pointing to the shared service")
		}
	}
}

func TestIsolatedProfileDoesNotAdoptExistingMatchingOrigin(t *testing.T) {
	cfg := testConfig()
	cfg.IsolatedTunnelProfile = true
	e, src, cf, _ := newEngine(t, cfg)
	src.set([]traefik.Router{router("existing", "Host(`existing.example.com`)")}, nil)
	cf.ingress = slices.Insert(cf.ingress, 0, cloudflare.IngressRule{Hostname: "existing.example.com", Service: cfg.TraefikServiceEndpoint})
	if _, err := e.Preview(t.Context()); err == nil {
		t.Fatal("expected explicit conflict for a route outside the journal")
	}
	if len(cf.takeCalls()) != 0 {
		t.Fatal("preview wrote a route")
	}
}

func TestOneProfileReadOutageDoesNotChangeTheOther(t *testing.T) {
	makeProfile := func(domain string) (*Engine, *fakeSource, *fakeCF) {
		cfg := testConfig()
		cfg.Zones = []config.Zone{{ID: "zone1", Domain: domain}}
		cfg.IsolatedTunnelProfile = true
		e, src, cf, _ := newEngine(t, cfg)
		src.set([]traefik.Router{router("app", "Host(`a."+domain+"`)")}, nil)
		return e, src, cf
	}
	a, _, aCF := makeProfile("example.com")
	b, _, bCF := makeProfile("example.net")
	aCF.failRead["ingress"] = errors.New("provider read unavailable")
	if _, err := a.SyncNow(t.Context(), TriggerManual); err == nil || len(aCF.takeCalls()) != 0 {
		t.Fatal("unreadable profile must fail without writes")
	}
	if _, err := b.SyncNow(t.Context(), TriggerManual); err != nil || !slices.Contains(bCF.hostnames(), "a.example.net") {
		t.Fatal("independent profile was blocked")
	}
}
