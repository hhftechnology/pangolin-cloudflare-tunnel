package reconcile

import (
	"context"
	"errors"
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

func managedSource(name string) accessSource {
	return accessSource{routers: []traefik.Router{router("test", "Host(`"+name+"`)")}}
}

func defaultAccess(t *testing.T, e *Engine) {
	t.Helper()
	var err error
	e.Exclusive(func() { err = e.SetDefaultAccess(t.Context(), "employees") })
	if err != nil {
		t.Fatal(err)
	}
}

func TestConvertManagedAccessPreservesOriginAndDNS(t *testing.T) {
	e, cfAccess, cf, _ := accessFixture(t)
	e.src = managedSource(protectedFixture)
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	before := cf.records["zone1"][0]
	old := cf.ingress[0]
	cf.takeCalls()

	v, _, err := e.PreviewManagedAccess(t.Context(), protectedFixture, "employees")
	if err != nil || v.ReplacesIngress == "" || v.OwnedDNSID != before.ID || !v.SourceBound || v.BaseOriginJSON == "" {
		t.Fatalf("existing managed route did not produce a verified review: %+v %v", v, err)
	}
	if len(cf.calls) != 0 || cfAccess.post != 0 {
		t.Fatal("review changed provider state")
	}
	if err := e.ApplyAccess(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	a := e.store.Snapshot().Access[protectedFixture]
	if !a.Published || !a.Ready() || !matchesAccessOrigin(cf.ingress[0], a) || cfAccess.post != 1 {
		t.Fatalf("installed gate was not verified: %+v", a)
	}
	if !slices.Equal(cf.calls, []string{"set-ingress"}) || cf.records["zone1"][0].ID != before.ID {
		t.Fatalf("conversion should keep its DNS record: %v", cf.calls)
	}
	got := *cf.ingress[0].OriginRequest
	got.Access = nil
	if !got.Same(*old.OriginRequest) {
		t.Fatal("conversion changed unrelated origin options")
	}
	cf.takeCalls()
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil || len(cf.calls) != 0 {
		t.Fatalf("normal sync overwrote protected conversion: %v %v", err, cf.calls)
	}
	e.src = accessSource{}
	if _, err := e.SyncNow(t.Context(), TriggerManual); err == nil || len(cf.calls) != 0 {
		t.Fatalf("changed discovery should hold protected route: %v %v", err, cf.calls)
	}
}

func TestManagedEnrollmentRejectsStaleOrUnownedInputs(t *testing.T) {
	for _, what := range []string{"policy", "route", "record", "external app", "foreign record", "unowned"} {
		t.Run(what, func(t *testing.T) {
			e, p, cf, _ := accessFixture(t)
			e.src = managedSource(protectedFixture)
			if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
				t.Fatal(err)
			}
			cf.takeCalls()
			if what == "unowned" {
				if err := e.store.Update(func(st *store.State) error {
					st.TrackManaged(nil, time.Now())
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if what == "foreign record" {
				cf.records["zone1"][0].Comment = "created outside the dashboard"
			}
			v, _, err := e.PreviewManagedAccess(t.Context(), protectedFixture, "employees")
			if what == "unowned" || what == "foreign record" {
				if err == nil || p.post != 0 || len(cf.calls) != 0 {
					t.Fatalf("unowned review was not refused safely: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			switch what {
			case "policy":
				p.digest = "out-of-date"
			case "route":
				cf.ingress[0].OriginRequest.OriginServerName = "different.example.com"
			case "record":
				cf.records["zone1"][0].ID = "replacement-record"
			case "external app":
				p.apps = []cloudflare.AccessApp{{ID: "outside", Type: "self_hosted", Domain: protectedFixture}}
			}
			if err := e.ApplyAccess(t.Context(), v); err == nil || len(cf.calls) != 0 || p.post != 0 {
				t.Fatalf("stale management review caused provider writes: %v", err)
			}
		})
	}
}

func TestAutoDefaultLeavesExistingRouteAloneAndHoldsFailedReads(t *testing.T) {
	e, p, cf, _ := accessFixture(t)
	old := managedSource(protectedFixture)
	e.src = old
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	cf.takeCalls()
	defaultAccess(t, e)
	if !e.Poll(t.Context(), TriggerSettings, true) || len(cf.calls) != 0 || p.post != 0 {
		t.Fatalf("default must not reconfigure existing routes: %v", cf.calls)
	}

	const next = "next.example.com"
	e.src = accessSource{routers: slices.Concat(old.routers, []traefik.Router{router("next", "Host(`"+next+"`)")})}
	p.digest = "unexpected-policy-edit"
	now := time.Now().Add(time.Minute)
	e.now = func() time.Time { return now }
	e.Poll(t.Context(), TriggerChange, false)
	if len(cf.calls) != 0 || p.post != 0 || len(e.store.Snapshot().Access) != 0 {
		t.Fatalf("changed policy allowed public fallback or Access writes: %v", cf.calls)
	}
	var err error
	e.Exclusive(func() { err = e.SetDefaultAccess(t.Context(), "") })
	if err == nil {
		t.Fatal("turning off the default would release a held hostname")
	}
	p.digest = "reviewed-policy-one"
	now = now.Add(time.Minute)
	if !e.Poll(t.Context(), TriggerChange, false) {
		t.Fatal("a periodic poll did not pick up the held hostname")
	}
	a := e.store.Snapshot().Access[next]
	if !a.Published || !a.Automatic || a.ReplacesIngress != "" || p.post != 1 ||
		len(cf.calls) != 2 || cf.calls[0] != "set-ingress" || cf.calls[1] != "create:"+next {
		t.Fatalf("unexpected automatic Access provider operations: %+v %v", a, cf.calls)
	}
}

type manyAccessFake struct {
	byHost map[string]cloudflare.AccessApp
	writes int
	denied string
}

func (f *manyAccessFake) AllowPolicies(context.Context) ([]cloudflare.AllowPolicy, error) {
	return []cloudflare.AllowPolicy{{ID: "employees", Name: "Employees"}}, nil
}

func (f *manyAccessFake) ReviewAllowPolicy(context.Context, string) (cloudflare.AllowPolicy, string, error) {
	return cloudflare.AllowPolicy{ID: "employees", Name: "Employees"}, "reviewed-policy-one", nil
}

func (f *manyAccessFake) CoveringAccessApps(_ context.Context, _, host string) ([]cloudflare.AccessApp, error) {
	if a, ok := f.byHost[host]; ok {
		return []cloudflare.AccessApp{a}, nil
	}
	return nil, nil
}

func (f *manyAccessFake) CreateAccessApp(_ context.Context, host, marker, _ string) error {
	f.writes++
	if host == f.denied {
		return &cloudflare.APIError{Status: 403}
	}
	if _, exists := f.byHost[host]; exists {
		return errors.New("duplicate Access app")
	}
	f.byHost[host] = cloudflare.AccessApp{ID: fmt.Sprintf("app-%d", f.writes), Name: marker, Type: "self_hosted", Domain: host, Audience: strings.Repeat("a", 64)}
	return nil
}

func (f *manyAccessFake) VerifyAccessApp(_ context.Context, id, host, marker, _ string) (cloudflare.AccessApp, error) {
	app := f.byHost[host]
	if app.ID != id || !app.Exact(host, marker) {
		return cloudflare.AccessApp{}, errors.New("application does not match the reviewed hostname")
	}
	return app, nil
}

func TestAutoAccessBatchesAcrossTenDomainsAndHonorsExceptions(t *testing.T) {
	e, _, cf, _ := accessFixture(t)
	const except, denied = "app.t-03.example", "app.t-00.example"
	provider := &manyAccessFake{byHost: map[string]cloudflare.AccessApp{}, denied: denied}
	e.UseAccess(provider)
	e.cfg.Zones = nil
	var routers []traefik.Router
	for i := range 10 {
		domain := fmt.Sprintf("t-%02d.example", i)
		e.cfg.Zones = append(e.cfg.Zones, config.Zone{Domain: domain, ID: fmt.Sprintf("zone%d", i)})
		routers = append(routers, router(fmt.Sprintf("router%d", i), "Host(`app."+domain+"`)"))
	}
	e.src = accessSource{routers: routers}
	if err := e.store.Update(func(st *store.State) error {
		st.AccessModes[except] = "exclude"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	defaultAccess(t, e)
	now := time.Now()
	e.now = func() time.Time { return now }
	for range 7 {
		prior := provider.writes
		e.Poll(t.Context(), TriggerChange, false)
		if provider.writes-prior > automaticAccessBatch {
			t.Fatal("automatic writes exceeded the per-poll bound")
		}
		now = now.Add(automaticAccessInterval + time.Second)
	}
	st := e.store.Snapshot()
	for i := range 10 {
		zone := e.cfg.Zones[i]
		name := "app." + zone.Domain
		v := st.Access[name]
		switch name {
		case except:
			if v.Marker != "" || len(cf.records[zone.ID]) != 1 || cf.records[zone.ID][0].Comment != "Managed by pangolin-cloudflare-tunnel" {
				t.Fatalf("automatic enrollment ignored explicit exception: %+v", v)
			}
		case denied:
			if v.Marker == "" || v.Published || len(cf.records[zone.ID]) != 0 {
				t.Fatal("failed auto-enrollment leaked a DNS record or lost its state")
			}
		default:
			if !v.Published || !v.Automatic || len(cf.records[zone.ID]) != 1 ||
				cf.records[zone.ID][0].Comment != "Managed by pangolin-cloudflare-tunnel (Access)" {
				t.Fatalf("one failed scope starved or leaked another: %s %+v", name, v)
			}
		}
	}
}

func TestAccessDefaultDoesNotBackfillUnprotectedDNS(t *testing.T) {
	e, p, cf, _ := accessFixture(t)
	e.src = managedSource(protectedFixture)
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	cf.records["zone1"] = nil
	cf.takeCalls()
	defaultAccess(t, e)
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil || len(cf.calls) != 0 || p.post != 0 {
		t.Fatalf("default allowed DNS to be restored on an unprotected older route: %v %v", err, cf.calls)
	}
}

func TestManagedConversionAmbiguousAppCreateResumesAfterRestart(t *testing.T) {
	e, p, cf, dir := accessFixture(t)
	e.src = managedSource(protectedFixture)
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	cf.takeCalls()
	p.postErr, p.commitError = errors.New("fixture dropped connection after accepting the app"), true
	v, _, err := e.PreviewManagedAccess(t.Context(), protectedFixture, "employees")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ApplyAccess(t.Context(), v); err == nil || !strings.Contains(err.Error(), "previously public route may still be reachable") ||
		len(cf.calls) != 0 || p.post != 1 {
		t.Fatalf("unverified Access creation changed ingress or hid possible existing exposure: %v %v", err, cf.calls)
	}
	st, _, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e.store = st
	if _, err := e.SyncNow(t.Context(), TriggerManual); err == nil || len(cf.calls) != 0 {
		t.Fatalf("ordinary sync touched conversion before it was reviewed and resumed: %v %v", err, cf.calls)
	}
	next, _, err := e.PreviewManagedAccess(t.Context(), protectedFixture, "employees")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ApplyAccess(t.Context(), next); err != nil || p.post != 1 ||
		!slices.Equal(cf.calls, []string{"set-ingress"}) || !e.store.Snapshot().Access[protectedFixture].Published {
		t.Fatalf("restart did not resume verified Access without a duplicate: %v %v", err, cf.calls)
	}
}

func TestAutomaticAccessDoesNotResumeAManualReview(t *testing.T) {
	e, p, cf, _ := accessFixture(t)
	e.src = managedSource(protectedFixture)
	p.postErr, p.commitError = errors.New("fixture dropped connection after accepting the app"), true
	v, _, err := e.PreviewManagedAccess(t.Context(), protectedFixture, "employees")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ApplyAccess(t.Context(), v); err == nil || p.post != 1 || len(cf.calls) != 0 {
		t.Fatalf("fixture did not leave manually enrolled host pending: %v %v", err, cf.calls)
	}
	defaultAccess(t, e)
	e.Poll(t.Context(), TriggerSettings, true)
	if a := e.store.Snapshot().Access[protectedFixture]; a.Published || a.Automatic || len(cf.calls) != 0 || p.post != 1 {
		t.Fatal("default applied the previously manual request without explicit review")
	}
}

func TestAutoAccessCapacityHoldsNewRouteAndHonorsVerifiedException(t *testing.T) {
	e, p, cf, _ := accessFixture(t)
	const except = "public-exception.example.com"
	e.src = accessSource{routers: []traefik.Router{
		router("target", "Host(`"+protectedFixture+"`)"),
		router("exception", "Host(`"+except+"`)"),
	}}
	seed := store.AccessEnrollment{Service: "http://reserved-origin:8080", PolicyID: "employees", PolicyDigest: "reviewed-policy-one",
		AccountID: e.cfg.CloudflareAccountID, ZoneID: "zone1", Team: e.cfg.AccessTeam, TunnelID: e.cfg.CloudflareTunnelID}
	if err := e.store.Update(func(st *store.State) error {
		for i := range MaxAccessEnrollments {
			a := seed
			a.Hostname, a.Marker = fmt.Sprintf("held-%d.example.com", i), fmt.Sprintf("reservation-%d", i)
			st.Access[a.Hostname] = a
		}
		st.AccessModes[except] = "exclude"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	defaultAccess(t, e)
	if !e.Poll(t.Context(), TriggerSettings, true) || p.post != 0 {
		t.Fatal("at-capacity automatic enrollment either attempted to create an app or held an explicit exception")
	}
	if len(cf.records["zone1"]) != 1 || cf.records["zone1"][0].Name != except {
		t.Fatalf("capacity exhausted host reached public DNS: %+v", cf.records)
	}
	cf.takeCalls()
	v, _, err := e.PreviewManagedAccess(t.Context(), protectedFixture, "employees")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ApplyAccess(t.Context(), v); err == nil || !strings.Contains(err.Error(), "limit") || len(cf.calls) != 0 || p.post != 0 {
		t.Fatalf("manual enrollment did not share the automatic capacity limit: %v %v", err, cf.calls)
	}
}

func TestAccessDefaultCanTurnOffWithoutDisturbingProtectionOrExceptions(t *testing.T) {
	e, p, cf, _ := accessFixture(t)
	const except = "public-exception.example.com"
	e.src = accessSource{routers: []traefik.Router{
		router("target", "Host(`"+protectedFixture+"`)"),
		router("exception", "Host(`"+except+"`)"),
	}}
	if err := e.store.Update(func(st *store.State) error {
		st.AccessModes[except] = "exclude"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	defaultAccess(t, e)
	if !e.Poll(t.Context(), TriggerSettings, true) || p.post != 1 {
		t.Fatal("automatic protection did not converge")
	}
	st := e.store.Snapshot()
	if !st.Access[protectedFixture].Published || st.AccessModes[except] != "exclude" {
		t.Fatal("fixture did not establish published protection and exclusion")
	}
	cf.takeCalls()
	var err error
	e.Exclusive(func() { err = e.SetDefaultAccess(t.Context(), "") })
	if err != nil || !e.Poll(t.Context(), TriggerSettings, true) || len(cf.calls) != 0 {
		t.Fatalf("disabling a resolved default changed provider state: %v %v", err, cf.calls)
	}
	if st := e.store.Snapshot(); st.AccessDefault.PolicyID != "" || !st.Access[protectedFixture].Published || st.AccessModes[except] != "exclude" {
		t.Fatal("default removal changed saved protection or exclusions")
	}
}

func TestReprotectingManagedPublicHostnameRemovesPublicMode(t *testing.T) {
	e, p, cf, _ := retirementFixture(t)
	if err := e.ApplyAccessRetirement(t.Context(), retirePreview(t, e, AccessMakePublic)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	cf.takeCalls()
	v, _, err := e.PreviewManagedAccess(t.Context(), protectedFixture, "employees")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ApplyAccess(t.Context(), v); err != nil || p.post != 2 {
		t.Fatalf("previously public route could not be re-protected: %v", err)
	}
	if st := e.store.Snapshot(); st.AccessModes[protectedFixture] != "" || st.AccessPublicRoutes[protectedFixture] != "" || !st.Access[protectedFixture].Published {
		t.Fatal("successful re-protection retained a contradictory public exception")
	}
}
