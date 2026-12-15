package fakes_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/fakes"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/server"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

func TestNewProtectedHostnameThroughDashboard(t *testing.T) {
	testAccessDashboardLifecycle(t, "")
}

func TestAccessRetirementThroughDashboard(t *testing.T) {
	for _, action := range []string{"unpublish", "make-public"} {
		t.Run(action, func(t *testing.T) { testAccessDashboardLifecycle(t, action) })
	}
}

func testAccessDashboardLifecycle(t *testing.T, retirement string) {
	t.Helper()
	const hostname = "protected.example.com"
	const pw = "test-dashboard-password"
	cf := fakes.NewCloudflare(token, account, tunnel, "zone-com")
	mainCF := httptest.NewServer(cf)
	defer mainCF.Close()
	ts := httptest.NewServer(fakes.NewTraefik())
	defer ts.Close()
	var mu sync.Mutex
	var app cloudflare.AccessApp
	accessPosts, accessDeletes := 0, 0
	policyDomain := "example.com"
	accessAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer fixture-access-only" {
			t.Error("unexpected credential scope")
			w.WriteHeader(401)
			return
		}
		var result any
		policy := map[string]any{"id": "staff", "name": "Staff", "decision": "allow", "include": []map[string]any{{"email_domain": map[string]string{"domain": policyDomain}}}}
		switch r.Method + " " + r.URL.Path {
		case "GET /accounts/" + account + "/access/policies":
			result = []any{policy}
		case "GET /accounts/" + account + "/access/policies/staff":
			result = policy
		case "GET /accounts/" + account + "/access/apps":
			result = []any{}
			if app.ID != "" {
				result = []any{app}
			}
		case "GET /zones/zone-com/access/apps":
			result = []any{}
		case "POST /accounts/" + account + "/access/apps":
			if len(cf.Ingress()) != 1 || len(cf.Records("zone-com")) != 0 {
				t.Error("hostname published before verifying Access")
			}
			var in struct {
				Name   string
				Domain string
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Domain != hostname || in.Name == "" {
				t.Errorf("unsafe create request: %v", err)
				w.WriteHeader(400)
				return
			}
			accessPosts++
			app = cloudflare.AccessApp{ID: "fixture-app", Name: in.Name, Type: "self_hosted", Domain: in.Domain, Audience: strings.Repeat("b", 64)}
			result = app
		case "GET /accounts/" + account + "/access/apps/fixture-app":
			if app.ID == "" {
				http.NotFound(w, r)
				return
			}
			result = app
		case "DELETE /accounts/" + account + "/access/apps/fixture-app":
			if app.ID == "" {
				http.NotFound(w, r)
				return
			}
			if len(cf.Ingress()) != 1 || len(cf.Records("zone-com")) != 0 {
				t.Error("Access removal happened while DNS or ingress still existed")
				w.WriteHeader(http.StatusConflict)
				return
			}
			accessDeletes++
			app = cloudflare.AccessApp{}
			result = map[string]string{"id": "fixture-app"}
		case "GET /accounts/" + account + "/access/apps/fixture-app/policies":
			result = []map[string]string{{"id": "staff", "decision": "allow"}}
		default:
			t.Errorf("unhandled Access fixture request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result}); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer accessAPI.Close()
	cfg := &config.Config{
		CloudflareToken: token, CloudflareAccountID: account, CloudflareTunnelID: tunnel, CloudflareAPIBase: config.DefaultCloudflareAPI,
		AccessToken: "fixture-access-only", AccessTeam: "fixture-team",
		Zones: []config.Zone{{ID: "zone-com", Domain: "example.com"}}, TraefikAPIEndpoint: ts.URL,
		Dashboard: config.Dashboard{Auth: config.AuthPassword, Password: pw},
	}
	st, _, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := reconcile.New(cfg, traefik.NewClient(ts.URL), cloudflare.New(mainCF.URL, token, account, tunnel), st, nil)
	e.UseAccess(cloudflare.New(accessAPI.URL, cfg.AccessToken, account, tunnel))
	dash := httptest.NewServer(server.New(server.Options{Config: cfg, Engine: e, Store: st}))
	defer dash.Close()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	csrf := ""
	call := func(method, path string, payload any, expect int) map[string]any {
		t.Helper()
		var body io.Reader
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, dash.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", dash.URL)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		res, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		if err != nil || res.StatusCode != expect {
			t.Fatalf("%s %s: %d, %s, %v", method, path, res.StatusCode, raw, err)
		}
		var data map[string]any
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	session := call("POST", "/api/login", map[string]string{"password": pw}, 200)
	csrf, _ = session["csrfToken"].(string)
	if csrf == "" {
		t.Fatal("no signed-in session")
	}
	preview := call("POST", "/api/access/preview", map[string]string{"hostname": hostname, "service": "http://fixture:8080", "policyId": "staff"}, 200)
	id, _ := preview["id"].(string)
	if id == "" || len(cf.Ingress()) != 1 || len(cf.Records("zone-com")) != 0 {
		t.Fatal("preview had side effects")
	}
	call("POST", "/api/access/apply", map[string]any{"reviewId": id, "confirm": false}, 400)
	call("POST", "/api/access/apply", map[string]any{"reviewId": id, "confirm": true}, 200)
	call("POST", "/api/access/apply", map[string]any{"reviewId": id, "confirm": true}, 409)
	// Exercise the real reconcile.Engine as well as HTTP middleware. This
	// must read status outside the store mutation, without touching Cloudflare.
	call("PUT", "/api/access/exclusion", map[string]any{"hostname": hostname, "excluded": true}, 200)
	if mode := st.Snapshot().AccessModes[hostname]; mode != "exclude" || accessDeletes != 0 || len(cf.Ingress()) != 2 {
		t.Fatal("exclusion changed current Access enforcement")
	}

	rules := cf.Ingress()
	if len(rules) != 2 || rules[0].Hostname != hostname || rules[0].OriginRequest == nil {
		t.Fatal("expected exact protected ingress and unchanged catch-all")
	}
	var gate cloudflare.AccessOrigin
	if err := json.Unmarshal(rules[0].OriginRequest.Access, &gate); err != nil || !gate.Required ||
		gate.TeamName != cfg.AccessTeam || len(gate.AUDTag) != 1 || gate.AUDTag[0] != strings.Repeat("b", 64) {
		t.Fatalf("connector JWT gate mismatch: %+v (%v)", gate, err)
	}
	records := cf.Records("zone-com")
	mu.Lock()
	writes := accessPosts
	mu.Unlock()
	if len(records) != 1 || records[0].Name != hostname || records[0].Content != cfg.TunnelTarget() ||
		records[0].Proxied == nil || !*records[0].Proxied || writes != 1 || !st.Snapshot().Access[hostname].Published {
		t.Fatalf("expected one protected app/DNS record: %+v, %d", records, writes)
	}

	assertVerified := func(want bool) {
		t.Helper()
		got := call("GET", "/api/state", nil, 200)
		raw, err := json.Marshal(got["status"])
		if err != nil {
			t.Fatal(err)
		}
		var st reconcile.Status
		if err := json.Unmarshal(raw, &st); err != nil || len(st.Hosts) != 1 {
			t.Fatalf("expected one Access host in dashboard state: %v, %s", err, raw)
		}
		h := st.Hosts[0]
		if !h.AccessManaged || h.AccessVerified != want || (h.Route == reconcile.RouteLive) != want ||
			(h.AccessIssue == "") != want {
			t.Fatalf("unexpected current access verification: %+v", h)
		}
	}
	if !e.Poll(t.Context(), reconcile.TriggerManual, true) {
		t.Fatal("expected protected routing to be verified")
	}
	assertVerified(true)
	mu.Lock()
	policyDomain = "other.example.com"
	mu.Unlock()
	if e.Poll(t.Context(), reconcile.TriggerManual, true) {
		t.Fatal("an edited policy must stop writes")
	}
	assertVerified(false)
	if after := cf.Records("zone-com"); len(after) != 1 || after[0].ID != records[0].ID {
		t.Fatal("policy drift changed external state")
	}

	mu.Lock()
	policyDomain = "example.com"
	app.Destinations = []cloudflare.AccessDestination{{
		Type: "public", URI: hostname, Overrides: []json.RawMessage{
			json.RawMessage(`{"behavior":"public","path_pattern":"/health/*"}`),
		},
	}}
	mu.Unlock()
	if e.Poll(t.Context(), reconcile.TriggerManual, true) {
		t.Fatal("a new Access public path override must stop writes")
	}
	assertVerified(false)
	mu.Lock()
	app.Destinations = nil
	mu.Unlock()
	if retirement == "" {
		return
	}
	before := len(cf.Requests())
	p := call("POST", "/api/access/change-preview", map[string]string{
		"action": retirement, "hostname": hostname,
	}, 200)
	review, _ := p["id"].(string)
	if review == "" || len(cf.Requests()) != before || len(cf.Records("zone-com")) != 1 {
		t.Fatal("retirement preview was missing or changed provider state")
	}
	call("POST", "/api/access/change-apply", map[string]any{"reviewId": review, "confirm": false}, 400)
	if retirement == "make-public" {
		call("POST", "/api/access/change-apply", map[string]any{"reviewId": review, "confirm": true, "confirmHostname": "other.example.com"}, 409)
		// Issue a fresh preview after the mismatched confirmation.
		p = call("POST", "/api/access/change-preview", map[string]string{"action": retirement, "hostname": hostname}, 200)
		review, _ = p["id"].(string)
		if review == "" {
			t.Fatal("fresh make-public preview was not issued")
		}
	}
	if len(cf.Requests()) != before {
		t.Fatal("missing or incorrect confirmation wrote provider state")
	}
	applied := call("POST", "/api/access/change-apply", map[string]any{
		"reviewId": review, "confirm": true, "confirmHostname": hostname,
	}, 200)
	items, ok := applied["entries"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("expected one retirement outcome: %v", applied)
	}
	outcome, _ := items[0].(map[string]any)
	if outcome["hostname"] != hostname || outcome["status"] != "success" {
		t.Fatalf("retirement did not succeed: %v", applied)
	}
	call("POST", "/api/access/change-apply", map[string]any{
		"reviewId": review, "confirm": true, "confirmHostname": hostname,
	}, 409)
	want := []string{
		"DELETE /zones/zone-com/dns_records/" + records[0].ID,
		"PUT /accounts/" + account + "/cfd_tunnel/" + tunnel + "/configurations",
	}
	mu.Lock()
	deleted, remaining := accessDeletes, app.ID
	mu.Unlock()
	if deleted != 1 || remaining != "" || !slices.Equal(cf.Requests()[before:], want) ||
		len(cf.Ingress()) != 1 || len(cf.Records("zone-com")) != 0 {
		t.Fatalf("retirement writes differ from the expected journal: %v", cf.Requests()[before:])
	}
	mode := st.Snapshot().AccessModes[hostname]
	if retirement == "unpublish" {
		if mode != "unpublished" {
			t.Fatalf("expected durable unpublished hold, got %q", mode)
		}
	} else if mode != "public" {
		t.Fatalf("expected explicit public publication to be queued, got %q", mode)
	}
	if _, err := e.SyncNow(t.Context(), reconcile.TriggerManual); err != nil {
		t.Fatal(err)
	}
	public := retirement == "make-public"
	if (len(cf.Ingress()) == 2) != public || (len(cf.Records("zone-com")) == 1) != public {
		t.Fatalf("subsequent normal sync should set public=%t", public)
	}
	if public && (cf.Ingress()[0].Hostname != hostname || cf.Ingress()[0].OriginRequest != nil) {
		t.Fatal("normal sync did not publish the exact confirmed host without the managed Access gate")
	}
}
