package reconcile

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

const tunnelID = "11111111-2222-3333-4444-555555555555"

var target = tunnelID + ".cfargotunnel.com"

func testConfig() *config.Config {
	return &config.Config{
		CloudflareTunnelID:     tunnelID,
		Zones:                  []config.Zone{{ID: "zone1", Domain: "example.com"}, {ID: "zone2", Domain: "example.org"}},
		TraefikAPIEndpoint:     "http://traefik:8080/api",
		TraefikEntrypoints:     []string{"websecure"},
		TraefikServiceEndpoint: "https://traefik:443",
		SkipTLSRoutes:          false,
		OriginNoTLSVerify:      true,
		PollInterval:           time.Second,
		EnableDNSCleanup:       true,
		DNSOverwrite:           true,
	}
}

func router(name, rule string, mods ...func(*traefik.Router)) traefik.Router {
	r := traefik.Router{Name: name, Rule: rule, Status: "enabled", EntryPoints: []string{"websecure"}}
	for _, m := range mods {
		m(&r)
	}
	return r
}

// fakeCF is an in-memory Cloudflare account.
type fakeCF struct {
	mu        sync.Mutex
	ingress   []cloudflare.IngressRule
	records   map[string][]cloudflare.DNSRecord
	nextID    int
	calls     []string
	failWrite map[string]error // keyed by "set-ingress", "create:<name>", "update:<name>", "delete:<name>"
	failRead  map[string]error // keyed by "ingress", "dns:<zone>", "tunnel"
	// beforeSet runs once inside the next SetIngress, before it compares,
	// as an edit made in Cloudflare during a sync would.
	beforeSet func(*fakeCF)
}

func newFakeCF() *fakeCF {
	return &fakeCF{
		ingress:   []cloudflare.IngressRule{{Service: "http_status:404"}},
		records:   map[string][]cloudflare.DNSRecord{},
		failWrite: map[string]error{}, failRead: map[string]error{},
	}
}

func (f *fakeCF) Tunnel(context.Context) (cloudflare.Tunnel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRead["tunnel"]; err != nil {
		return cloudflare.Tunnel{}, err
	}
	return cloudflare.Tunnel{ID: tunnelID, Name: "home", Status: "healthy"}, nil
}

func (f *fakeCF) Ingress(context.Context) ([]cloudflare.IngressRule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRead["ingress"]; err != nil {
		return nil, err
	}
	return slices.Clone(f.ingress), nil
}

func (f *fakeCF) SetIngress(_ context.Context, base, rules []cloudflare.IngressRule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "set-ingress")
	if err := f.failWrite["set-ingress"]; err != nil {
		return err
	}
	if !cloudflare.SameIngress(base, f.ingress) {
		return cloudflare.ErrIngressChanged
	}
	if f.beforeSet != nil {
		f.beforeSet(f)
		f.beforeSet = nil
		if !cloudflare.SameIngress(base, f.ingress) {
			return cloudflare.ErrIngressChanged
		}
	}
	f.ingress = slices.Clone(rules)
	return nil
}

func (f *fakeCF) DNSRecords(_ context.Context, zone string) ([]cloudflare.DNSRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRead["dns:"+zone]; err != nil {
		return nil, err
	}
	return slices.Clone(f.records[zone]), nil
}

func (f *fakeCF) CreateDNS(_ context.Context, zone string, rec cloudflare.DNSRecord) (cloudflare.DNSRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "create:"+rec.Name)
	if err := f.failWrite["create:"+rec.Name]; err != nil {
		return cloudflare.DNSRecord{}, err
	}
	for _, r := range f.records[zone] {
		if strings.EqualFold(r.Name, rec.Name) && (r.Type == "CNAME" || rec.Type == "CNAME") {
			return cloudflare.DNSRecord{}, errors.New("a CNAME cannot share its name")
		}
	}
	f.nextID++
	rec.ID = fmt.Sprintf("rec%d", f.nextID)
	f.records[zone] = append(f.records[zone], rec)
	return rec, nil
}

func (f *fakeCF) UpdateDNS(_ context.Context, zone, id string, rec cloudflare.DNSRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "update:"+rec.Name)
	if err := f.failWrite["update:"+rec.Name]; err != nil {
		return err
	}
	for _, r := range f.records[zone] {
		// Cloudflare refuses a CNAME that shares its name with another record.
		if r.ID != id && strings.EqualFold(r.Name, rec.Name) && (r.Type == "CNAME" || rec.Type == "CNAME") {
			return errors.New("a CNAME cannot share its name")
		}
	}
	for i, r := range f.records[zone] {
		if r.ID == id {
			rec.ID = id
			f.records[zone][i] = rec
			return nil
		}
	}
	return errors.New("not found")
}

func (f *fakeCF) DeleteDNS(_ context.Context, zone, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var name string
	for _, r := range f.records[zone] {
		if r.ID == id {
			name = r.Name
		}
	}
	f.calls = append(f.calls, "delete:"+name)
	if err := f.failWrite["delete:"+name]; err != nil {
		return err
	}
	f.records[zone] = slices.DeleteFunc(f.records[zone], func(r cloudflare.DNSRecord) bool { return r.ID == id })
	return nil
}

func (f *fakeCF) add(zone string, recs ...cloudflare.DNSRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range recs {
		f.nextID++
		if r.ID == "" {
			r.ID = fmt.Sprintf("rec%d", f.nextID)
		}
		f.records[zone] = append(f.records[zone], r)
	}
}

func (f *fakeCF) takeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

func (f *fakeCF) hostnames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.ingress {
		if r.Hostname != "" {
			out = append(out, r.Hostname)
		}
	}
	return out
}

type fakeSource struct {
	mu      sync.Mutex
	routers []traefik.Router
	err     error
}

func (s *fakeSource) Routers(context.Context) ([]traefik.Router, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.routers), s.err
}

func (s *fakeSource) set(routers []traefik.Router, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routers, s.err = routers, err
}

func ptr[T any](v T) *T { return &v }

func hostByName(t *testing.T, hosts []Host, name string) Host {
	t.Helper()
	for _, h := range hosts {
		if h.Hostname == name {
			return h
		}
	}
	t.Fatalf("host %s not in %+v", name, hosts)
	return Host{}
}

func TestDesiredStatuses(t *testing.T) {
	cfg := testConfig()
	cfg.SkipTLSRoutes = true
	cfg.IgnorePatterns = []*regexp.Regexp{regexp.MustCompile(`^internal\.`)}
	routers := []traefik.Router{
		router("app", "Host(`App.example.com`) && PathPrefix(`/`)", func(r *traefik.Router) { r.Middlewares = []string{"badger@http"} }),
		router("multi", "Host(`a.example.com`, `b.example.org`)"),
		router("off", "Host(`off.example.com`)", func(r *traefik.Router) { r.Status = "disabled" }),
		router("web", "Host(`web.example.com`)", func(r *traefik.Router) { r.EntryPoints = []string{"web"} }),
		router("tls", "Host(`tls.example.com`)", func(r *traefik.Router) {
			r.TLS = &traefik.RouterTLS{CertResolver: "le", Domains: []traefik.DomainEntry{{Main: "tls.example.com"}}}
		}),
		router("internal", "Host(`internal.example.com`)"),
		router("nozone", "Host(`app.other.net`)"),
		router("regex", "HostRegexp(`^.+\\.example\\.com$`)"),
		router("bad", "Host(`"),
		router("local", "Host(`localhost`)"),
		// The same host on a second router that is published wins.
		router("web2", "Host(`web.example.com`)"),
	}
	st := store.State{Overrides: map[string]store.HostOverride{
		"b.example.org": {Disabled: true},
		"a.example.com": {NoTLSVerify: ptr(false), HTTP2Origin: true},
	}}
	hosts, ingress := Desired(cfg, "traefik", routers, st)

	want := map[string]string{
		"app.example.com":      StatusPublished,
		"a.example.com":        StatusPublished,
		"b.example.org":        StatusDisabled,
		"off.example.com":      StatusRouterDisabled,
		"web.example.com":      StatusPublished,
		"tls.example.com":      StatusTLSSkipped,
		"internal.example.com": StatusIgnored,
		"app.other.net":        StatusNoZone,
		"localhost":            StatusInvalid,
	}
	if len(hosts) != len(want) {
		t.Fatalf("got %d hosts: %+v", len(hosts), hosts)
	}
	for name, status := range want {
		if h := hostByName(t, hosts, name); h.Status != status {
			t.Errorf("%s: status %q (%s), want %q", name, h.Status, h.Reason, status)
		}
	}
	if h := hostByName(t, hosts, "app.example.com"); !h.Protected || h.ZoneID != "zone1" {
		t.Errorf("app: %+v", h)
	}
	// The router on another entrypoint is left out of the list.
	if h := hostByName(t, hosts, "web.example.com"); !slices.Equal(h.Routers, []string{"web2"}) {
		t.Errorf("web routers: %v", h.Routers)
	}
	if !slices.IsSortedFunc(hosts, func(a, b Host) int { return cmpString(a.Hostname, b.Hostname) }) {
		t.Error("hosts are not sorted")
	}

	// Ingress: published hosts in order, then the catch-all.
	var names []string
	for _, r := range ingress {
		names = append(names, r.Hostname)
	}
	if !slices.Equal(names, []string{"a.example.com", "app.example.com", "web.example.com", ""}) {
		t.Fatalf("ingress hostnames %v", names)
	}
	a := ingress[0]
	if a.Service != "https://traefik:443" || a.OriginRequest.HTTPHostHeader != "a.example.com" ||
		a.OriginRequest.OriginServerName != "a.example.com" || *a.OriginRequest.NoTLSVerify || !*a.OriginRequest.HTTP2Origin {
		t.Errorf("override not applied: %+v %+v", a, a.OriginRequest)
	}
	if app := ingress[1]; !*app.OriginRequest.NoTLSVerify || app.OriginRequest.HTTP2Origin != nil {
		t.Errorf("default origin settings: %+v", app.OriginRequest)
	}
	if last := ingress[len(ingress)-1]; last.Service != "http_status:404" || last.Hostname != "" {
		t.Errorf("catch-all %+v", last)
	}
}

func cmpString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func TestDesiredManualRules(t *testing.T) {
	cfg := testConfig()
	cfg.IgnorePatterns = []*regexp.Regexp{regexp.MustCompile(`^nas\.`)}
	st := store.State{Rules: []store.Rule{
		{ID: "r1", Hostname: "NAS.example.com", Service: "http://192.168.1.10:5000", NoTLSVerify: true},
		{ID: "r2", Hostname: "app.example.com", Service: "http://app:3000"},
		{ID: "r3", Hostname: "nas.example.com", Service: "http://other"},
		{ID: "r4", Hostname: "old.example.com", Service: "http://old", Disabled: true},
		{ID: "r5", Hostname: "x.unknown.net", Service: "http://x"},
	}}
	routers := []traefik.Router{router("app", "Host(`app.example.com`)")}
	hosts, ingress := Desired(cfg, "traefik", routers, st)

	nas := hostByName(t, hosts, "nas.example.com")
	if nas.Status != StatusPublished || nas.RuleID != "r1" || nas.Source != "manual" {
		t.Errorf("manual rules are not ignored by patterns and the first rule wins: %+v", nas)
	}
	app := hostByName(t, hosts, "app.example.com")
	if app.Source != "manual" || app.Service != "http://app:3000" || app.Reason == "" || len(app.Routers) != 0 {
		t.Errorf("a manual rule replaces a router: %+v", app)
	}
	if h := hostByName(t, hosts, "old.example.com"); h.Status != StatusDisabled {
		t.Errorf("disabled rule: %+v", h)
	}
	if h := hostByName(t, hosts, "x.unknown.net"); h.Status != StatusNoZone {
		t.Errorf("no zone: %+v", h)
	}
	for _, r := range ingress {
		if r.Hostname == "nas.example.com" {
			if r.Service != "http://192.168.1.10:5000" || !*r.OriginRequest.NoTLSVerify || r.OriginRequest.HTTPHostHeader != "" {
				t.Errorf("manual ingress %+v %+v", r, r.OriginRequest)
			}
		}
		if r.Hostname == "app.example.com" && r.OriginRequest != nil {
			t.Errorf("plain manual rule has origin settings: %+v", r.OriginRequest)
		}
	}
}

func TestDesiredLegacyEntrypointAndNoRouters(t *testing.T) {
	cfg := testConfig()
	hosts, ingress := Desired(cfg, "traefik", nil, store.State{})
	if len(hosts) != 0 || len(ingress) != 1 || ingress[0].Service != "http_status:404" {
		t.Fatalf("empty: %+v %+v", hosts, ingress)
	}
}

func TestDiffIngress(t *testing.T) {
	a := []cloudflare.IngressRule{{Hostname: "a.example.com", Service: "x"}, {Service: "http_status:404"}}
	b := []cloudflare.IngressRule{{Hostname: "A.example.com.", Service: "x", OriginRequest: &cloudflare.OriginRequest{}}, {Service: "http_status:404"}}
	if changed, _, _ := DiffIngress(a, b); changed {
		t.Error("case, trailing dot and empty origin settings should not count as changes")
	}
	c := []cloudflare.IngressRule{{Hostname: "c.example.com", Service: "x"}, {Service: "http_status:404"}}
	changed, added, removed := DiffIngress(a, c)
	if !changed || !slices.Equal(added, []string{"c.example.com"}) || !slices.Equal(removed, []string{"a.example.com"}) {
		t.Errorf("diff %v %v %v", changed, added, removed)
	}
	d := []cloudflare.IngressRule{{Hostname: "a.example.com", Service: "y"}, {Service: "http_status:404"}}
	if changed, added, removed := DiffIngress(a, d); !changed || len(added)+len(removed) != 0 {
		t.Errorf("service change %v %v %v", changed, added, removed)
	}
}

func published(names ...string) []Host {
	var hosts []Host
	for _, n := range names {
		zone := "zone1"
		if len(n) > 4 && n[len(n)-4:] == ".org" {
			zone = "zone2"
		}
		hosts = append(hosts, Host{Hostname: n, Status: StatusPublished, ZoneID: zone})
	}
	return hosts
}

func actions(changes []DNSChange) []string {
	var out []string
	for _, c := range changes {
		out = append(out, c.Action+":"+c.Name)
	}
	return out
}

func TestPlanDNS(t *testing.T) {
	cfg := testConfig()
	cf := newFakeCF()
	cf.add("zone1",
		cloudflare.DNSRecord{Type: "CNAME", Name: "ok.example.com", Content: target, Proxied: ptr(true)},
		cloudflare.DNSRecord{Type: "CNAME", Name: "unproxied.example.com", Content: target, Proxied: ptr(false)},
		cloudflare.DNSRecord{Type: "CNAME", Name: "moved.example.com", Content: "other.cfargotunnel.com", Proxied: ptr(true)},
		cloudflare.DNSRecord{Type: "A", Name: "a.example.com", Content: "203.0.113.1"},
		cloudflare.DNSRecord{Type: "A", Name: "dual.example.com", Content: "203.0.113.1"},
		cloudflare.DNSRecord{Type: "AAAA", Name: "dual.example.com", Content: "2001:db8::1"},
		cloudflare.DNSRecord{Type: "CNAME", Name: "stale.example.com", Content: target},
		cloudflare.DNSRecord{Type: "CNAME", Name: "foreign.example.com", Content: "elsewhere.example.net"},
		cloudflare.DNSRecord{Type: "TXT", Name: "new.example.com", Content: "v=spf1"},
	)
	cf.add("zone2", cloudflare.DNSRecord{Type: "CNAME", Name: "stale.example.org", Content: target})

	hosts := published("ok.example.com", "unproxied.example.com", "moved.example.com", "a.example.com", "dual.example.com", "new.example.com")
	changes, warnings, _ := PlanDNS(context.Background(), cfg, cf, hosts, nil)
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}
	want := []string{
		"update:unproxied.example.com", "update:moved.example.com", "update:a.example.com",
		"replace:dual.example.com", "create:new.example.com",
		"delete:stale.example.com", "delete:stale.example.org",
	}
	if got := actions(changes); !slices.Equal(got, want) {
		t.Fatalf("changes\n got %v\nwant %v", got, want)
	}
	dns := map[string]string{}
	for _, h := range hosts {
		dns[h.Hostname] = h.DNS
	}
	wantDNS := map[string]string{"ok.example.com": DNSOK, "unproxied.example.com": DNSUpdate, "a.example.com": DNSUpdate, "new.example.com": DNSCreate}
	for k, v := range wantDNS {
		if dns[k] != v {
			t.Errorf("%s dns %q, want %q", k, dns[k], v)
		}
	}
}

func TestPlanDNSWithoutOverwrite(t *testing.T) {
	cfg := testConfig()
	cfg.DNSOverwrite = false
	cf := newFakeCF()
	cf.add("zone1",
		cloudflare.DNSRecord{Type: "A", Name: "a.example.com", Content: "203.0.113.1"},
		cloudflare.DNSRecord{Type: "CNAME", Name: "moved.example.com", Content: "other.cfargotunnel.com"},
	)
	hosts := published("a.example.com", "moved.example.com")
	changes, _, _ := PlanDNS(context.Background(), cfg, cf, hosts, nil)
	// A record that points at another tunnel is someone else's too.
	if got := actions(changes); !slices.Equal(got, []string{"conflict:a.example.com", "conflict:moved.example.com"}) {
		t.Fatalf("got %v", got)
	}
	if hosts[0].DNS != DNSConflict {
		t.Errorf("a: %q", hosts[0].DNS)
	}
}

func TestPlanDNSCleanupOffAndUnreadableZone(t *testing.T) {
	cfg := testConfig()
	cfg.EnableDNSCleanup = false
	cf := newFakeCF()
	cf.add("zone1", cloudflare.DNSRecord{Type: "CNAME", Name: "stale.example.com", Content: target})
	cf.failRead["dns:zone2"] = errors.New("forbidden")
	hosts := published("x.example.org")
	changes, warnings, _ := PlanDNS(context.Background(), cfg, cf, hosts, nil)
	if len(changes) != 0 {
		t.Errorf("changes %v", actions(changes))
	}
	if len(warnings) != 1 || hosts[0].DNS != DNSUnknown {
		t.Errorf("warnings %v dns %q", warnings, hosts[0].DNS)
	}
}

func newEngine(t *testing.T, cfg *config.Config) (*Engine, *fakeSource, *fakeCF, *store.Store) {
	t.Helper()
	st, _, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{}
	cf := newFakeCF()
	return New(cfg, src, cf, st, nil), src, cf, st
}

func TestSyncPublishesAndCleansUp(t *testing.T) {
	e, src, cf, st := newEngine(t, testConfig())
	ctx := context.Background()
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)"), router("b", "Host(`b.example.org`)")}, nil)

	if !e.Poll(ctx, TriggerStartup, true) {
		t.Fatal("first poll did not sync")
	}
	if got := cf.hostnames(); !slices.Equal(got, []string{"a.example.com", "b.example.org"}) {
		t.Fatalf("ingress %v", got)
	}
	if calls := cf.takeCalls(); !slices.Equal(calls, []string{"set-ingress", "create:a.example.com", "create:b.example.org"}) {
		t.Fatalf("calls %v", calls)
	}
	hist := st.Snapshot().History
	if len(hist) != 1 || hist[0].Result != "success" || hist[0].Published != 2 || hist[0].Trigger != TriggerStartup {
		t.Fatalf("history %+v", hist)
	}

	// Nothing changed: no calls, no history.
	if e.Poll(ctx, TriggerChange, false) {
		t.Error("unchanged poll synced")
	}
	if calls := cf.takeCalls(); len(calls) != 0 {
		t.Errorf("calls %v", calls)
	}

	// A forced resync with nothing to do records nothing.
	if !e.Poll(ctx, TriggerSchedule, true) {
		t.Error("resync failed")
	}
	if calls := cf.takeCalls(); len(calls) != 0 {
		t.Errorf("calls %v", calls)
	}
	if n := len(st.Snapshot().History); n != 1 {
		t.Errorf("unchanged scheduled run recorded: %d", n)
	}

	// b goes away: ingress first, then its DNS record is removed.
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)")}, nil)
	if !e.Poll(ctx, TriggerChange, false) {
		t.Fatal("change not synced")
	}
	if calls := cf.takeCalls(); !slices.Equal(calls, []string{"set-ingress", "delete:b.example.org"}) {
		t.Fatalf("calls %v", calls)
	}
	s := e.Status()
	if len(s.Hosts) != 1 || s.Hosts[0].DNS != DNSOK || s.Routers != 1 || s.Tunnel == nil || !e.Healthy() {
		t.Errorf("status %+v healthy %v", s, e.Healthy())
	}
}

func TestSourceErrorNeverTouchesCloudflare(t *testing.T) {
	e, src, cf, _ := newEngine(t, testConfig())
	ctx := context.Background()
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)")}, nil)
	e.Poll(ctx, TriggerStartup, true)
	cf.takeCalls()

	src.set(nil, errors.New("traefik API is unreachable"))
	if e.Poll(ctx, TriggerSchedule, true) {
		t.Error("synced without routers")
	}
	if calls := cf.takeCalls(); len(calls) != 0 {
		t.Errorf("calls %v", calls)
	}
	if got := cf.hostnames(); !slices.Equal(got, []string{"a.example.com"}) {
		t.Errorf("ingress changed: %v", got)
	}
	if e.Healthy() || e.Status().LastPollError == "" {
		t.Error("an unreachable source should make the engine unhealthy")
	}
	if _, err := e.SyncNow(ctx, TriggerManual); err == nil {
		t.Error("manual sync succeeded without routers")
	}
}

func TestPauseAndOverridesTriggerSync(t *testing.T) {
	e, src, cf, st := newEngine(t, testConfig())
	ctx := context.Background()
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)")}, nil)
	_ = st.Update(func(s *store.State) error { s.Paused = true; return nil })
	if e.Poll(ctx, TriggerStartup, true) {
		t.Error("synced while paused")
	}
	if _, err := e.SyncNow(ctx, TriggerManual); !errors.Is(err, ErrPaused) {
		t.Errorf("got %v", err)
	}
	if len(cf.takeCalls()) != 0 {
		t.Error("calls while paused")
	}
	if !e.Status().Paused || len(e.Status().Hosts) != 1 {
		t.Errorf("status while paused %+v", e.Status())
	}

	_ = st.Update(func(s *store.State) error {
		s.Paused = false
		s.Overrides["a.example.com"] = store.HostOverride{Disabled: true}
		return nil
	})
	if !e.Poll(ctx, TriggerSettings, false) {
		t.Fatal("no sync")
	}
	if got := cf.hostnames(); len(got) != 0 {
		t.Errorf("disabled host still published: %v", got)
	}
}

func TestPartialFailureRetries(t *testing.T) {
	e, src, cf, st := newEngine(t, testConfig())
	ctx := context.Background()
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)"), router("b", "Host(`b.example.com`)")}, nil)
	cf.failWrite["create:b.example.com"] = &cloudflare.APIError{Status: 403}
	if _, err := e.SyncNow(ctx, TriggerManual); err == nil {
		t.Fatal("expected an error")
	}
	run := st.Snapshot().History[0]
	if run.Result != "partial" {
		t.Fatalf("run %+v", run)
	}
	delete(cf.failWrite, "create:b.example.com")
	cf.takeCalls()
	// The fingerprint was reset, so the next poll retries without a change.
	if !e.Poll(ctx, TriggerChange, false) {
		t.Fatal("no retry")
	}
	if calls := cf.takeCalls(); !slices.Equal(calls, []string{"create:b.example.com"}) {
		t.Errorf("calls %v", calls)
	}
}

// When the tunnel's routes cannot be written, no DNS record changes: a
// working A record is not repointed at a tunnel that lacks the route, no
// record is made for a route that does not exist, and a stale record the old
// route still uses stays.
func TestIngressFailureChangesNoDNS(t *testing.T) {
	e, src, cf, st := newEngine(t, testConfig())
	ctx := context.Background()
	cf.add("zone1",
		cloudflare.DNSRecord{Type: "CNAME", Name: "old.example.com", Content: target, Proxied: ptr(true)},
		cloudflare.DNSRecord{Type: "A", Name: "web.example.com", Content: "203.0.113.10", Proxied: ptr(true)},
	)
	before := cf.records["zone1"]
	cf.ingress = []cloudflare.IngressRule{{Hostname: "old.example.com", Service: "https://traefik:443"}, {Service: "http_status:404"}}
	cf.failWrite["set-ingress"] = errors.New("boom")
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)"), router("w", "Host(`web.example.com`)")}, nil)
	if _, err := e.SyncNow(ctx, TriggerManual); err == nil {
		t.Fatal("expected an error")
	}
	if calls := cf.takeCalls(); !slices.Equal(calls, []string{"set-ingress"}) {
		t.Errorf("DNS changed after the ingress update failed: %v", calls)
	}
	if after := cf.records["zone1"]; !slices.EqualFunc(before, after, sameRecord) {
		t.Errorf("records\n got %+v\nwant %+v", after, before)
	}
	run := st.Snapshot().History[0]
	if run.Result != "failed" {
		t.Errorf("result %q", run.Result)
	}
	skipped := map[string]bool{}
	for _, op := range run.Operations {
		if op.Result == "skipped" {
			skipped[op.Target] = true
		}
	}
	for _, n := range []string{"old.example.com", "a.example.com", "web.example.com"} {
		if !skipped[n] {
			t.Errorf("%s not recorded as skipped: %+v", n, run.Operations)
		}
	}
	// The dashboard shows the new routes as failed, and the old one as
	// still on the tunnel.
	hosts := e.Status().Hosts
	for name, want := range map[string]string{"a.example.com": RouteFailed, "web.example.com": RouteFailed, "old.example.com": RouteRemoving} {
		if h := hostByName(t, hosts, name); h.Route != want {
			t.Errorf("%s route %q, want %q", name, h.Route, want)
		}
	}
}

func sameRecord(a, b cloudflare.DNSRecord) bool {
	return a.ID == b.ID && a.Type == b.Type && a.Name == b.Name && a.Content == b.Content
}

func TestPlanReadFailureRecordsRun(t *testing.T) {
	e, src, cf, st := newEngine(t, testConfig())
	cf.failRead["ingress"] = errors.New("cloudflare is down")
	src.set(nil, nil)
	if _, err := e.SyncNow(context.Background(), TriggerManual); err == nil {
		t.Fatal("expected error")
	}
	if h := st.Snapshot().History; len(h) != 1 || h[0].Result != "failed" || h[0].Error == "" {
		t.Errorf("history %+v", h)
	}
	if _, err := e.Preview(context.Background()); err == nil {
		t.Error("preview succeeded")
	}
}

func TestPreviewChangesNothing(t *testing.T) {
	e, src, cf, _ := newEngine(t, testConfig())
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)")}, nil)
	p, err := e.Preview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !p.IngressChanged || p.Changes() != 2 || len(cf.takeCalls()) != 0 {
		t.Errorf("plan %+v", p)
	}
}

func TestRunLoop(t *testing.T) {
	cfg := testConfig()
	cfg.PollInterval = 20 * time.Millisecond
	e, src, cf, _ := newEngine(t, cfg)
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)")}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()

	waitFor(t, func() bool { return slices.Equal(cf.hostnames(), []string{"a.example.com"}) })
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)"), router("b", "Host(`b.example.com`)")}, nil)
	waitFor(t, func() bool { return len(cf.hostnames()) == 2 })
	e.Trigger(TriggerManual)
	e.Trigger(TriggerManual) // never blocks
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if ok() {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("condition not met in time")
		case <-tick.C:
		}
	}
}

func TestResultAndHasSSO(t *testing.T) {
	cases := map[string][]store.Operation{
		"unchanged": nil,
		"success":   {{Result: "success"}, {Result: "skipped"}},
		"partial":   {{Result: "success"}, {Result: "failed"}},
		"failed":    {{Result: "failed"}},
	}
	for want, ops := range cases {
		if got := result(ops); got != want {
			t.Errorf("result %v = %s, want %s", ops, got, want)
		}
	}
	if !pangolinUI("next-router@http") || pangolinUI("1-next-router") {
		t.Error("pangolinUI")
	}
	if !hasSSO([]string{"x", "badger@file"}) || hasSSO([]string{"notbadger"}) {
		t.Error("hasSSO")
	}
}

func TestSettleDNS(t *testing.T) {
	hosts := []Host{
		{Hostname: "a.example.com", DNS: DNSCreate},
		{Hostname: "b.example.com", DNS: DNSUpdate},
		{Hostname: "c.example.com", DNS: DNSConflict},
		{Hostname: "d.example.com", DNS: DNSCreate},
	}
	settleDNS(hosts, []store.Operation{
		{Kind: "ingress", Action: "update", Target: "tunnel ingress", Result: "success"},
		{Kind: "dns", Action: "create", Target: "a.example.com", Result: "success"},
		{Kind: "dns", Action: "update", Target: "b.example.com", Result: "failed"},
		{Kind: "dns", Action: "skip", Target: "c.example.com", Result: "skipped"},
	})
	want := []string{DNSOK, DNSError, DNSConflict, DNSCreate}
	for i, h := range hosts {
		if h.DNS != want[i] {
			t.Errorf("%s: DNS %q, want %q", h.Hostname, h.DNS, want[i])
		}
	}
}

func TestOtherRules(t *testing.T) {
	cfg := testConfig()
	current := []cloudflare.IngressRule{
		{Hostname: "a.example.com", Service: "https://traefik:443"},     // published now
		{Hostname: "SSH.example.com", Service: "ssh://10.0.0.5:22"},     // added by hand
		{Hostname: "old.example.com", Service: "https://Traefik:443/"},  // points at Traefik
		{Hostname: "gone.example.com", Service: "http://10.0.0.9:8080"}, // published by an earlier sync
		{Hostname: "rule.example.com", Service: "http://10.0.0.7"},      // previously managed dashboard rule
		{Hostname: "nas.example.com", Path: "/admin", Service: "http://10.0.0.8"},
		{Service: "http_status:404"},
	}
	got := OtherRules(cfg, current, []string{"gone.example.com", "rule.example.com"})
	if names := hostNames(got); !slices.Equal(names, []string{"ssh.example.com", "nas.example.com"}) {
		t.Fatalf("kept %v", names)
	}
	if got[0].Service != "ssh://10.0.0.5:22" || got[1].Path != "/admin" {
		t.Errorf("rules changed: %+v", got)
	}

	desired := []cloudflare.IngressRule{{Hostname: "a.example.com", Service: "https://traefik:443"}, {Service: "http_status:404"}}
	merged, err := Arrange(desired, got, current)
	if err != nil {
		t.Fatal(err)
	}
	// The existing priority of every retained route stays stable.
	if names := hostNames(merged); !slices.Equal(names, []string{"a.example.com", "ssh.example.com", "nas.example.com", ""}) {
		t.Errorf("merged %v", names)
	}
	if hostNames(desired)[1] != "" {
		t.Error("Arrange changed its input")
	}
}

func hostNames(rules []cloudflare.IngressRule) []string {
	out := []string{}
	for _, r := range rules {
		out = append(out, r.Hostname)
	}
	return out
}

func TestSyncKeepsRoutesAddedOutside(t *testing.T) {
	e, src, cf, st := newEngine(t, testConfig())
	ctx := context.Background()
	cf.ingress = []cloudflare.IngressRule{
		{Hostname: "ssh.example.com", Service: "ssh://10.0.0.5:22"},
		{Hostname: "old.example.com", Service: "https://traefik:443"},
		{Hostname: "gone.example.com", Service: "http://10.0.0.9"},
		{Service: "http_status:404"},
	}
	for _, n := range []string{"ssh.example.com", "old.example.com", "gone.example.com"} {
		cf.add("zone1", cloudflare.DNSRecord{Type: "CNAME", Name: n, Content: target, Proxied: ptr(true)})
	}
	if err := st.Update(func(s *store.State) error { s.Managed = []string{"gone.example.com"}; return nil }); err != nil {
		t.Fatal(err)
	}
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)")}, nil)

	p, err := e.Preview(ctx)
	if err != nil || !slices.Equal(p.IngressKept, []string{"ssh.example.com"}) ||
		!slices.Equal(p.IngressRemoved, []string{"gone.example.com", "old.example.com"}) {
		t.Fatalf("plan %+v %v", p, err)
	}
	if _, err := e.SyncNow(ctx, TriggerManual); err != nil {
		t.Fatal(err)
	}
	if got := cf.hostnames(); !slices.Equal(got, []string{"ssh.example.com", "a.example.com"}) {
		t.Fatalf("ingress %v", got)
	}
	calls := cf.takeCalls()
	if slices.Contains(calls, "delete:ssh.example.com") || !slices.Contains(calls, "delete:old.example.com") ||
		!slices.Contains(calls, "delete:gone.example.com") {
		t.Errorf("calls %v", calls)
	}
	if m := st.Snapshot().Managed; !slices.Equal(m, []string{"a.example.com"}) {
		t.Errorf("managed %v", m)
	}

	// Traefik drops its last router: the hand-made route still stays.
	src.set(nil, nil)
	if !e.Poll(ctx, TriggerChange, false) {
		t.Fatal("change not synced")
	}
	if got := cf.hostnames(); !slices.Equal(got, []string{"ssh.example.com"}) {
		t.Fatalf("ingress %v", got)
	}
	if m := st.Snapshot().Managed; len(m) != 0 {
		t.Errorf("managed %v", m)
	}
	// Nothing changes, so the next poll does not sync.
	if e.Poll(ctx, TriggerChange, false) {
		t.Error("unchanged poll synced")
	}
}

func TestDesiredWildcardResource(t *testing.T) {
	cfg := testConfig()
	routers := []traefik.Router{router("5-apps-router", "HostRegexp(`^([^.]+\\.)?apps\\.example\\.com$`)", func(r *traefik.Router) {
		r.Middlewares = []string{"badger"}
	})}
	hosts, ingress := Desired(cfg, "pangolin", routers, store.State{})
	h := hostByName(t, hosts, "*.apps.example.com")
	if h.Status != StatusPublished || h.ZoneID != "zone1" || !h.Protected {
		t.Fatalf("wildcard host %+v", h)
	}
	if hostByName(t, hosts, "apps.example.com").Status != StatusPublished {
		t.Error("base host not published")
	}
	for _, r := range ingress {
		if r.Hostname != "*.apps.example.com" {
			continue
		}
		// cloudflared must keep the visitor's own hostname for Traefik.
		if r.OriginRequest == nil || !r.OriginRequest.MatchSNIToHost || r.OriginRequest.HTTPHostHeader != "" || r.OriginRequest.OriginServerName != "" {
			t.Fatalf("wildcard origin %+v", r.OriginRequest)
		}
		return
	}
	t.Fatalf("no wildcard route in %v", hostNames(ingress))
}

// Pangolin 1.28.3 gives each resource a -redirect twin on the web entrypoint,
// and Traefik lists it first. The websecure router decides the status.
func TestDesiredRedirectTwin(t *testing.T) {
	cfg := testConfig()
	twin := func(name, status string) []traefik.Router {
		rule := "Host(`" + strings.ToLower(name) + ".example.com`)"
		return []traefik.Router{
			router("1-"+name+"-router-redirect@http", rule, func(r *traefik.Router) {
				r.EntryPoints, r.Middlewares, r.Status = []string{"web"}, []string{"redirect-to-https@http"}, status
			}),
			router("1-"+name+"-router@http", rule, func(r *traefik.Router) {
				r.Middlewares, r.Status = []string{"badger@http"}, status
				r.TLS = &traefik.RouterTLS{CertResolver: "letsencrypt"}
			}),
		}
	}
	routers := append(twin("Grafana", "enabled"), twin("Paperless", "disabled")...)
	routers = append(routers, router("9-Web-router-redirect@http", "Host(`webonly.example.com`)", func(r *traefik.Router) {
		r.EntryPoints = []string{"web"}
	}))
	hosts, _ := Desired(cfg, "traefik", routers, store.State{})
	for host, want := range map[string]struct {
		status  string
		routers []string
	}{
		"grafana.example.com":   {StatusPublished, []string{"1-Grafana-router@http"}},
		"paperless.example.com": {StatusRouterDisabled, []string{"1-Paperless-router@http"}},
		"webonly.example.com":   {StatusEntrypoint, []string{"9-Web-router-redirect@http"}},
	} {
		h := hostByName(t, hosts, host)
		if h.Status != want.status || !slices.Equal(h.Routers, want.routers) {
			t.Errorf("%s: status %q routers %v, want %q %v", host, h.Status, h.Routers, want.status, want.routers)
		}
	}
	if !hostByName(t, hosts, "grafana.example.com").Protected {
		t.Error("grafana is not marked as behind Pangolin's auth check")
	}
}
