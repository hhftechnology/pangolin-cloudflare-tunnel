package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

// S1: in open mode a page on another site that rebinds its DNS name to the
// dashboard's address must not read the write token or change anything.
func TestOpenModeRefusesForeignHost(t *testing.T) {
	h := newHarness(t, testConfig("none", ""), nil)
	foreign := map[string]string{"Host": "attacker.example", "Origin": "http://attacker.example"}
	if resp, body := h.do("GET", "/api/session", nil, foreign); resp.StatusCode != http.StatusMisdirectedRequest || body["csrfToken"] != nil {
		t.Fatalf("foreign host session %d %v", resp.StatusCode, body)
	}
	if resp, _ := h.do("PUT", "/api/pause", map[string]bool{"paused": true}, foreign); resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("foreign host write %d", resp.StatusCode)
	}
	if resp, _ := h.do("GET", "/", nil, foreign); resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("foreign host page %d", resp.StatusCode)
	}
	if resp, _ := h.do("GET", "/healthz", nil, foreign); resp.StatusCode != http.StatusOK {
		t.Errorf("healthz must stay reachable for probes: %d", resp.StatusCode)
	}
	for _, host := range []string{"localhost:8080", "127.0.0.1:8080", "[::1]:8080", "192.168.1.20:8080", "LOCALHOST."} {
		if resp, _ := h.do("GET", "/api/session", nil, map[string]string{"Host": host}); resp.StatusCode != http.StatusOK {
			t.Errorf("%s: %d", host, resp.StatusCode)
		}
	}
	if h.store.Snapshot().Paused {
		t.Error("foreign page paused syncing")
	}
}

func TestDashboardHostsAllowList(t *testing.T) {
	cfg := testConfig("none", "")
	cfg.Dashboard.Hosts = []string{"dash.example.com"}
	h := newHarness(t, cfg, nil)
	if resp, _ := h.do("GET", "/api/session", nil, map[string]string{"Host": "Dash.Example.com:443"}); resp.StatusCode != http.StatusOK {
		t.Errorf("listed host %d", resp.StatusCode)
	}
	if resp, _ := h.do("GET", "/api/session", nil, map[string]string{"Host": "evil.dash.example.com"}); resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("subdomain of listed host %d", resp.StatusCode)
	}

	// With a password any name works unless the operator lists names.
	pw := newHarness(t, testConfig("password", password), nil)
	if resp, _ := pw.do("GET", "/api/session", nil, map[string]string{"Host": "dash.example.org"}); resp.StatusCode != http.StatusOK {
		t.Errorf("password mode without a list %d", resp.StatusCode)
	}
	cfg = testConfig("password", password)
	cfg.Dashboard.Hosts = []string{"dash.example.com"}
	listed := newHarness(t, cfg, nil)
	if resp, _ := listed.do("GET", "/api/session", nil, map[string]string{"Host": "dash.example.org"}); resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("password mode with a list %d", resp.StatusCode)
	}
}

func remote(addr string) func(*http.Request) { return func(r *http.Request) { r.RemoteAddr = addr } }

func loginAs(t *testing.T, s *Server, pw string, opts ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), "POST", "http://127.0.0.1/api/login", strings.NewReader(fmt.Sprintf(`{"password":%q}`, pw)))
	req.Header.Set("Content-Type", "application/json")
	for _, o := range opts {
		o(req)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func authServer(t *testing.T, cfg *config.Config, now func() time.Time) *Server {
	st, _, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return New(Options{Config: cfg, Engine: &fakeEngine{healthy: true}, Store: st, Now: now})
}

// S2: behind a trusted proxy each visitor is counted on its own.
func TestLockoutCountsVisitorsBehindTrustedProxy(t *testing.T) {
	cfg := testConfig("password", password)
	cfg.Dashboard.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.2/32")}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s := authServer(t, cfg, func() time.Time { return now })
	attacker := func(r *http.Request) { r.RemoteAddr = "10.0.0.2:5000"; r.Header.Set("X-Forwarded-For", "203.0.113.9") }
	for range maxFailures {
		loginAs(t, s, "wrong password guess", attacker)
	}
	if w := loginAs(t, s, password, attacker); w.Code != http.StatusTooManyRequests {
		t.Fatalf("attacker not locked out: %d", w.Code)
	}
	admin := func(r *http.Request) {
		r.RemoteAddr = "10.0.0.2:5001"
		r.Header.Set("X-Forwarded-For", "198.51.100.7, 203.0.113.250")
	}
	if w := loginAs(t, s, password, admin); w.Code != http.StatusOK {
		t.Errorf("admin behind the same proxy locked out: %d", w.Code)
	}
	// A visitor that is not a trusted proxy cannot pick its own address.
	spoof := func(r *http.Request) { r.RemoteAddr = "192.0.2.1:1"; r.Header.Set("X-Forwarded-For", "203.0.113.9") }
	for range maxFailures {
		loginAs(t, s, "wrong password guess", spoof)
	}
	if w := loginAs(t, s, password, remote("192.0.2.1:2")); w.Code != http.StatusTooManyRequests {
		t.Errorf("spoofed header escaped lockout: %d", w.Code)
	}
}

// S2: filling the table must not forget active lockouts.
func TestLockoutSurvivesFullTable(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := newAuth(config.Dashboard{Auth: "password", Password: password}, func() time.Time { return now })
	for range maxFailures {
		a.recordFailure("198.51.100.1")
	}
	if a.lockedOut("198.51.100.1") == 0 {
		t.Fatal("not locked")
	}
	for i := range maxTrackedIPs + 10 {
		a.recordFailure(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}).String())
	}
	if a.lockedOut("198.51.100.1") == 0 {
		t.Error("lockout forgotten when the table filled")
	}
	if len(a.failures) > maxTrackedIPs {
		t.Errorf("table grew to %d", len(a.failures))
	}
}

// S2: IPv6 visitors are grouped by /64 so one host cannot rotate addresses.
func TestLockoutGroupsIPv6By64(t *testing.T) {
	s := authServer(t, testConfig("password", password), time.Now)
	for i := range maxFailures {
		loginAs(t, s, "wrong password guess", remote(fmt.Sprintf("[2001:db8:1:2::%x]:443", i+1)))
	}
	if w := loginAs(t, s, password, remote("[2001:db8:1:2::ffff]:443")); w.Code != http.StatusTooManyRequests {
		t.Errorf("rotating IPv6 addresses escaped lockout: %d", w.Code)
	}
	if w := loginAs(t, s, password, remote("[2001:db8:1:3::1]:443")); w.Code != http.StatusOK {
		t.Errorf("other /64 locked: %d", w.Code)
	}
}

// S2: a global budget caps guesses spread over many addresses.
func TestGlobalFailureBudget(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := newAuth(config.Dashboard{Auth: "password", Password: password}, func() time.Time { return now })
	for i := range globalMaxFailures {
		a.recordFailure(fmt.Sprintf("192.0.2.%d", i%250))
		a.recordFailure(fmt.Sprintf("198.51.100.%d", i%250))
	}
	if a.lockedOut("203.0.113.1") == 0 {
		t.Error("global budget not applied")
	}
	now = now.Add(failureWindow + lockoutPeriod + time.Second)
	if a.lockedOut("203.0.113.1") != 0 {
		t.Error("global lockout did not end")
	}
}

// S3: the cookie is Secure when the sign-in came over HTTPS.
func TestSecureCookieAuto(t *testing.T) {
	for _, tc := range []struct {
		mode   string
		https  bool
		secure bool
	}{
		{config.CookieAuto, false, false}, {config.CookieAuto, true, true},
		{config.CookieAlways, false, true}, {config.CookieNever, true, false},
	} {
		cfg := testConfig("password", password)
		cfg.Dashboard.SecureCookie = tc.mode
		s := authServer(t, cfg, time.Now)
		w := loginAs(t, s, password, func(r *http.Request) {
			if tc.https {
				r.Header.Set("X-Forwarded-Proto", "https")
			}
		})
		res := w.Result()
		if len(res.Cookies()) != 1 || res.Cookies()[0].Secure != tc.secure {
			t.Errorf("%s https=%v: cookies %v", tc.mode, tc.https, res.Cookies())
		}
	}
}

// S4: a token in the router URL's query is never shown.
func TestSettingsHideEndpointQuery(t *testing.T) {
	cfg := testConfig("password", password)
	cfg.TraefikAPIEndpoint = "http://traefik:8080/api?token=do-not-show"
	h := newHarness(t, cfg, nil)
	h.login()
	_, body := h.do("GET", "/api/state", nil, nil)
	if got := body["settings"].(map[string]any)["routerEndpoint"]; got != "http://traefik:8080/api" {
		t.Errorf("router endpoint %v", got)
	}
}

type failingEngine struct{ fakeEngine }

func (f *failingEngine) Preview(context.Context) (reconcile.Plan, error) {
	return reconcile.Plan{}, errors.New("read routers from http://10.1.2.3:8080/api/secret-path: dial tcp: refused")
}
func (f *failingEngine) SyncNow(context.Context, string) (store.Run, error) {
	return store.Run{}, errors.New("open /data/state.json: permission denied")
}

// S5: provider errors are logged with a reference, not sent to the browser.
func TestProviderErrorsAreNotEchoed(t *testing.T) {
	st, _, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var logged strings.Builder
	s := New(Options{Config: testConfig("none", ""), Engine: &failingEngine{}, Store: st, Log: newTestLogger(&logged)})
	srv := httptest.NewServer(s)
	defer srv.Close()
	h := &harness{t: t, srv: srv, client: srv.Client()}
	_, sess := h.do("GET", "/api/session", nil, nil)
	h.csrf = sess["csrfToken"].(string)
	for _, c := range []struct{ method, path string }{{"GET", "/api/plan"}, {"POST", "/api/sync"}} {
		var body any
		if c.method == "POST" {
			body = map[string]any{}
		}
		resp, out := h.do(c.method, c.path, body, nil)
		msg, _ := out["error"].(string)
		if resp.StatusCode != http.StatusBadGateway || strings.Contains(msg, "10.1.2.3") || strings.Contains(msg, "/data") || !strings.Contains(msg, "reference") {
			t.Errorf("%s %s: %d %q", c.method, c.path, resp.StatusCode, msg)
		}
		ref := msg[strings.Index(msg, "reference ")+len("reference ") : len(msg)-1]
		if !strings.Contains(logged.String(), ref) {
			t.Errorf("reference %q not in log %q", ref, logged.String())
		}
	}
	if !strings.Contains(logged.String(), "10.1.2.3") || !strings.Contains(logged.String(), "permission denied") {
		t.Errorf("detail not logged: %q", logged.String())
	}
}

func newTestLogger(w *strings.Builder) *slog.Logger {
	return slog.New(slog.NewTextHandler(&lockedWriter{w: w}, nil))
}

type lockedWriter struct {
	mu sync.Mutex
	w  *strings.Builder
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
