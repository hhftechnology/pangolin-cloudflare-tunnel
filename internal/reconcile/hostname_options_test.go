package reconcile

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

type originWireProvider struct{ *fakeCF }

func (f originWireProvider) SetIngress(ctx context.Context, before, after []cloudflare.IngressRule) error {
	raw, err := json.Marshal(after)
	if err != nil {
		return err
	}
	var parsed []cloudflare.IngressRule
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	return f.fakeCF.SetIngress(ctx, before, parsed)
}

func routeOrigin(t *testing.T, cf *fakeCF, host string) (cloudflare.IngressRule, map[string]any) {
	t.Helper()
	routes, err := cf.Ingress(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(routes, func(r cloudflare.IngressRule) bool { return r.Hostname == host })
	if i < 0 {
		t.Fatalf("missing route %s", host)
	}
	r := routes[i]
	b, err := json.Marshal(r.OriginRequest)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(b, &result); err != nil {
		t.Fatal(err)
	}
	return r, result
}

func TestHostnameDefaultsOnlySeedNewlyPublishedHostAndPreserveFalse(t *testing.T) {
	dir := t.TempDir()
	st, _, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cf := newFakeCF()
	src := &fakeSource{}
	e := New(cfg, src, originWireProvider{cf}, st, nil)
	const existing = "existing.example.com"
	const second = "second.example.com"
	const third = "third.example.org"
	src.set([]traefik.Router{router("one", "Host(`"+existing+"`)")}, nil)
	sync := func() {
		t.Helper()
		if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	if err := st.Update(func(s *store.State) error {
		s.OriginDefaults = cloudflare.OriginOptions{HTTP2Origin: ptr(true), ConnectTimeout: ptr(30), MatchSNIToHost: ptr(false)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	src.set([]traefik.Router{router("one", "Host(`"+existing+"`)"), router("two", "Host(`"+second+"`)")}, nil)
	if _, err := e.Preview(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(st.Snapshot().OriginDefaultSnapshots) != 0 {
		t.Fatal("read-only preview persisted a default snapshot")
	}
	sync()
	_, first := routeOrigin(t, cf, existing)
	_, two := routeOrigin(t, cf, second)
	if first["http2Origin"] != nil || first["connectTimeout"] != nil ||
		two["http2Origin"] != true || two["connectTimeout"] != float64(30) || two["matchSNItoHost"] != false {
		t.Fatalf("new and existing origin settings: %+v %+v", first, two)
	}
	if err := st.Update(func(s *store.State) error {
		s.Overrides[second] = store.HostOverride{OriginOptions: cloudflare.OriginOptions{HTTP2Origin: ptr(false)}}
		s.OriginDefaults = cloudflare.OriginOptions{HTTP2Origin: ptr(true), ConnectTimeout: ptr(45)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	src.set([]traefik.Router{router("one", "Host(`"+existing+"`)"), router("two", "Host(`"+second+"`)"),
		router("three", "Host(`"+third+"`)")}, nil)
	sync()
	_, two = routeOrigin(t, cf, second)
	_, three := routeOrigin(t, cf, third)
	if two["http2Origin"] != false || two["connectTimeout"] != float64(30) || three["connectTimeout"] != float64(45) {
		t.Fatalf("overrides or immutable default snapshots failed: %+v %+v", two, three)
	}
	st, _, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e = New(cfg, src, originWireProvider{cf}, st, nil)
	sync()
	_, two = routeOrigin(t, cf, second)
	if two["http2Origin"] != false {
		t.Fatalf("explicit HTTP/2 false lost on restart: %+v", two)
	}
	if err := st.Update(func(s *store.State) error {
		delete(s.Overrides, second)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sync()
	_, two = routeOrigin(t, cf, second)
	if two["http2Origin"] != true || two["connectTimeout"] != float64(30) {
		t.Fatalf("reset did not restore the host's original defaults: %+v", two)
	}
}

func TestOwnedPathAndProviderFieldsSurviveRestartAndKnownSettingReset(t *testing.T) {
	cfg := testConfig()
	dir := t.TempDir()
	st, _, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{}
	cf := newFakeCF()
	const host = "manual.example.com"
	const foreign = "foreign.example.com"
	var external, original cloudflare.IngressRule
	if err := json.Unmarshal([]byte(`{"hostname":"foreign.example.com","path":"^/api","service":"https://other:443","originRequest":{"customProperty":{"pinned":true}}}`), &external); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"hostname":"manual.example.com","service":"https://old:443","originRequest":{"customProperty":"untouched","keepAliveConnections":71}}`), &original); err != nil {
		t.Fatal(err)
	}
	cf.ingress = []cloudflare.IngressRule{external, original, {Service: "http_status:404"}}
	if err := st.Update(func(s *store.State) error {
		s.Managed = []string{host}
		s.Rules = []store.Rule{{ID: "id", Hostname: host, Service: "https://app:443", Path: "^/v2(?:/|$)",
			OriginOptions: cloudflare.OriginOptions{ConnectTimeout: ptr(19), HTTP2Origin: ptr(false)}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e := New(cfg, src, originWireProvider{cf}, st, nil)
	sync := func() {
		t.Helper()
		if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	r, opts := routeOrigin(t, cf, host)
	rForeign, _ := routeOrigin(t, cf, foreign)
	if r.Path != "^/v2(?:/|$)" || opts["keepAliveConnections"] != float64(71) ||
		opts["customProperty"] != "untouched" || opts["connectTimeout"] != float64(19) ||
		opts["http2Origin"] != false || !cloudflare.SameIngress([]cloudflare.IngressRule{rForeign}, []cloudflare.IngressRule{external}) {
		t.Fatalf("unexpected managed or external origin: %+v %+v", r, opts)
	}
	st, _, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e = New(cfg, src, originWireProvider{cf}, st, nil)
	if err := st.Update(func(s *store.State) error {
		s.Rules[0].Path = "^/v3(?:/|$)"
		s.Rules[0].OriginOptions = cloudflare.OriginOptions{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sync()
	r, opts = routeOrigin(t, cf, host)
	if r.Path != "^/v3(?:/|$)" || opts["connectTimeout"] != nil || opts["customProperty"] != "untouched" ||
		opts["keepAliveConnections"] != float64(71) {
		t.Fatalf("route edit did not clear only its own option: %+v %+v", r, opts)
	}
	if err := st.Update(func(s *store.State) error { s.Rules = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	sync()
	live, err := cf.Ingress(t.Context())
	if err != nil || !cloudflare.SameIngress(live, []cloudflare.IngressRule{external, {Service: "http_status:404"}}) {
		t.Fatalf("owned path removal changed external path: %+v %v", live, err)
	}
}

func TestForeignPathCollisionNeverWritesAndPreparedPathRecovers(t *testing.T) {
	dir := t.TempDir()
	st, _, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cf := newFakeCF()
	src := &fakeSource{}
	e := New(cfg, src, originWireProvider{cf}, st, nil)
	const host = "photos.example.com"
	if err := st.Update(func(s *store.State) error {
		s.Rules = []store.Rule{{ID: "id", Hostname: host, Path: "^/api$", Service: "https://photos:443"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cf.ingress = []cloudflare.IngressRule{{Hostname: host, Path: "^/api$", Service: "https://photos:443"}, {Service: "http_status:404"}}
	if _, err := e.SyncNow(t.Context(), TriggerManual); err == nil || !strings.Contains(err.Error(), "overlapping") {
		t.Fatalf("a coincidentally equal external path was adopted: %v", err)
	}
	if calls := cf.takeCalls(); len(calls) != 0 {
		t.Fatalf("external path collision changed provider: %v", calls)
	}
	cf.ingress = []cloudflare.IngressRule{{Service: "http_status:404"}}
	p, err := e.Preview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.stageHostnameOptions(p); err != nil {
		t.Fatal(err)
	}
	if err := cf.SetIngress(t.Context(), p.current, p.Ingress); err != nil {
		t.Fatal(err)
	}
	st, _, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e = New(cfg, src, originWireProvider{cf}, st, nil)
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	if got := st.Snapshot(); got.ManagedRouteReceipts[host].Path != "^/api$" || len(got.PendingRouteReceipts) != 0 {
		t.Fatal("exact staged path did not recover after simulated restart")
	}
	if calls := cf.takeCalls(); !slices.Equal(calls, []string{"set-ingress", "create:" + host}) {
		t.Fatalf("unexpected recovery mutations: %v", calls)
	}
}

func TestManagedRetiringWildcardCannotAuthorizeNewPath(t *testing.T) {
	cfg := testConfig()
	wild := cloudflare.IngressRule{Hostname: "*.example.com", Service: "https://origin:443"}
	// Even a previously receipted wildcard that the generic planner
	// would remove must not authorize another focused path operation.
	st := store.State{Managed: []string{wild.Hostname}, ManagedRouteReceipts: map[string]store.RouteReceipt{
		wild.Hostname: {Digest: ingressDigest(wild)},
	}}
	desired := []cloudflare.IngressRule{
		{Hostname: "files.example.com", Path: "^/private", Service: "https://files:443"},
		{Service: "http_status:404"},
	}
	if err := checkPathOwnership(cfg, desired, []cloudflare.IngressRule{wild, {Service: "http_status:404"}}, st); err == nil {
		t.Fatal("managed wildcard authorized an overlapping path")
	}
}
