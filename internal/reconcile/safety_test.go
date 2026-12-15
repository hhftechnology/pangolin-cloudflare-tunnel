package reconcile

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

// These tests cover the ways a sync could remove or break something that
// works. Each one starts from a working setup and checks that a bad input
// or a failed write leaves it working.

// publish syncs routers once and fails the test if the sync fails.
func publish(t *testing.T, e *Engine, src *fakeSource, routers ...traefik.Router) {
	t.Helper()
	src.set(routers, nil)
	if _, err := e.SyncNow(context.Background(), TriggerManual); err != nil {
		t.Fatal(err)
	}
}

func writes(calls []string) []string {
	return slices.DeleteFunc(slices.Clone(calls), func(c string) bool { return c == "" })
}

// A Pangolin answer that is not a full Traefik configuration must never be
// read as "no routers": that would remove every published hostname.
func TestBadPangolinAnswerChangesNothing(t *testing.T) {
	for _, body := range []string{
		`{"error":"unavailable"}`, `{"http":null}`, `{"http":{"routers":null}}`, `{"http":{"routers":[]}}`, `[]`, ``,
		`{"http":{"routers":{"1-Grafana-router":{"rule":"Host(\"grafana.example.com\")"}}}}`,
		`{"http":{"routers":{"1-Grafana-router":{"rule":"Host(\"grafana.example.com\")","entryPoints":[]}}}}`,
		`{"http":{"routers":{"1-Grafana-router":{"rule":"Host(\"grafana.example.com\")","entryPoints":[" "]}}}}`,
	} {
		t.Run(body, func(t *testing.T) {
			var answer atomic.Value
			answer.Store(`{"http":{"routers":{"1-Grafana-router":{"rule":"Host(` + "`grafana.example.com`" + `)","entryPoints":["websecure"]}}}}`)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(answer.Load().(string)))
			}))
			defer srv.Close()
			cfg := testConfig()
			st, _, _ := store.Open(t.TempDir())
			cf := newFakeCF()
			e := New(cfg, traefik.NewPangolinClient(srv.URL, ""), cf, st, nil)
			if !e.Poll(context.Background(), TriggerStartup, true) {
				t.Fatal("first sync failed")
			}
			if got := cf.hostnames(); !slices.Equal(got, []string{"grafana.example.com"}) {
				t.Fatalf("ingress %v", got)
			}
			publishedDNS := slices.Clone(cf.records["zone1"])
			if len(publishedDNS) != 1 || publishedDNS[0].Name != "grafana.example.com" {
				t.Fatalf("DNS not published: %+v", publishedDNS)
			}
			cf.takeCalls()

			answer.Store(body)
			e.Poll(context.Background(), TriggerSchedule, true)
			if calls := cf.takeCalls(); len(calls) != 0 {
				t.Fatalf("Cloudflare changed: %v", calls)
			}
			if got := cf.hostnames(); !slices.Equal(got, []string{"grafana.example.com"}) {
				t.Fatalf("ingress %v", got)
			}
			if !slices.EqualFunc(publishedDNS, cf.records["zone1"], sameRecord) {
				t.Fatalf("DNS changed: %+v", cf.records["zone1"])
			}
		})
	}
}

// An A and AAAA pair is replaced by one CNAME. If Cloudflare refuses the
// CNAME, both address records are back afterwards.
func TestReplaceAddressPair(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		e, src, cf, _ := newEngine(t, testConfig())
		cf.add("zone1",
			cloudflare.DNSRecord{Type: "A", Name: "dual.example.com", Content: "203.0.113.1"},
			cloudflare.DNSRecord{Type: "AAAA", Name: "dual.example.com", Content: "2001:db8::1"},
		)
		publish(t, e, src, router("d", "Host(`dual.example.com`)"))
		recs := cf.records["zone1"]
		if len(recs) != 1 || recs[0].Type != "CNAME" || recs[0].Content != target {
			t.Fatalf("records %+v", recs)
		}
	})
	t.Run("refused", func(t *testing.T) {
		e, src, cf, st := newEngine(t, testConfig())
		cf.add("zone1",
			cloudflare.DNSRecord{Type: "A", Name: "dual.example.com", Content: "203.0.113.1", Proxied: ptr(true)},
			cloudflare.DNSRecord{Type: "AAAA", Name: "dual.example.com", Content: "2001:db8::1", Proxied: ptr(true)},
		)
		cf.failWrite["update:dual.example.com"] = errors.New("refused")
		src.set([]traefik.Router{router("d", "Host(`dual.example.com`)")}, nil)
		_, _ = e.SyncNow(context.Background(), TriggerManual)
		var types []string
		for _, r := range cf.records["zone1"] {
			types = append(types, r.Type+" "+r.Content)
		}
		slices.Sort(types)
		if !slices.Equal(types, []string{"A 203.0.113.1", "AAAA 2001:db8::1"}) {
			t.Fatalf("records after a refused replace: %v", types)
		}
		run := st.Snapshot().History[0]
		if run.Result != "partial" && run.Result != "failed" {
			t.Errorf("result %q", run.Result)
		}
	})
}

// A route made by hand on a hostname this service publishes, such as an
// /admin path, stays and comes before the hostname's own route. A custom
// catch-all stays too.
func TestKeepsPathRoutesAndCatchAll(t *testing.T) {
	e, src, cf, _ := newEngine(t, testConfig())
	cf.ingress = []cloudflare.IngressRule{
		{Hostname: "nas.example.com", Path: "/admin", Service: "http://10.0.0.8:5000"},
		{Service: "http_status:503"},
	}
	publish(t, e, src, router("nas", "Host(`nas.example.com`)"))
	publish(t, e, src, router("nas", "Host(`nas.example.com`)"), router("b", "Host(`b.example.com`)"))
	want := []cloudflare.IngressRule{
		{Hostname: "nas.example.com", Path: "/admin", Service: "http://10.0.0.8:5000"},
		{Hostname: "nas.example.com"}, {Hostname: "b.example.com"},
		{Service: "http_status:503"},
	}
	got := cf.ingress
	if len(got) != len(want) {
		t.Fatalf("ingress %+v", got)
	}
	for i := range want {
		if got[i].Hostname != want[i].Hostname || got[i].Path != want[i].Path || (want[i].Service != "" && got[i].Service != want[i].Service) {
			t.Errorf("rule %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// A wildcard must not hide a more specific route, whether published or made
// by hand.
func TestWildcardComesAfterSpecificRoutes(t *testing.T) {
	e, src, cf, _ := newEngine(t, testConfig())
	cf.ingress = []cloudflare.IngressRule{
		{Hostname: "nas.apps.example.com", Service: "http://10.0.0.8"},
		{Service: "http_status:404"},
	}
	publish(t, e, src,
		router("all", "Host(`*.example.com`)"),
		router("apps", "Host(`*.apps.example.com`)"),
		router("z", "Host(`z.apps.example.com`)"),
	)
	if got := cf.hostnames(); !slices.Equal(got, []string{"nas.apps.example.com", "z.apps.example.com", "*.apps.example.com", "*.example.com"}) {
		t.Fatalf("ingress order %v", got)
	}
}

// Extending a published rule so that it can no longer be read keeps its
// route and DNS record until the rule is fixed.
func TestUnreadableRuleKeepsItsRoute(t *testing.T) {
	cfg := testConfig()
	cfg.ResyncInterval = 0
	e, src, cf, st := newEngine(t, cfg)
	publish(t, e, src, router("a", "Host(`a.example.com`)"), router("b", "Host(`b.example.com`)"))
	cf.takeCalls()
	src.set([]traefik.Router{router("a", "Host(`a.example.com`) && ("), router("b", "Host(`b.example.com`)")}, nil)
	run, err := e.SyncNow(context.Background(), TriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	if got := cf.hostnames(); !slices.Equal(got, []string{"a.example.com", "b.example.com"}) {
		t.Fatalf("ingress %v", got)
	}
	if calls := cf.takeCalls(); len(calls) != 0 {
		t.Fatalf("changed %v (run %+v)", calls, run)
	}
	if !slices.Contains(st.Snapshot().Managed, "a.example.com") {
		t.Error("the held route is no longer counted as this service's")
	}
	if w := e.Status().Warnings; len(w) == 0 {
		t.Error("no warning about the unreadable rule")
	}
	// Once the rule is fixed and the host gone, the route goes too.
	src.set([]traefik.Router{router("b", "Host(`b.example.com`)")}, nil)
	if !e.Poll(t.Context(), TriggerChange, false) {
		t.Fatal("removing the unreadable router did not trigger ordinary polling")
	}
	if got := cf.hostnames(); !slices.Equal(got, []string{"b.example.com"}) {
		t.Fatalf("ingress %v", got)
	}
}

// A zone that cannot be read makes the sync incomplete, so the next poll
// tries again even with periodic resync off and no router change.
func TestUnreadableZoneIsRetried(t *testing.T) {
	cfg := testConfig()
	cfg.ResyncInterval = 0
	e, src, cf, st := newEngine(t, cfg)
	cf.failRead["dns:zone1"] = errors.New("forbidden")
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)")}, nil)
	ctx := context.Background()
	e.Poll(ctx, TriggerStartup, true)
	if run := st.Snapshot().History[0]; run.Result != "failed" && run.Result != "partial" {
		t.Fatalf("result %q", run.Result)
	}
	if len(cf.records["zone1"]) != 0 {
		t.Fatal("records written for an unreadable zone")
	}
	delete(cf.failRead, "dns:zone1")
	next := time.Now().Add(cfg.PollInterval) // the next poll comes one interval later
	e.now = func() time.Time { return next }
	if !e.Poll(ctx, TriggerChange, false) {
		t.Fatal("the next poll did not try again")
	}
	if recs := cf.records["zone1"]; len(recs) != 1 || recs[0].Name != "a.example.com" {
		t.Fatalf("records %+v", recs)
	}
}

// blockingSource holds Routers until released, to line up concurrent syncs.
type blockingSource struct {
	fakeSource
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingSource) Routers(ctx context.Context) ([]traefik.Router, error) {
	b.once.Do(func() {
		close(b.entered)
		<-b.release
	})
	return b.fakeSource.Routers(ctx)
}

// Once a pause is saved, no sync that was waiting can change Cloudflare.
func TestPauseStopsQueuedSyncs(t *testing.T) {
	st, _, _ := store.Open(t.TempDir())
	src := &blockingSource{entered: make(chan struct{}), release: make(chan struct{})}
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)")}, nil)
	cf := newFakeCF()
	e := New(testConfig(), src, cf, st, nil)
	ctx := context.Background()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = e.SyncNow(ctx, TriggerManual) }() // blocks in Routers
	<-src.entered
	go func() { defer wg.Done(); _, _ = e.SyncNow(ctx, TriggerManual) }() // waits for the first
	paused := make(chan int)
	go func() {
		e.Exclusive(func() { _ = st.Update(func(s *store.State) error { s.Paused = true; return nil }) })
		paused <- len(cf.takeCalls())
	}()
	close(src.release)
	<-paused
	wg.Wait()
	if after := cf.takeCalls(); len(after) != 0 {
		t.Fatalf("a sync changed Cloudflare after the pause was saved: %v", after)
	}
	if _, err := e.SyncNow(ctx, TriggerManual); !errors.Is(err, ErrPaused) {
		t.Fatalf("got %v", err)
	}
}

// A route added in Cloudflare between the sync's read and its write is not
// lost: the write stops, and the sync plans again with it.
func TestRouteAddedDuringSyncSurvives(t *testing.T) {
	e, src, cf, _ := newEngine(t, testConfig())
	cf.beforeSet = func(f *fakeCF) {
		f.ingress = append([]cloudflare.IngressRule{{Hostname: "ssh.example.com", Service: "ssh://10.0.0.5:22"}}, f.ingress...)
	}
	publish(t, e, src, router("a", "Host(`a.example.com`)"))
	if got := cf.hostnames(); !slices.Equal(got, []string{"ssh.example.com", "a.example.com"}) {
		t.Fatalf("ingress %v", got)
	}
}

// Protection counts only the routers that serve the hostname.
func TestProtectionCountsServingRoutersOnly(t *testing.T) {
	cfg := testConfig()
	cfg.SkipTLSRoutes = true
	badger := func(r *traefik.Router) { r.Middlewares = []string{"badger@http"} }
	routers := []traefik.Router{
		router("off", "Host(`a.example.com`)", badger, func(r *traefik.Router) { r.Status = "disabled" }),
		router("tls", "Host(`a.example.com`)", badger, func(r *traefik.Router) {
			r.TLS = &traefik.RouterTLS{CertResolver: "le", Options: "default"}
		}),
		router("public", "Host(`a.example.com`)"),
		router("api", "Host(`b.example.com`) && PathPrefix(`/api`)"),
		router("ui", "Host(`b.example.com`)", badger),
	}
	hosts, _ := Desired(cfg, "traefik", routers, store.State{})
	if a := hostByName(t, hosts, "a.example.com"); a.Protected || a.ProtectedPartly {
		t.Errorf("a: protected %v, partly %v", a.Protected, a.ProtectedPartly)
	}
	if b := hostByName(t, hosts, "b.example.com"); b.Protected || !b.ProtectedPartly {
		t.Errorf("b: protected %v, partly %v", b.Protected, b.ProtectedPartly)
	}
}

// While paused, the dashboard shows a new hostname as pending and a removed
// one as still on the tunnel, not as published or gone.
func TestStatusWhilePaused(t *testing.T) {
	e, src, cf, st := newEngine(t, testConfig())
	publish(t, e, src, router("old", "Host(`old.example.com`)"))
	cf.takeCalls()
	_ = st.Update(func(s *store.State) error { s.Paused = true; return nil })
	src.set([]traefik.Router{router("new", "Host(`new.example.com`)")}, nil)
	e.Poll(context.Background(), TriggerChange, false)
	if calls := cf.takeCalls(); len(calls) != 0 {
		t.Fatal("synced while paused")
	}
	hosts := e.Status().Hosts
	if h := hostByName(t, hosts, "new.example.com"); h.Route != RoutePending {
		t.Errorf("new: route %q", h.Route)
	}
	if h := hostByName(t, hosts, "old.example.com"); h.Status != StatusRemoving || h.Route != RouteRemoving {
		t.Errorf("old: %+v", h)
	}
}

func manyRouters(names ...string) []traefik.Router {
	var out []traefik.Router
	for _, n := range names {
		out = append(out, router(n, "Host(`"+n+".example.com`)"))
	}
	return out
}

// An automatic sync that would remove most hostnames at once is held back;
// a sync from the dashboard applies it.
func TestRemovalLimit(t *testing.T) {
	cfg := testConfig()
	cfg.MaxRemovePercent = 50
	e, src, cf, st := newEngine(t, cfg)
	publish(t, e, src, manyRouters("a", "b", "c", "d", "e")...)
	cf.takeCalls()

	src.set(manyRouters("a"), nil)
	if e.Poll(context.Background(), TriggerChange, false) {
		t.Fatal("the sync was not held back")
	}
	if calls := cf.takeCalls(); len(calls) != 0 {
		t.Fatalf("changed %v", calls)
	}
	if run := st.Snapshot().History[0]; run.Result != "held" || run.Error == "" {
		t.Fatalf("run %+v", run)
	}
	// Polling again does not repeat the held run.
	before := len(st.Snapshot().History)
	e.Poll(context.Background(), TriggerChange, false)
	if len(st.Snapshot().History) != before {
		t.Error("the held sync was recorded again")
	}
	if _, err := e.SyncNow(context.Background(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	if got := cf.hostnames(); !slices.Equal(got, []string{"a.example.com"}) {
		t.Fatalf("ingress %v", got)
	}

	// Removing one or two hostnames is never held back.
	publish(t, e, src, manyRouters("a", "b")...)
	src.set(manyRouters("a"), nil)
	if !e.Poll(context.Background(), TriggerChange, false) {
		t.Fatal("a small removal was held back")
	}
}

// DRY_RUN records what a sync would do and changes nothing.
func TestDryRun(t *testing.T) {
	cfg := testConfig()
	cfg.DryRun = true
	e, src, cf, st := newEngine(t, cfg)
	src.set(manyRouters("a", "b"), nil)
	run, err := e.SyncNow(context.Background(), TriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	if calls := cf.takeCalls(); len(calls) != 0 {
		t.Fatalf("changed %v", calls)
	}
	if run.Result != "dry-run" || len(run.Operations) != 3 {
		t.Fatalf("run %+v", run)
	}
	for _, op := range run.Operations {
		if op.Result != "skipped" {
			t.Errorf("op %+v", op)
		}
	}
	if len(st.Snapshot().History) != 1 {
		t.Error("the dry run was not recorded")
	}
}

// An ingress list cloudflared would refuse is never built on.
func TestRefusesBrokenIngress(t *testing.T) {
	e, src, cf, _ := newEngine(t, testConfig())
	cf.ingress = []cloudflare.IngressRule{{Service: "http_status:404"}, {Hostname: "a.example.com", Service: "http://a"}}
	src.set(manyRouters("b"), nil)
	if _, err := e.SyncNow(context.Background(), TriggerManual); err == nil {
		t.Fatal("expected an error")
	}
	if calls := writes(cf.takeCalls()); len(calls) != 0 {
		t.Fatalf("changed %v", calls)
	}
}

// However routes are mixed, the catch-all stays last, nothing is lost, and
// a wildcard never comes before a more specific route it would hide.
func FuzzArrange(f *testing.F) {
	f.Add("a.example.com,*.example.com,b.apps.example.com,*.apps.example.com", "/admin,,/x,")
	f.Add("*.example.com,x.example.com", ",")
	f.Fuzz(func(t *testing.T, hosts, paths string) {
		hs, ps := strings.Split(hosts, ","), strings.Split(paths, ",")
		var desired, extra []cloudflare.IngressRule
		for i, h := range hs {
			r := cloudflare.IngressRule{Hostname: h, Service: "http://s"}
			if i < len(ps) {
				r.Path = ps[i]
			}
			if r.Hostname == "" && r.Path == "" {
				continue // a second catch-all is not a valid input
			}
			if i%2 == 0 {
				desired = append(desired, r)
			} else {
				extra = append(extra, r)
			}
		}
		desired = append(desired, cloudflare.IngressRule{Service: "http_status:404"})
		out, err := Arrange(desired, extra, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != len(desired)+len(extra) {
			t.Fatalf("got %d rules from %d", len(out), len(desired)+len(extra))
		}
		if last := out[len(out)-1]; last.Hostname != "" || last.Path != "" {
			t.Fatalf("last rule %+v", last)
		}
		for i, a := range out {
			if !strings.HasPrefix(a.Hostname, "*.") {
				continue
			}
			for _, b := range out[i+1:] {
				if b.Hostname != "" && !strings.HasPrefix(b.Hostname, "*.") && strings.HasSuffix(b.Hostname, a.Hostname[1:]) {
					t.Fatalf("%s comes before %s in %v", a.Hostname, b.Hostname, out)
				}
			}
		}
	})
}
