package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

type accessRetireFake struct {
	*accessFake
	t        *testing.T
	deleted  int
	fail     bool
	failRead bool
	commit   bool
}

func (a *accessRetireFake) AccessAppExists(_ context.Context, id string) (bool, error) {
	if a.failRead {
		return false, errors.New("Access GET failed")
	}
	return slices.ContainsFunc(a.apps, func(app cloudflare.AccessApp) bool { return app.ID == id }), nil
}

func (a *accessRetireFake) DeleteAccessApp(_ context.Context, id, host, marker, policy, aud string) error {
	a.t.Helper()
	if len(a.apps) != 1 || !a.apps[0].Exact(host, marker) || a.apps[0].ID != id || a.apps[0].Audience != aud || policy != "employees" {
		a.t.Fatal("delete did not name the owned exact application")
	}
	if slices.ContainsFunc(a.cloud.ingress, func(r cloudflare.IngressRule) bool {
		return cloudflare.AccessOverlap(r.Hostname, host) && r.Hostname != ""
	}) ||
		slices.ContainsFunc(a.cloud.records["zone1"], func(r cloudflare.DNSRecord) bool { return cloudflare.AccessOverlap(r.Name, host) }) {
		a.t.Fatal("Access application would be removed before ingress and DNS were withdrawn")
	}
	a.deleted++
	if !a.fail || a.commit {
		a.apps = nil
	}
	if a.fail {
		return errors.New("ambiguous application deletion")
	}
	return nil
}

func retirementFixture(t *testing.T) (*Engine, *accessRetireFake, *fakeCF, string) {
	t.Helper()
	e, access, cf, dir := accessFixture(t)
	a := &accessRetireFake{t: t, accessFake: access}
	e.UseAccess(a)
	p := previewFixture(t, e)
	if err := e.ApplyAccess(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	cf.takeCalls()
	cf.add("zone1", cloudflare.DNSRecord{ID: "foreign", Type: "A", Name: "outer.example.com", Content: "192.0.2.11"})
	cf.ingress = slices.Insert(cf.ingress, 0, cloudflare.IngressRule{Hostname: "outer.example.com", Path: "/control", Service: "https://outside:443"})
	return e, a, cf, dir
}

func retirePreview(t *testing.T, e *Engine, action string) AccessRetirement {
	t.Helper()
	got, err := e.PreviewAccessRetirement(t.Context(), protectedFixture, action)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAccessRetirementWithdrawsOnlyOwnedResources(t *testing.T) {
	for _, action := range []string{AccessUnpublish, AccessMakePublic} {
		t.Run(action, func(t *testing.T) {
			e, access, cf, dir := retirementFixture(t)
			review := retirePreview(t, e, action)
			if len(cf.calls) != 0 || access.deleted != 0 || e.store.Snapshot().Access[protectedFixture].Retirement != "" {
				t.Fatal("preview wrote resources")
			}
			if err := e.ApplyAccessRetirement(t.Context(), review); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cf.calls, []string{"delete:" + protectedFixture, "set-ingress"}) || access.deleted != 1 ||
				len(cf.ingress) != 2 || cf.ingress[0].Hostname != "outer.example.com" || len(cf.records["zone1"]) != 1 || cf.records["zone1"][0].ID != "foreign" {
				t.Fatalf("retirement did not touch exactly the owned resources: %v", cf.calls)
			}
			reopened, _, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			state := reopened.Snapshot()
			if _, stillProtected := state.Access[protectedFixture]; stillProtected || slices.Contains(state.Managed, protectedFixture) {
				t.Fatal("completed operation left a stale enrollment or ownership")
			}
			if action == AccessUnpublish {
				if len(state.Rules) != 0 || state.AccessModes[protectedFixture] != "unpublished" {
					t.Fatal("unpublish did not persist a hold")
				}
				r := router("would-publish", "Host(`"+protectedFixture+"`)")
				_, rules := Desired(e.cfg, "traefik", []traefik.Router{r}, state)
				if slices.ContainsFunc(rules, func(r cloudflare.IngressRule) bool { return r.Hostname == protectedFixture }) {
					t.Fatal("rediscovery could publish an unpublished hostname")
				}
			} else if len(state.Rules) != 1 || state.Rules[0].Hostname != protectedFixture ||
				state.Rules[0].Service != "http://inert:8080" || state.AccessModes[protectedFixture] != "public" {
				t.Fatal("make public did not queue only the reviewed origin")
			}
		})
	}
}

func TestAccessRetirementPreflightAndStalePreviewRefuseDrift(t *testing.T) {
	cases := map[string]func(*accessRetireFake, *fakeCF){
		"policy": func(a *accessRetireFake, _ *fakeCF) { a.digest = "changed" },
		"foreign app": func(a *accessRetireFake, _ *fakeCF) {
			a.apps = append(a.apps, cloudflare.AccessApp{ID: "wildcard", Domain: "*.example.com"})
		},
		"foreign dns": func(_ *accessRetireFake, cf *fakeCF) {
			cf.add("zone1", cloudflare.DNSRecord{Name: "*.example.com", Type: "A", Content: "192.0.2.13"})
		},
		"changed dns metadata": func(_ *accessRetireFake, cf *fakeCF) { cf.records["zone1"][0].TTL = 9 },
		"route widened": func(_ *accessRetireFake, cf *fakeCF) {
			cf.ingress = slices.Insert(cf.ingress, 0, cloudflare.IngressRule{Hostname: "*.example.com", Service: "http://outside:8080"})
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			e, access, cf, _ := retirementFixture(t)
			review := retirePreview(t, e, AccessUnpublish)
			mutate(access, cf)
			if err := e.ApplyAccessRetirement(t.Context(), review); err == nil {
				t.Fatal("stale review was accepted")
			}
			if len(cf.calls) != 0 || access.deleted != 0 || e.store.Snapshot().Access[protectedFixture].Retirement != "" {
				t.Fatalf("stale review wrote resources: %v", cf.calls)
			}
		})
	}
}

func TestAccessRetirementRecoversAcrossRestart(t *testing.T) {
	for _, step := range []string{"DNS delete", "ingress withdrawal", "ambiguous app delete", "app readback"} {
		t.Run(step, func(t *testing.T) {
			e, access, cf, dir := retirementFixture(t)
			review := retirePreview(t, e, AccessUnpublish)
			switch step {
			case "DNS delete":
				cf.failWrite["delete:"+protectedFixture] = errors.New("DNS provider error")
			case "ingress withdrawal":
				cf.failWrite["set-ingress"] = errors.New("ingress provider error")
			case "ambiguous app delete":
				access.fail = true
			case "app readback":
				access.fail, access.commit, access.failRead = true, true, true
			}
			if err := e.ApplyAccessRetirement(t.Context(), review); err == nil {
				t.Fatal("retirement reported success before verification")
			}
			if e.store.Snapshot().Access[protectedFixture].Retirement != AccessUnpublish {
				t.Fatal("interrupted retirement lost its durable hold")
			}
			if (step == "DNS delete" || step == "ingress withdrawal") && access.deleted != 0 {
				t.Fatal("app deleted while a public route could still exist")
			}
			st, _, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			e = New(e.cfg, e.src, cf, st, nil)
			e.UseAccess(access)
			clear(cf.failWrite)
			access.fail, access.failRead = false, false
			resume := retirePreview(t, e, AccessUnpublish)
			if err := e.ApplyAccessRetirement(t.Context(), resume); err != nil {
				t.Fatal(err)
			}
			if access.deleted != 1 && step != "ambiguous app delete" {
				t.Fatalf("already-deleted application was mutated again, deletes=%d", access.deleted)
			}
		})
	}
}

func TestAccessRetirementNeverRepublishesChangedSource(t *testing.T) {
	e, access, cf, _ := retirementFixture(t)
	review := retirePreview(t, e, AccessMakePublic)
	access.fail = true
	if err := e.ApplyAccessRetirement(t.Context(), review); err == nil {
		t.Fatal("first retirement should be held on app removal")
	}
	e.src = accessSource{routers: []traefik.Router{router("unexpected", "Host(`"+protectedFixture+"`)")}}
	if _, err := e.PreviewAccessRetirement(t.Context(), protectedFixture, AccessMakePublic); err == nil || !strings.Contains(err.Error(), "reviewed protected origin") {
		t.Fatalf("changed source approved public route: %v", err)
	}
	cf.takeCalls()
	// A fresh explicit unpublish may finish the same hold, never the reverse.
	access.fail = false
	if err := e.ApplyAccessRetirement(t.Context(), retirePreview(t, e, AccessUnpublish)); err != nil {
		t.Fatal(err)
	}
	if e.store.Snapshot().AccessModes[protectedFixture] != "unpublished" || len(cf.calls) != 0 {
		t.Fatal("downgraded removal republished the hostname")
	}
}

func TestAccessRetirementResumeRefusesEditedDNSAndKeepsItsGate(t *testing.T) {
	e, access, cf, dir := retirementFixture(t)
	cf.failWrite["delete:"+protectedFixture] = errors.New("provider refused DNS removal")
	if err := e.ApplyAccessRetirement(t.Context(), retirePreview(t, e, AccessUnpublish)); err == nil {
		t.Fatal("expected failed DNS withdrawal")
	}
	st, _, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e.store = st
	cf.takeCalls()
	clear(cf.failWrite)
	cf.records["zone1"][0].TTL++
	if _, err := e.PreviewAccessRetirement(t.Context(), protectedFixture, AccessUnpublish); err == nil {
		t.Fatal("a new review ignored the DNS revision in the durable journal")
	}
	if access.deleted != 0 || len(cf.calls) != 0 || !matchesAccessOrigin(cf.ingress[1], st.Snapshot().Access[protectedFixture]) {
		t.Fatal("a changed DNS record altered Access enforcement")
	}
}

func TestExplicitPublicRetirementUsesNormalSafePublication(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		name := "verified publication"
		if conflict {
			name = "external DNS held"
		}
		t.Run(name, func(t *testing.T) {
			e, _, cf, _ := retirementFixture(t)
			review := retirePreview(t, e, AccessMakePublic)
			if err := e.ApplyAccessRetirement(t.Context(), review); err != nil {
				t.Fatal(err)
			}
			cf.takeCalls()
			if conflict {
				cf.add("zone1", cloudflare.DNSRecord{ID: "external-after-review", Name: protectedFixture, Type: "A", Content: "192.0.2.21"})
			}
			_, err := e.SyncNow(t.Context(), TriggerManual)
			if conflict {
				if err == nil || len(cf.calls) != 0 {
					t.Fatalf("external DNS was not held, err=%v writes=%v", err, cf.calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cf.calls, []string{"set-ingress", "create:" + protectedFixture}) {
				t.Fatalf("public route was not applied through create-only DNS: %v", cf.calls)
			}
			if idx := slices.IndexFunc(cf.ingress, func(r cloudflare.IngressRule) bool { return r.Hostname == protectedFixture }); idx < 0 ||
				cf.ingress[idx].OriginRequest != nil || cf.ingress[idx].Service != "http://inert:8080" {
				t.Fatal("unexpected public ingress after an explicit reviewed action")
			}
		})
	}
}

func TestPublicRetirementRetainsReviewedDiscoveredOriginAndRejectsRouterServiceDrift(t *testing.T) {
	e, access, cf, _ := retirementFixture(t)
	source := router("service-router", "Host(`"+protectedFixture+"`)", func(r *traefik.Router) {
		r.Service = "intended-service@file"
	})
	e.src = accessSource{routers: []traefik.Router{source}}
	st := e.store.Snapshot()
	delete(st.Access, protectedFixture)
	_, normal := Desired(e.cfg, e.cfg.RouterSource(), []traefik.Router{source}, st)
	if len(normal) != 2 || normal[0].Hostname != protectedFixture || normal[0].OriginRequest == nil {
		t.Fatal("invalid discovered source fixture")
	}
	options, err := json.Marshal(normal[0].OriginRequest)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Update(func(st *store.State) error {
		a := st.Access[protectedFixture]
		a.SourceBound = true
		a.Service = normal[0].Service
		a.BaseOriginJSON = string(options)
		a.OwnedDNSID = cf.records["zone1"][0].ID
		st.Access[protectedFixture] = a
		cf.ingress[1] = protectedIngress(a)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	review := retirePreview(t, e, AccessMakePublic)
	edited := source
	edited.Service = "different-service@file"
	e.src = accessSource{routers: []traefik.Router{edited}}
	if err := e.ApplyAccessRetirement(t.Context(), review); err == nil || access.deleted != 0 || len(cf.calls) != 0 {
		t.Fatalf("routing service drift should expire the reviewed operation: %v", err)
	}
	e.src = accessSource{routers: []traefik.Router{source}}
	if err := e.ApplyAccessRetirement(t.Context(), retirePreview(t, e, AccessMakePublic)); err != nil {
		t.Fatal(err)
	}
	if len(e.store.Snapshot().Rules) != 0 {
		t.Fatal("a manual rule overrode a discovered origin")
	}
	cf.takeCalls()
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	match := slices.IndexFunc(cf.ingress, func(r cloudflare.IngressRule) bool { return r.Hostname == protectedFixture })
	if match < 0 || !cloudflare.SameIngress(cf.ingress[match:match+1], normal[:1]) {
		t.Fatal("public transition lost original discovered Host, SNI or TLS options")
	}
}
