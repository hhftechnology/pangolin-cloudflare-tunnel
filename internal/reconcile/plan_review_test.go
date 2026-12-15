package reconcile

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

func TestSyncReportsUnownedWholeHostWithoutWrites(t *testing.T) {
	cfg := testConfig()
	cfg.DNSOverwrite = false
	e, src, cf, _ := newEngine(t, cfg)
	const host = "files.example.com"
	original := []cloudflare.IngressRule{
		{Hostname: host, Service: "http://existing:8080"},
		{Service: "http_status:404"},
	}
	cf.ingress = slices.Clone(original)
	src.set([]traefik.Router{router("files", "Host(`"+host+"`)")}, nil)
	if _, err := e.SyncNow(t.Context(), TriggerManual); err == nil || !strings.Contains(err.Error(), "managed outside this service") {
		t.Fatalf("expected ownership conflict, got %v", err)
	}
	if calls := cf.takeCalls(); len(calls) != 0 {
		t.Fatalf("ownership conflict issued writes: %v", calls)
	}
	live, err := cf.Ingress(t.Context())
	if err != nil || !cloudflare.SameIngress(original, live) {
		t.Fatalf("unowned route changed: %v %v", live, err)
	}
}

func TestSyncPreservesRecordedManagedOriginFields(t *testing.T) {
	raw, err := os.ReadFile("../cloudflare/testdata/recorded/configuration.json")
	if err != nil {
		t.Fatal(err)
	}
	var configReply struct {
		Result struct {
			Config struct {
				Ingress []cloudflare.IngressRule
			}
		}
	}
	if err := json.Unmarshal(raw, &configReply); err != nil {
		t.Fatal(err)
	}
	original := configReply.Result.Config.Ingress
	if len(original) < 2 {
		t.Fatal("recorded fixture lacks managed route")
	}
	// Simulate an additional provider-owned field on each level.
	var decorated cloudflare.IngressRule
	if err := json.Unmarshal([]byte(`{"hostname":"app.pct-test.example.com","service":"https://gerbil:443","originRequest":{"access":{"required":true},"noTLSVerify":true,"connectTimeout":10,"httpHostHeader":"app.pct-test.example.com","originServerName":"app.pct-test.example.com","keepAliveConnections":50},"providerMetadata":{"source":"fixture"}}`), &decorated); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.TraefikServiceEndpoint = "https://gerbil:443"
	e, src, cf, st := newEngine(t, cfg)
	host := original[0].Hostname
	if decorated.Hostname != host {
		t.Fatalf("decorated rule no longer matches recorded fixture: %s", host)
	}
	original[0] = decorated
	cf.ingress = original
	if err := st.Update(func(s *store.State) error {
		s.Overrides[host] = store.HostOverride{NoTLSVerify: ptr(false), HTTP2Origin: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	src.set([]traefik.Router{router("managed-app", "Host(`"+host+"`)"), router("other-app", "Host(`other.example.com`)")}, nil)
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	live, err := cf.Ingress(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(live, func(r cloudflare.IngressRule) bool { return r.Hostname == host })
	if i < 0 {
		t.Fatalf("managed route %s disappeared", host)
	}
	got, err := json.Marshal(live[i])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"providerMetadata":{"source":"fixture"}`, `"access":{"required":true}`, `"connectTimeout":10`, `"keepAliveConnections":50`, `"noTLSVerify":false`, `"http2Origin":true`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("managed ingress %s does not contain %s", got, want)
		}
	}
	if !slices.Contains(cf.takeCalls(), "set-ingress") {
		t.Fatal("test did not exercise ingress update")
	}
}

func TestDNSCleanupKeepsNamesUnderExternalRoutes(t *testing.T) {
	for _, tt := range []struct {
		name  string
		rules []cloudflare.IngressRule
		want  []string
	}{
		{"wildcard", []cloudflare.IngressRule{{Hostname: "*.apps.example.com", Service: "http://external:80"}, {Service: "http_status:404"}}, []string{"delete:stale.example.com"}},
		{"catch-all", []cloudflare.IngressRule{{Service: "http://external:80"}}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, _, cf, _ := newEngine(t, testConfig())
			cf.ingress = tt.rules
			cf.add("zone1", cloudflare.DNSRecord{Type: "CNAME", Name: "files.apps.example.com", Content: target, Proxied: ptr(true)})
			cf.add("zone1", cloudflare.DNSRecord{Type: "CNAME", Name: "stale.example.com", Content: target, Proxied: ptr(true)})
			if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
				t.Fatal(err)
			}
			if got := cf.takeCalls(); !slices.Equal(got, tt.want) {
				t.Fatalf("DNS writes = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDashboardWholeHostOwnershipIsSeparateFromExternalPath(t *testing.T) {
	e, _, cf, st := newEngine(t, testConfig())
	const host = "app.example.com"
	manual := cloudflare.IngressRule{Hostname: host, Path: "^/staff", Service: "http://existing:8080"}
	cf.ingress = []cloudflare.IngressRule{manual, {Service: "http_status:404"}}
	if err := st.Update(func(s *store.State) error {
		s.Rules = []store.Rule{{ID: "r1", Hostname: host, Service: "http://dashboard:8080"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	if got := st.Snapshot().Managed; !slices.Equal(got, []string{host}) {
		t.Fatalf("dashboard whole-host ownership not saved: %v", got)
	}
	if err := st.Update(func(s *store.State) error { s.Rules = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	got, err := cf.Ingress(t.Context())
	want := []cloudflare.IngressRule{manual, {Service: "http_status:404"}}
	if err != nil || !cloudflare.SameIngress(got, want) {
		t.Fatalf("whole-host route was not removed separately: %+v %v", got, err)
	}
	records, err := cf.DNSRecords(t.Context(), "zone1")
	if err != nil || len(records) != 1 || records[0].Name != host {
		t.Fatalf("manual path's DNS was not retained: %+v %v", records, err)
	}
}

func TestRecordedRedirectTwinsDoNotDiluteAuthCoverage(t *testing.T) {
	data, err := os.ReadFile("../traefik/testdata/pangolin-traefik-config.json")
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(data); err != nil {
			t.Errorf("serve recorded Pangolin configuration: %v", err)
		}
	}))
	defer api.Close()
	routers, err := traefik.NewPangolinClient(api.URL, "").Routers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.Zones[0].Domain = "example.test"
	cfg.TraefikEntrypoints = []string{"web", "websecure"}
	hosts, _ := Desired(cfg, "pangolin", routers, store.State{})
	const name = "app1.example.test"
	if h := hostByName(t, hosts, name); !h.Protected || h.ProtectedPartly {
		t.Fatalf("redirect-only twin diluted auth coverage: %+v", h)
	}
	// A separately serving HTTP path still contributes to coverage.
	routers = append(routers, router("docs-router", "Host(`"+name+"`) && PathPrefix(`/public`)", func(r *traefik.Router) {
		r.EntryPoints = []string{"web"}
	}))
	hosts, _ = Desired(cfg, "pangolin", routers, store.State{})
	if h := hostByName(t, hosts, name); h.Protected || !h.ProtectedPartly {
		t.Fatalf("serving public path was excluded too: %+v", h)
	}
}
