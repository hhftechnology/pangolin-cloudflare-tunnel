package fakes_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/fakes"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

const (
	token   = "test-token"
	account = "acct1"
	tunnel  = "6ff42ae2-765d-4adf-8112-31c55c1551ef"
)

func setup(t *testing.T, overwrite bool) (*reconcile.Engine, *fakes.Cloudflare, *fakes.Traefik) {
	t.Helper()
	return setupWithResponses(t, overwrite, nil, nil)
}

func setupWithResponses(t *testing.T, overwrite bool, cfOverride, trOverride func(http.ResponseWriter, *http.Request) bool) (*reconcile.Engine, *fakes.Cloudflare, *fakes.Traefik) {
	t.Helper()
	cf := fakes.NewCloudflare(token, account, tunnel, "zone-com", "zone-org")
	tr := fakes.NewTraefik(fakes.DemoRouters()...)
	applyOverride := func(backend http.Handler, override func(http.ResponseWriter, *http.Request) bool) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if override == nil || !override(w, r) {
				backend.ServeHTTP(w, r)
			}
		})
	}
	cfSrv := httptest.NewServer(applyOverride(cf, cfOverride))
	trSrv := httptest.NewServer(applyOverride(tr, trOverride))
	t.Cleanup(cfSrv.Close)
	t.Cleanup(trSrv.Close)
	cfg, err := config.LoadFrom(config.Source{
		Lookup: func(k string) (string, bool) {
			v, ok := map[string]string{
				"CLOUDFLARE_API_TOKEN":     token,
				"CLOUDFLARE_ACCOUNT_ID":    account,
				"CLOUDFLARE_TUNNEL_ID":     tunnel,
				"CLOUDFLARE_API_BASE_URL":  cfSrv.URL,
				"CLOUDFLARE_ZONE_IDS":      "zone-com,zone-org",
				"DOMAIN_NAMES":             "example.com,example.org",
				"TRAEFIK_API_ENDPOINT":     trSrv.URL,
				"TRAEFIK_SERVICE_ENDPOINT": "https://traefik:443",
				"TRAEFIK_ENTRYPOINTS":      "websecure",
				"IGNORE_PATTERNS":          `^internal\.`,
				"DNS_OVERWRITE":            map[bool]string{true: "true", false: "false"}[overwrite],
				"DATA_DIR":                 t.TempDir(),
			}[k]
			return v, ok
		},
		ReadFile: func(string) ([]byte, error) { return nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	st, _, err := store.Open(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	client := cloudflare.New(cfg.CloudflareAPIBase, cfg.CloudflareToken, cfg.CloudflareAccountID, cfg.CloudflareTunnelID)
	return reconcile.New(cfg, traefik.NewClient(cfg.TraefikAPIEndpoint), client, st, nil), cf, tr
}

func names(rules []cloudflare.IngressRule) []string {
	var out []string
	for _, r := range rules {
		out = append(out, r.Hostname)
	}
	return out
}

func TestEndToEndAgainstFakes(t *testing.T) {
	e, cf, tr := setup(t, true)
	ctx := context.Background()
	staleID := cf.AddRecord("zone-com", cloudflare.DNSRecord{Type: "CNAME", Name: "old.example.com", Content: tunnel + ".cfargotunnel.com"})
	cf.AddRecord("zone-com", cloudflare.DNSRecord{Type: "A", Name: "vault.example.com", Content: "203.0.113.10"})

	run, err := e.SyncNow(ctx, reconcile.TriggerManual)
	if err != nil {
		t.Fatalf("sync: %v %+v", err, run)
	}
	want := []string{"cloud.example.com", "git.example.org", "grafana.example.com", "home.example.com",
		"media.example.com", "pangolin.example.com", "vault.example.com", ""}
	if got := names(cf.Ingress()); !slices.Equal(got, want) {
		t.Fatalf("ingress\n got %v\nwant %v", got, want)
	}
	// The dashboard shows every published hostname's record as ready.
	for _, h := range e.Status().Hosts {
		if h.Status == reconcile.StatusPublished && h.DNS != reconcile.DNSOK {
			t.Errorf("%s: DNS state %q after the sync, want %q", h.Hostname, h.DNS, reconcile.DNSOK)
		}
	}
	// Other tunnel settings survive.
	if string(cf.Config()["warp-routing"]) != `{"enabled":false}` {
		t.Error("warp-routing was dropped")
	}
	for _, r := range cf.Records("zone-com") {
		if r.ID == staleID {
			t.Error("stale record kept")
		}
		if r.Name == "vault.example.com" && (r.Type != "CNAME" || r.Content != tunnel+".cfargotunnel.com") {
			t.Errorf("A record not overwritten: %+v", r)
		}
		if r.Type == "CNAME" && (r.Proxied == nil || !*r.Proxied) {
			t.Errorf("record not proxied: %+v", r)
		}
	}
	if n := len(cf.Records("zone-org")); n != 1 {
		t.Errorf("zone-org records %d", n)
	}
	st := e.Status()
	var hosts = map[string]reconcile.Host{}
	for _, h := range st.Hosts {
		hosts[h.Hostname] = h
	}
	if !hosts["grafana.example.com"].Protected || !hosts["pangolin.example.com"].PangolinUI ||
		hosts["internal.example.com"].Status != reconcile.StatusIgnored || hosts["docs.example.com"].Status != reconcile.StatusRouterDisabled {
		t.Errorf("hosts %+v", hosts)
	}

	// A second sync changes nothing.
	before := len(cf.Requests())
	run, err = e.SyncNow(ctx, reconcile.TriggerManual)
	if err != nil || run.Result != "unchanged" || len(cf.Requests()) != before {
		t.Errorf("second sync %v %+v %v", err, run, cf.Requests()[before:])
	}

	// Traefik down: nothing is removed.
	tr.SetStatus(http.StatusBadGateway)
	if e.Poll(ctx, reconcile.TriggerSchedule, true) {
		t.Error("synced with Traefik down")
	}
	if len(cf.Requests()) != before || len(names(cf.Ingress())) != len(want) {
		t.Error("Cloudflare changed while Traefik was down")
	}
	tr.SetStatus(0)

	// A Cloudflare write failure is reported, then retried.
	cf.Fail("POST /zones/zone-com/dns_records", http.StatusForbidden)
	routers := append(fakes.DemoRouters(), traefik.Router{Name: "9-new@http", Rule: "Host(`new.example.com`)", Status: "enabled", EntryPoints: []string{"websecure"}})
	tr.SetRouters(routers)
	if _, err := e.SyncNow(ctx, reconcile.TriggerManual); err == nil {
		t.Error("expected a partial failure")
	}
	cf.Fail("POST /zones/zone-com/dns_records", 0)
	if !e.Poll(ctx, reconcile.TriggerChange, false) {
		t.Error("no retry after failure")
	}
	found := false
	for _, r := range cf.Records("zone-com") {
		found = found || r.Name == "new.example.com"
	}
	if !found {
		t.Error("new.example.com not created on retry")
	}
}

func TestEndToEndWithoutOverwrite(t *testing.T) {
	e, cf, _ := setup(t, false)
	cf.AddRecord("zone-com", cloudflare.DNSRecord{Type: "A", Name: "vault.example.com", Content: "203.0.113.10"})
	p, err := e.Preview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var conflict bool
	for _, c := range p.DNS {
		conflict = conflict || (c.Name == "vault.example.com" && c.Action == "conflict")
	}
	if !conflict {
		b, _ := json.Marshal(p.DNS)
		t.Fatalf("no conflict in %s", b)
	}
	if _, err := e.SyncNow(context.Background(), reconcile.TriggerManual); err != nil {
		t.Fatal(err)
	}
	for _, r := range cf.Records("zone-com") {
		if r.Name == "vault.example.com" && r.Type != "A" {
			t.Errorf("record overwritten: %+v", r)
		}
	}
}

func TestFakeCloudflareRejectsBadToken(t *testing.T) {
	cf := fakes.NewCloudflare(token, account, tunnel, "zone-com")
	srv := httptest.NewServer(cf)
	defer srv.Close()
	c := cloudflare.New(srv.URL, "wrong", account, tunnel)
	if _, err := c.Tunnel(context.Background()); err == nil {
		t.Error("bad token accepted")
	}
}

// nulls lists JSON paths that hold null. The dashboard maps over lists, so a
// nil Go slice reaching it as null breaks the page.
func nulls(t *testing.T, v any) []string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(any, string)
	walk = func(x any, path string) {
		switch x := x.(type) {
		case nil:
			out = append(out, path)
		case map[string]any:
			for k, v := range x {
				walk(v, path+"."+k)
			}
		case []any:
			for _, v := range x {
				walk(v, path+"[]")
			}
		}
	}
	walk(doc, "")
	return out
}

func TestDashboardDataHasNoNullLists(t *testing.T) {
	e, _, tr := setup(t, true)
	ctx := context.Background()

	// Before the first poll, and again with nothing to change after a sync.
	if n := nulls(t, e.Status()); len(n) > 0 {
		t.Errorf("status before the first poll has null at %v", n)
	}
	if _, err := e.SyncNow(ctx, reconcile.TriggerManual); err != nil {
		t.Fatal(err)
	}
	p, err := e.Preview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := nulls(t, p); len(n) > 0 {
		t.Errorf("plan without changes has null at %v", n)
	}
	st := e.Status()
	st.Tunnel = nil // a tunnel that hasn't been read yet is null on purpose
	if n := nulls(t, st); len(n) > 0 {
		t.Errorf("status after a sync has null at %v", n)
	}

	// With no routers at all.
	tr.SetRouters(nil)
	if p, err = e.Preview(ctx); err != nil {
		t.Fatal(err)
	}
	if n := nulls(t, p); len(n) > 0 {
		t.Errorf("plan without routers has null at %v", n)
	}
}

// A route made by hand in Cloudflare survives every sync, and so does its
// DNS record, even with DNS cleanup on (issue #5).
func TestHandMadeRoutesSurvive(t *testing.T) {
	e, cf, tr := setup(t, true)
	ctx := context.Background()
	cf.SetIngress([]cloudflare.IngressRule{
		{Hostname: "ssh.example.com", Service: "ssh://10.0.0.5:22"},
		{Service: "http_status:404"},
	})
	cf.AddRecord("zone-com", cloudflare.DNSRecord{Type: "CNAME", Name: "ssh.example.com", Content: tunnel + ".cfargotunnel.com", Proxied: new(true)})

	for _, routers := range [][]traefik.Router{fakes.DemoRouters(), nil} {
		tr.SetRouters(routers)
		if _, err := e.SyncNow(ctx, reconcile.TriggerManual); err != nil {
			t.Fatal(err)
		}
		rules := cf.Ingress()
		if !slices.ContainsFunc(rules, func(r cloudflare.IngressRule) bool {
			return r.Hostname == "ssh.example.com" && r.Service == "ssh://10.0.0.5:22"
		}) || rules[len(rules)-1].Service != "http_status:404" {
			t.Fatalf("hand-made route lost: %v", names(rules))
		}
		if !slices.ContainsFunc(cf.Records("zone-com"), func(r cloudflare.DNSRecord) bool { return r.Name == "ssh.example.com" }) {
			t.Fatal("hand-made route's DNS record was deleted")
		}
	}
}

// Settings on a hand-made route that this service has no field for, such as
// timeouts or Access, reach Cloudflare unchanged after a sync.
func TestHandMadeRouteSettingsSurvive(t *testing.T) {
	e, cf, _ := setup(t, true)
	const ssh = `{"hostname":"ssh.example.com","service":"ssh://10.0.0.5:22","originRequest":{"connectTimeout":"10s","noTLSVerify":true,"access":{"required":true,"teamName":"team","audTag":["aud1"]}}}`
	const catchAll = `{"service":"http_status:503","originRequest":{"keepAliveTimeout":"30s"}}`
	cf.SetIngressJSON("[" + ssh + "," + catchAll + "]")
	if _, err := e.SyncNow(context.Background(), reconcile.TriggerManual); err != nil {
		t.Fatal(err)
	}
	var rules []json.RawMessage
	if err := json.Unmarshal(cf.Config()["ingress"], &rules); err != nil {
		t.Fatal(err)
	}
	same := func(a, b string) bool {
		var x, y any
		_ = json.Unmarshal([]byte(a), &x)
		_ = json.Unmarshal([]byte(b), &y)
		ja, _ := json.Marshal(x)
		jb, _ := json.Marshal(y)
		return string(ja) == string(jb)
	}
	if !slices.ContainsFunc(rules, func(r json.RawMessage) bool { return same(string(r), ssh) }) {
		t.Errorf("hand-made route changed: %s", cf.Config()["ingress"])
	}
	if !same(string(rules[len(rules)-1]), catchAll) {
		t.Errorf("catch-all changed: %s", rules[len(rules)-1])
	}
}
