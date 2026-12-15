package reconcile

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

func TestPublishedAccessHoldsOnZoneScopeChange(t *testing.T) {
	for _, tc := range []struct {
		name  string
		zones []config.Zone
	}{
		{"removed", []config.Zone{{ID: "elsewhere", Domain: "example.net"}}},
		{"more specific", []config.Zone{{ID: "zone1", Domain: "example.com"}, {ID: "child", Domain: protectedFixture}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, p, cf, _ := accessFixture(t)
			if err := e.ApplyAccess(t.Context(), previewFixture(t, e)); err != nil {
				t.Fatal(err)
			}
			cf.takeCalls()
			events := len(p.events)
			e.cfg.Zones = tc.zones
			if e.Poll(t.Context(), TriggerManual, true) || len(cf.calls) != 0 || len(p.events) != events {
				t.Fatal("changed zone scope must be rejected before any writes or Access verification")
			}
			h := e.Status().Hosts[0]
			if h.AccessVerified || h.Route == RouteLive || !strings.Contains(h.AccessIssue, "DNS zone") {
				t.Fatalf("status still implied verified Access after a zone change: %+v", h)
			}
		})
	}
}

func TestAccessReservationHoldsOverlappingIngress(t *testing.T) {
	for _, published := range []bool{false, true} {
		for _, direct := range []bool{false, true} {
			t.Run(fmt.Sprintf("published=%t/discovered=%t", published, direct), func(t *testing.T) {
				e, p, cf, _ := accessFixture(t)
				if !published {
					p.postErr = &cloudflare.APIError{Status: 403}
				}
				err := e.ApplyAccess(t.Context(), previewFixture(t, e))
				if published != (err == nil) {
					t.Fatalf("unexpected fixture reservation result %v", err)
				}
				original := slices.Clone(cf.ingress)
				cf.takeCalls()
				if direct {
					e.src = accessSource{routers: []traefik.Router{router("wildcard", "Host(\x60*.example.com\x60)")}}
					hosts, desired := Desired(e.cfg, "traefik", []traefik.Router{router("wildcard", "Host(\x60*.example.com\x60)")}, e.store.Snapshot())
					if i := slices.IndexFunc(hosts, func(h Host) bool { return h.Hostname == "*.example.com" }); i < 0 || hosts[i].Status != StatusShadowed ||
						slices.ContainsFunc(desired, func(r cloudflare.IngressRule) bool { return r.Hostname == "*.example.com" }) {
						t.Fatal("router discovery did not suppress the overlapping wildcard")
					}
				} else if err := e.store.Update(func(st *store.State) error {
					st.Rules = append(st.Rules, store.Rule{ID: "wildcard-manual", Hostname: "*.example.com", Service: "http://safe-origin:8080"})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if e.Poll(t.Context(), TriggerChange, true) || len(cf.calls) != 0 || !cloudflare.SameIngress(cf.ingress, original) {
					t.Fatalf("overlap changed provider state: writes %v ingress %v", cf.calls, cf.ingress)
				}
			})
		}
	}
}

func TestAccessPolicyOrConnectorDriftClearsObservedProtection(t *testing.T) {
	for _, kind := range []string{"policy", "connector", "missing rule", "missing app"} {
		t.Run(kind, func(t *testing.T) {
			e, p, cf, _ := accessFixture(t)
			if err := e.ApplyAccess(t.Context(), previewFixture(t, e)); err != nil {
				t.Fatal(err)
			}
			clock := time.Now()
			e.now = func() time.Time { return clock }
			if !e.Poll(t.Context(), TriggerStartup, true) {
				t.Fatal("initial verification failed")
			}
			if h := e.Status().Hosts[0]; !h.AccessVerified || h.Route != RouteLive || h.AccessIssue != "" {
				t.Fatalf("initial observation missing: %+v", h)
			}
			before := cf.ingress
			apps := p.apps
			cf.takeCalls()
			switch kind {
			case "policy":
				p.digest = "changed-policy"
			case "connector":
				cf.ingress = slices.Clone(cf.ingress)
				cf.ingress[0].OriginRequest = nil
			case "missing rule":
				cf.ingress = slices.Clone(cf.ingress[1:])
			case "missing app":
				p.apps = nil
			}
			// A normal, unchanged poll still refreshes verification without
			// forcing general reconciliation or writing any provider state.
			clock = clock.Add(accessRefresh + time.Second)
			if e.Poll(t.Context(), TriggerChange, false) || len(cf.calls) != 0 {
				t.Fatal("the verification-only poll mutated provider state")
			}
			h := e.Status().Hosts[0]
			if h.AccessVerified || h.Route == RouteLive || h.AccessIssue == "" ||
				!e.store.Snapshot().Access[protectedFixture].Published {
				t.Fatalf("a persisted publication was confused with verified protection: %+v", h)
			}
			if e.Poll(t.Context(), TriggerManual, true) || len(cf.calls) != 0 {
				t.Fatal("a write-enabled poll did not hold on the same drift")
			}
			cf.ingress, p.apps, p.digest = before, apps, "reviewed-policy-one"
			if !e.Poll(t.Context(), TriggerManual, true) {
				t.Fatal("restored verified configuration did not recover")
			}
			if h := e.Status().Hosts[0]; !h.AccessVerified || h.Route != RouteLive || h.AccessIssue != "" {
				t.Fatalf("protection did not recover: %+v", h)
			}
		})
	}
}

func TestRejectedTenthAccessReservationCanResume(t *testing.T) {
	e, p, cf, _ := accessFixture(t)
	seed := previewFixture(t, e)
	if err := e.store.Update(func(st *store.State) error {
		for i := 0; i < 9; i++ {
			a := seed
			a.Hostname, a.Marker = fmt.Sprintf("reserved-%d.example.com", i), fmt.Sprintf("reservation-%d", i)
			st.Access[a.Hostname] = a
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p.postErr = &cloudflare.APIError{Status: 403}
	if err := e.ApplyAccess(t.Context(), seed); err == nil || len(cf.calls) != 0 {
		t.Fatalf("expected the tenth reservation to be held with no routing writes: %v", err)
	}
	st := e.store.Snapshot()
	tenth := st.Access[protectedFixture]
	if len(st.Access) != 10 || tenth.Attempted || tenth.Published || tenth.Marker != seed.Marker {
		t.Fatal("the tenth reservation was not safely retained")
	}
	p.postErr = nil
	if err := e.ApplyAccess(t.Context(), previewFixture(t, e)); err != nil || p.post != 2 {
		t.Fatalf("retry was incorrectly blocked by the enrollment limit: %v (%d attempts)", err, p.post)
	}
	st = e.store.Snapshot()
	if len(st.Access) != 10 || !st.Access[protectedFixture].Published || st.Access[protectedFixture].Marker != tenth.Marker {
		t.Fatal("retry did not update the original reservation")
	}
}
