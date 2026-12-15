package reconcile

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

func requireAccessOriginWire(t *testing.T, cf *fakeCF, hostname string, seconds float64, http2 bool) {
	t.Helper()
	at := slices.IndexFunc(cf.ingress, func(r cloudflare.IngressRule) bool { return r.Hostname == hostname })
	if at < 0 || cf.ingress[at].OriginRequest == nil {
		t.Fatal("reviewed ingress missing")
	}
	r := cf.ingress[at]
	body, err := json.Marshal(r.OriginRequest)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got["connectTimeout"] != seconds || got["http2Origin"] != http2 {
		t.Fatalf("effective origin changed type or lost explicit false: %s", body)
	}
	if gate, ok := got["access"].(map[string]any); !ok || gate["required"] != true {
		t.Fatal("origin options replaced the verified JWT requirement")
	}
}

func TestNewProtectedHostInheritsDefaultsAndPreservesExplicitFalseAcrossRestart(t *testing.T) {
	e, access, cf, dir := accessFixture(t)
	seconds, enabled, disabled := 30, true, false
	if err := e.store.Update(func(s *store.State) error {
		s.OriginDefaults = cloudflare.OriginOptions{ConnectTimeout: &seconds, HTTP2Origin: &enabled}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r, _, err := e.PreviewAccessWithOrigin(t.Context(), protectedFixture, "http://inert:8080", "employees", cloudflare.OriginOptions{HTTP2Origin: &disabled})
	if err != nil {
		t.Fatal(err)
	}
	if len(cf.calls) != 0 {
		t.Fatal("preview wrote provider state")
	}
	if err := e.ApplyAccess(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	requireAccessOriginWire(t, cf, protectedFixture, 30, false)
	newSeconds := 77
	if err := e.store.Update(func(s *store.State) error {
		s.OriginDefaults = cloudflare.OriginOptions{ConnectTimeout: &newSeconds}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	st, _, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e = New(e.cfg, e.src, cf, st, nil)
	e.UseAccess(access)
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	requireAccessOriginWire(t, cf, protectedFixture, 30, false)
	if snap := st.Snapshot(); snap.Version != 4 || snap.OriginDefaultSnapshots[protectedFixture].ConnectTimeout == nil ||
		*snap.OriginDefaultSnapshots[protectedFixture].ConnectTimeout != 30 {
		t.Fatal("reviewed defaults were not persisted in versioned state")
	}
}

func TestAutomaticProtectionSnapshotsOriginDefaultsOnFirstPublish(t *testing.T) {
	e, provider, cf, _ := accessFixture(t)
	e.src = managedSource(protectedFixture)
	seconds, http2 := 33, true
	if err := e.store.Update(func(s *store.State) error {
		s.OriginDefaults = cloudflare.OriginOptions{ConnectTimeout: &seconds, HTTP2Origin: &http2}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	defaultAccess(t, e)
	e.Poll(t.Context(), TriggerStartup, true)
	if !e.store.Snapshot().Access[protectedFixture].Published || provider.post != 1 {
		t.Fatal("automatic Access did not publish")
	}
	requireAccessOriginWire(t, cf, protectedFixture, 33, true)
}

func TestAutomaticAccessDoesNotSilentlyBroadenOrPublishPathRoute(t *testing.T) {
	e, p, cf, _ := accessFixture(t)
	if err := e.store.Update(func(s *store.State) error {
		s.Rules = append(s.Rules, store.Rule{ID: "path-route", Hostname: protectedFixture, Path: "^/blog(?:/|$)", Service: "http://inert:8080"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	defaultAccess(t, e)
	e.Poll(t.Context(), TriggerStartup, true)
	if len(cf.records["zone1"]) != 0 || p.post != 0 ||
		slices.ContainsFunc(cf.ingress, func(r cloudflare.IngressRule) bool { return r.Hostname == protectedFixture }) {
		t.Fatal("an unsupported Path + automatic Access combination was made reachable")
	}
}
