package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

const password = "correct horse battery"

type fakeEngine struct {
	mu       sync.Mutex
	healthy  bool
	triggers []string
	syncErr  error
}

func (f *fakeEngine) Status() reconcile.Status {
	return reconcile.Status{Source: "traefik", Hosts: []reconcile.Host{{Hostname: "a.example.com", Status: "published"}}}
}
func (f *fakeEngine) Healthy() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.healthy }
func (f *fakeEngine) Trigger(r string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.triggers = append(f.triggers, r)
}
func (f *fakeEngine) SyncNow(context.Context, string) (store.Run, error) {
	if f.syncErr != nil {
		return store.Run{}, f.syncErr
	}
	return store.Run{ID: "run1", Result: "success"}, nil
}
func (f *fakeEngine) Preview(context.Context) (reconcile.Plan, error) {
	return reconcile.Plan{IngressChanged: true}, nil
}
func (f *fakeEngine) Exclusive(fn func()) { fn() }
func (f *fakeEngine) triggered() int      { f.mu.Lock(); defer f.mu.Unlock(); return len(f.triggers) }

func testConfig(auth, pw string) *config.Config {
	return &config.Config{
		CloudflareToken: "secret-token-value", CloudflareAccountID: "acct", CloudflareTunnelID: "tunnel",
		Zones:              []config.Zone{{ID: "zone1", Domain: "example.com"}},
		TraefikAPIEndpoint: "http://traefik:8080/api", TraefikEntrypoints: []string{"websecure"},
		TraefikServiceEndpoint: "https://traefik:443", PollInterval: 10 * time.Second,
		Dashboard: config.Dashboard{Auth: auth, Password: pw},
	}
}

type harness struct {
	t      *testing.T
	srv    *httptest.Server
	client *http.Client
	engine *fakeEngine
	store  *store.Store
	csrf   string
	now    time.Time
	nowMu  sync.Mutex
}

func newHarness(t *testing.T, cfg *config.Config, ui fstest.MapFS) *harness {
	t.Helper()
	st, _, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, engine: &fakeEngine{healthy: true}, store: st, now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	var uiFS any = ui
	opt := Options{Config: cfg, Engine: h.engine, Store: st, Version: "test", Now: h.clock}
	if ui != nil {
		opt.UI = uiFS.(fstest.MapFS)
	}
	h.srv = httptest.NewServer(New(opt))
	t.Cleanup(h.srv.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	h.client = &http.Client{Jar: jar, Timeout: 5 * time.Second}
	return h
}

func (h *harness) clock() time.Time { h.nowMu.Lock(); defer h.nowMu.Unlock(); return h.now }
func (h *harness) advance(d time.Duration) {
	h.nowMu.Lock()
	defer h.nowMu.Unlock()
	h.now = h.now.Add(d)
}

func (h *harness) do(method, path string, body any, hdr map[string]string) (*http.Response, map[string]any) {
	h.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			h.t.Fatal(err)
		}
		r = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(h.t.Context(), method, h.srv.URL+path, r)
	if err != nil {
		h.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.csrf != "" {
		req.Header.Set(csrfHeader, h.csrf)
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		if k == "RemoteAddr" {
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	var out map[string]any
	if strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(raw, &out); err != nil {
			h.t.Fatal(err)
		}
	}
	return resp, out
}

func (h *harness) login() {
	h.t.Helper()
	resp, body := h.do("POST", "/api/login", map[string]string{"password": password}, nil)
	if resp.StatusCode != 200 {
		h.t.Fatalf("login %d %v", resp.StatusCode, body)
	}
	h.csrf = body["csrfToken"].(string)
}

func TestHealthz(t *testing.T) {
	h := newHarness(t, testConfig("password", password), nil)
	if resp, _ := h.do("GET", "/healthz", nil, nil); resp.StatusCode != 200 {
		t.Errorf("healthy %d", resp.StatusCode)
	}
	h.engine.healthy = false
	if resp, _ := h.do("GET", "/healthz", nil, nil); resp.StatusCode != 503 {
		t.Errorf("unhealthy %d", resp.StatusCode)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := newHarness(t, testConfig("password", password), nil)
	resp, _ := h.do("GET", "/api/session", nil, nil)
	for _, k := range []string{"Content-Security-Policy", "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy"} {
		if resp.Header.Get(k) == "" {
			t.Errorf("missing %s", k)
		}
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
		resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("headers %v", resp.Header)
	}
}

func TestDashboardDisabledWithoutPassword(t *testing.T) {
	h := newHarness(t, testConfig("password", ""), fstest.MapFS{"index.html": {Data: []byte("<html>")}})
	for _, p := range []string{"/api/session", "/api/state", "/"} {
		if resp, _ := h.do("GET", p, nil, nil); resp.StatusCode != 404 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if resp, _ := h.do("GET", "/healthz", nil, nil); resp.StatusCode != 200 {
		t.Errorf("healthz %d", resp.StatusCode)
	}
}

func TestLoginFlow(t *testing.T) {
	h := newHarness(t, testConfig("password", password), nil)
	if resp, _ := h.do("GET", "/api/state", nil, nil); resp.StatusCode != 401 {
		t.Fatalf("state without session %d", resp.StatusCode)
	}
	_, s := h.do("GET", "/api/session", nil, nil)
	if s["authenticated"] != false || s["csrfToken"] != nil || s["authMode"] != "password" {
		t.Errorf("session %v", s)
	}
	if resp, _ := h.do("POST", "/api/login", map[string]string{"password": "wrong password!"}, nil); resp.StatusCode != 401 {
		t.Errorf("wrong password %d", resp.StatusCode)
	}
	resp, body := h.do("POST", "/api/login", map[string]string{"password": password}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("login %d", resp.StatusCode)
	}
	c := resp.Cookies()[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Name != sessionCookie {
		t.Errorf("cookie %+v", c)
	}
	h.csrf = body["csrfToken"].(string)
	resp, state := h.do("GET", "/api/state", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("state %d", resp.StatusCode)
	}
	raw, _ := json.Marshal(state)
	if strings.Contains(string(raw), "secret-token-value") || strings.Contains(string(raw), password) {
		t.Error("state leaks a secret")
	}
	if state["settings"].(map[string]any)["tunnelTarget"] != "tunnel.cfargotunnel.com" {
		t.Errorf("settings %v", state["settings"])
	}

	// Writes need the CSRF token.
	saved := h.csrf
	h.csrf = ""
	if resp, _ := h.do("POST", "/api/sync", map[string]any{}, nil); resp.StatusCode != 403 {
		t.Errorf("sync without csrf %d", resp.StatusCode)
	}
	h.csrf = "wrong"
	if resp, _ := h.do("POST", "/api/sync", map[string]any{}, nil); resp.StatusCode != 403 {
		t.Errorf("sync with wrong csrf %d", resp.StatusCode)
	}
	h.csrf = saved
	if resp, _ := h.do("POST", "/api/sync", map[string]any{}, map[string]string{"Origin": "https://evil.example"}); resp.StatusCode != 403 {
		t.Errorf("cross-origin sync %d", resp.StatusCode)
	}
	if resp, body := h.do("POST", "/api/sync", map[string]any{}, nil); resp.StatusCode != 200 || body["result"] != "success" {
		t.Errorf("sync %d %v", resp.StatusCode, body)
	}

	if resp, _ := h.do("POST", "/api/logout", nil, nil); resp.StatusCode != 204 {
		t.Errorf("logout %d", resp.StatusCode)
	}
	if resp, _ := h.do("GET", "/api/state", nil, nil); resp.StatusCode != 401 {
		t.Errorf("state after logout %d", resp.StatusCode)
	}
}

func TestSessionExpires(t *testing.T) {
	h := newHarness(t, testConfig("password", password), nil)
	h.login()
	h.advance(sessionTTL + time.Minute)
	if resp, _ := h.do("GET", "/api/state", nil, nil); resp.StatusCode != 401 {
		t.Errorf("expired session %d", resp.StatusCode)
	}
}

func TestLoginLockout(t *testing.T) {
	h := newHarness(t, testConfig("password", password), nil)
	for range maxFailures {
		h.do("POST", "/api/login", map[string]string{"password": "nope nope nope"}, nil)
	}
	resp, _ := h.do("POST", "/api/login", map[string]string{"password": password}, nil)
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("locked out login %d", resp.StatusCode)
	}
	h.advance(lockoutPeriod + time.Second)
	if resp, _ := h.do("POST", "/api/login", map[string]string{"password": password}, nil); resp.StatusCode != 200 {
		t.Errorf("after lockout %d", resp.StatusCode)
	}
}

func TestAuthNone(t *testing.T) {
	h := newHarness(t, testConfig("none", ""), nil)
	_, s := h.do("GET", "/api/session", nil, nil)
	if s["authenticated"] != true || s["csrfToken"] == "" {
		t.Fatalf("session %v", s)
	}
	if resp, _ := h.do("PUT", "/api/pause", map[string]bool{"paused": true}, nil); resp.StatusCode != 403 {
		t.Errorf("write without token %d", resp.StatusCode)
	}
	h.csrf = s["csrfToken"].(string)
	if resp, _ := h.do("PUT", "/api/pause", map[string]bool{"paused": true}, nil); resp.StatusCode != 200 {
		t.Errorf("pause %d", resp.StatusCode)
	}
	if !h.store.Snapshot().Paused {
		t.Error("not paused")
	}
	if resp, _ := h.do("POST", "/api/login", map[string]string{"password": "x"}, nil); resp.StatusCode != 400 {
		t.Errorf("login with auth off %d", resp.StatusCode)
	}
}

func TestPauseAndHosts(t *testing.T) {
	h := newHarness(t, testConfig("password", password), nil)
	h.login()
	if resp, _ := h.do("PUT", "/api/pause", map[string]any{}, nil); resp.StatusCode != 400 {
		t.Errorf("pause without value %d", resp.StatusCode)
	}
	h.do("PUT", "/api/pause", map[string]bool{"paused": true}, nil)
	h.engine.syncErr = reconcile.ErrPaused
	if resp, _ := h.do("POST", "/api/sync", map[string]any{}, nil); resp.StatusCode != 409 {
		t.Errorf("sync while paused %d", resp.StatusCode)
	}
	h.engine.syncErr = errors.New("cloudflare is down")
	if resp, _ := h.do("POST", "/api/sync", map[string]any{}, nil); resp.StatusCode != 502 {
		t.Errorf("sync failure %d", resp.StatusCode)
	}
	resp, _ := h.do("PUT", "/api/pause", map[string]bool{"paused": false}, nil)
	if resp.StatusCode != 200 || h.engine.triggered() != 1 {
		t.Errorf("resume %d triggers %d", resp.StatusCode, h.engine.triggered())
	}

	resp, _ = h.do("PUT", "/api/hosts/App.Example.com", map[string]any{"disabled": true, "noTLSVerify": false}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("put host %d", resp.StatusCode)
	}
	o := h.store.Snapshot().Overrides["app.example.com"]
	if !o.Disabled || o.NoTLSVerify == nil || *o.NoTLSVerify {
		t.Errorf("override %+v", o)
	}
	// An empty override is removed.
	h.do("PUT", "/api/hosts/app.example.com", map[string]any{}, nil)
	if _, ok := h.store.Snapshot().Overrides["app.example.com"]; ok {
		t.Error("empty override kept")
	}
	h.do("PUT", "/api/hosts/app.example.com", map[string]any{"http2Origin": true}, nil)
	if resp, _ := h.do("DELETE", "/api/hosts/app.example.com", nil, nil); resp.StatusCode != 204 {
		t.Errorf("delete %d", resp.StatusCode)
	}
	if len(h.store.Snapshot().Overrides) != 0 {
		t.Error("override not deleted")
	}
	if resp, _ := h.do("PUT", "/api/hosts/localhost", map[string]any{}, nil); resp.StatusCode != 400 {
		t.Errorf("bad hostname %d", resp.StatusCode)
	}
	if resp, _ := h.do("PUT", "/api/hosts/a.example.com", map[string]any{"bogus": 1}, nil); resp.StatusCode != 400 {
		t.Errorf("unknown field %d", resp.StatusCode)
	}
}

func TestRules(t *testing.T) {
	h := newHarness(t, testConfig("password", password), nil)
	h.login()
	resp, rule := h.do("POST", "/api/rules", map[string]any{"hostname": "NAS.example.com", "service": "http://192.168.1.10:5000"}, nil)
	if resp.StatusCode != 201 || rule["hostname"] != "nas.example.com" || rule["id"] == "" {
		t.Fatalf("create %d %v", resp.StatusCode, rule)
	}
	id := rule["id"].(string)
	if resp, _ := h.do("POST", "/api/rules", map[string]any{"hostname": "nas.example.com", "service": "http://x:1"}, nil); resp.StatusCode != 409 {
		t.Errorf("duplicate %d", resp.StatusCode)
	}
	bad := []map[string]any{
		{"hostname": "nas", "service": "http://x"},
		{"hostname": "a.other.net", "service": "http://x"},
		{"hostname": "b.example.com", "service": "ftp://x"},
		{"hostname": "b.example.com", "service": "http://user:pw@x"},
		{"hostname": "b.example.com", "service": "http://x/path"},
		{"hostname": "b.example.com", "service": "http://"},
		{"hostname": "b.example.com", "service": "http://bad host"},
	}
	for _, b := range bad {
		if resp, body := h.do("POST", "/api/rules", b, nil); resp.StatusCode != 400 || body["error"] == "" {
			t.Errorf("%v: %d", b, resp.StatusCode)
		}
	}
	for _, svc := range []string{"https://app:443", "tcp://db:5432", "ssh://10.0.0.1:22", "http://[::1]:80", "hello_world"} {
		resp, r := h.do("POST", "/api/rules", map[string]any{"hostname": "x" + strings.NewReplacer(":", "", "/", "", "[", "", "]", "", ".", "").Replace(svc) + ".example.com", "service": svc}, nil)
		if resp.StatusCode != 201 {
			t.Errorf("%s: %d %v", svc, resp.StatusCode, r)
		}
	}

	resp, upd := h.do("PUT", "/api/rules/"+id, map[string]any{"hostname": "nas.example.com", "service": "https://192.168.1.10:5001", "noTLSVerify": true, "disabled": true}, nil)
	if resp.StatusCode != 200 || upd["noTLSVerify"] != true || upd["disabled"] != true {
		t.Errorf("update %d %v", resp.StatusCode, upd)
	}
	if resp, _ := h.do("PUT", "/api/rules/missing", map[string]any{"hostname": "z.example.com", "service": "http://z"}, nil); resp.StatusCode != 404 {
		t.Errorf("update missing %d", resp.StatusCode)
	}
	if resp, _ := h.do("DELETE", "/api/rules/"+id, nil, nil); resp.StatusCode != 204 {
		t.Errorf("delete %d", resp.StatusCode)
	}
	if resp, _ := h.do("DELETE", "/api/rules/"+id, nil, nil); resp.StatusCode != 404 {
		t.Errorf("delete again %d", resp.StatusCode)
	}
	if h.engine.triggered() < 2 {
		t.Error("rule changes should trigger a sync")
	}
}

func TestBodyLimitsAndContentType(t *testing.T) {
	h := newHarness(t, testConfig("password", password), nil)
	h.login()
	status := func(method, path, contentType, body string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, h.srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(csrfHeader, h.csrf)
		req.Header.Set("Content-Type", contentType)
		resp, err := h.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}
	if got := status(http.MethodPut, "/api/pause", "text/plain", `{"paused":true}`); got != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain %d", got)
	}
	big := `{"hostname":"` + strings.Repeat("a", maxBody) + `"}`
	if got := status(http.MethodPost, "/api/rules", "application/json", big); got != http.StatusBadRequest {
		t.Errorf("big body %d", got)
	}
	if resp, _ := h.do("GET", "/api/nope", nil, nil); resp.StatusCode != 404 {
		t.Errorf("unknown api %d", resp.StatusCode)
	}
	if resp, _ := h.do("GET", "/api/plan", nil, nil); resp.StatusCode != 200 {
		t.Errorf("plan %d", resp.StatusCode)
	}
}

func TestStatic(t *testing.T) {
	ui := fstest.MapFS{
		"index.html":      {Data: []byte("<html>app</html>")},
		"assets/app-1.js": {Data: []byte("console.log(1)")},
		"favicon.svg":     {Data: []byte("<svg/>")},
		".hidden":         {Data: []byte("x")},
	}
	h := newHarness(t, testConfig("password", password), ui)
	get := func(p string) (*http.Response, string) {
		resp, err := h.client.Get(h.srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(b)
	}
	if resp, body := get("/"); resp.StatusCode != 200 || body != "<html>app</html>" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("index %d %q", resp.StatusCode, body)
	}
	if resp, _ := get("/assets/app-1.js"); !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("asset cache %q", resp.Header.Get("Cache-Control"))
	}
	if resp, _ := get("/assets/missing.js"); resp.StatusCode != 404 {
		t.Errorf("missing asset %d", resp.StatusCode)
	}
	if _, body := get("/services"); body != "<html>app</html>" {
		t.Error("client routes should get index.html")
	}
	if _, body := get("/.hidden"); body != "<html>app</html>" {
		t.Error("dot files are not served")
	}
	if _, body := get("/../../etc/passwd"); body != "<html>app</html>" {
		t.Error("path traversal")
	}

	h2 := newHarness(t, testConfig("none", ""), fstest.MapFS{})
	resp, err := h2.client.Get(h2.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 503 {
		t.Errorf("no build %d", resp.StatusCode)
	}
}

func TestValidService(t *testing.T) {
	if validService("http_status:404") != nil || validService("http://a:1") != nil || validService("unix:/x") == nil {
		t.Error("validService")
	}
}

func TestSentence(t *testing.T) {
	for in, want := range map[string]string{
		"wrong password":            "Wrong password.",
		"Already done.":             "Already done.",
		"  é ok  ":                  "É ok.",
		"":                          "Internal Server Error.",
		"is this a question?":       "Is this a question?",
		"cloudflare said: 403 nope": "Cloudflare said: 403 nope.",
	} {
		if got := sentence(in); got != want {
			t.Errorf("sentence(%q) = %q, want %q", in, got, want)
		}
	}
}
