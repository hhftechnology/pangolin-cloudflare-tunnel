package config

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func TestDashboardHostsAndTrustedProxies(t *testing.T) {
	env := base()
	env["DASHBOARD_PASSWORD"] = "long enough password"
	env["DASHBOARD_HOSTS"] = "Dash.Example.com., tunnel.lan"
	env["DASHBOARD_TRUSTED_PROXIES"] = "10.0.0.0/8, 192.168.1.5, ::1"
	cfg := mustLoad(t, env)
	if !slices.Equal(cfg.Dashboard.Hosts, []string{"dash.example.com", "tunnel.lan"}) {
		t.Errorf("hosts %v", cfg.Dashboard.Hosts)
	}
	want := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("192.168.1.5/32"), netip.MustParsePrefix("::1/128")}
	if !slices.Equal(cfg.Dashboard.TrustedProxies, want) {
		t.Errorf("proxies %v", cfg.Dashboard.TrustedProxies)
	}
	for key, bad := range map[string]string{"DASHBOARD_HOSTS": "dash.example.com:8080", "DASHBOARD_TRUSTED_PROXIES": "not-an-ip"} {
		e := base()
		e["DASHBOARD_PASSWORD"] = "long enough password"
		e[key] = bad
		if _, err := load(t, e, nil); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s=%q: %v", key, bad, err)
		}
	}
}

func TestSecureCookieModes(t *testing.T) {
	for raw, want := range map[string]string{"": CookieAuto, "auto": CookieAuto, "true": CookieAlways, "1": CookieAlways, "false": CookieNever} {
		env := base()
		if raw != "" {
			env["DASHBOARD_SECURE_COOKIE"] = raw
		}
		if got := mustLoad(t, env).Dashboard.SecureCookie; got != want {
			t.Errorf("%q: got %q want %q", raw, got, want)
		}
	}
	env := base()
	env["DASHBOARD_SECURE_COOKIE"] = "sometimes"
	if _, err := load(t, env, nil); err == nil {
		t.Error("invalid DASHBOARD_SECURE_COOKIE accepted")
	}
}

func TestAuthNoneOnAllInterfacesWarns(t *testing.T) {
	env := base()
	env["DASHBOARD_AUTH"] = "none"
	cfg := mustLoad(t, env)
	if !slices.ContainsFunc(cfg.Warnings, func(w string) bool { return strings.Contains(w, "DASHBOARD_AUTH=none") }) {
		t.Errorf("no warning for open dashboard on all interfaces: %v", cfg.Warnings)
	}
	env["DASHBOARD_ADDR"] = "127.0.0.1:8080"
	if cfg := mustLoad(t, env); slices.ContainsFunc(cfg.Warnings, func(w string) bool { return strings.Contains(w, "DASHBOARD_AUTH=none") }) {
		t.Errorf("loopback open dashboard warned: %v", cfg.Warnings)
	}
}

func TestCloudflareAPIBaseHTTPOnlyOnLoopback(t *testing.T) {
	for raw, ok := range map[string]bool{
		"http://127.0.0.1:18181/client/v4": true, "http://localhost:9/x": true, "http://[::1]:9/x": true,
		"https://cf.example.com/client/v4": true, "http://cf.example.com/client/v4": false, "http://10.0.0.5/v4": false,
	} {
		env := base()
		env["CLOUDFLARE_API_BASE_URL"] = raw
		_, err := load(t, env, nil)
		if (err == nil) != ok {
			t.Errorf("%s: err=%v want ok=%v", raw, err, ok)
		}
	}
	env := base()
	env["CLOUDFLARE_API_BASE_URL"] = "http://fakes:18081"
	env["CLOUDFLARE_API_ALLOW_HTTP"] = "true"
	mustLoad(t, env)
}

func TestRedactedEndpoint(t *testing.T) {
	for in, want := range map[string]string{
		"http://traefik:8080/api":                   "http://traefik:8080/api",
		"https://pangolin/api/v1?token=abc#x":       "https://pangolin/api/v1",
		"http://traefik:8080/api?apikey=s3cr3t&x=1": "http://traefik:8080/api",
		"": "",
	} {
		if got := RedactedEndpoint(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}
