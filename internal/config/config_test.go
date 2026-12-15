package config

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func base() map[string]string {
	return map[string]string{
		"CLOUDFLARE_API_TOKEN":     "token",
		"CLOUDFLARE_ACCOUNT_ID":    "acc123",
		"CLOUDFLARE_TUNNEL_ID":     "6ff42ae2-765d-4adf-8112-31c55c1551ef",
		"CLOUDFLARE_ZONE_ID":       "zone1",
		"DOMAIN_NAME":              "Example.com.",
		"TRAEFIK_API_ENDPOINT":     "http://traefik:8080/",
		"TRAEFIK_SERVICE_ENDPOINT": "https://traefik:443",
		"TRAEFIK_ENTRYPOINTS":      "web, websecure",
	}
}

func load(t *testing.T, env map[string]string, files map[string]string) (*Config, error) {
	t.Helper()
	return LoadFrom(Source{
		Lookup: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		ReadFile: func(p string) ([]byte, error) {
			if v, ok := files[p]; ok {
				return []byte(v), nil
			}
			return nil, errors.New("missing")
		},
	})
}

func mustLoad(t *testing.T, env map[string]string) *Config {
	t.Helper()
	cfg, err := load(t, env, nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg
}

func TestDefaults(t *testing.T) {
	cfg := mustLoad(t, base())
	if !cfg.SkipTLSRoutes || !cfg.EnableDNSCleanup || !cfg.OriginNoTLSVerify || !cfg.DNSOverwrite {
		t.Fatalf("unexpected boolean defaults: %+v", cfg)
	}
	if cfg.PollInterval != 10*time.Second || cfg.ResyncInterval != 5*time.Minute {
		t.Fatalf("intervals: %v %v", cfg.PollInterval, cfg.ResyncInterval)
	}
	if cfg.TraefikAPIEndpoint != "http://traefik:8080" {
		t.Fatalf("trailing slash kept: %q", cfg.TraefikAPIEndpoint)
	}
	if got := strings.Join(cfg.TraefikEntrypoints, "|"); got != "web|websecure" {
		t.Fatalf("entrypoints: %q", got)
	}
	if len(cfg.Zones) != 1 || cfg.Zones[0].Domain != "example.com" {
		t.Fatalf("zones: %+v", cfg.Zones)
	}
	if cfg.Dashboard.Enabled() {
		t.Fatal("dashboard must stay off without a password")
	}
	if cfg.CloudflareAPIBase != DefaultCloudflareAPI || cfg.DataDir != "/data" || cfg.LogLevel != slog.LevelInfo {
		t.Fatalf("defaults: %+v", cfg)
	}
	if cfg.TunnelTarget() != "6ff42ae2-765d-4adf-8112-31c55c1551ef.cfargotunnel.com" {
		t.Fatal(cfg.TunnelTarget())
	}
}

func TestLegacySingleEntrypoint(t *testing.T) {
	env := base()
	delete(env, "TRAEFIK_ENTRYPOINTS")
	env["TRAEFIK_ENTRYPOINT"] = "web"
	cfg := mustLoad(t, env)
	if len(cfg.TraefikEntrypoints) != 1 || cfg.TraefikEntrypoints[0] != "web" {
		t.Fatalf("got %v", cfg.TraefikEntrypoints)
	}
}

func TestMultiZone(t *testing.T) {
	env := base()
	env["CLOUDFLARE_ZONE_IDS"] = "z1, z2,z3"
	env["DOMAIN_NAMES"] = "example.com,sub.example.com, other.org"
	cfg := mustLoad(t, env)
	cases := map[string]string{
		"example.com":         "z1",
		"app.example.com":     "z1",
		"a.sub.example.com":   "z2", // longest suffix wins
		"sub.example.com":     "z2",
		"WWW.Other.Org.":      "z3",
		"notexample.com":      "",
		"example.com.evil.io": "",
	}
	for host, want := range cases {
		z, ok := cfg.ZoneFor(host)
		if want == "" {
			if ok {
				t.Errorf("%s: unexpected zone %v", host, z)
			}
			continue
		}
		if !ok || z.ID != want {
			t.Errorf("%s: got %v %v want %s", host, z, ok, want)
		}
	}
}

func TestSingleZoneWithoutDomainMatchesEverything(t *testing.T) {
	env := base()
	delete(env, "DOMAIN_NAME")
	cfg := mustLoad(t, env)
	if z, ok := cfg.ZoneFor("anything.example.net"); !ok || z.ID != "zone1" {
		t.Fatalf("got %v %v", z, ok)
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		name string
		edit func(map[string]string)
		want string
	}{
		{"missing token", func(e map[string]string) { delete(e, "CLOUDFLARE_API_TOKEN") }, "CLOUDFLARE_API_TOKEN"},
		{"missing zone", func(e map[string]string) { delete(e, "CLOUDFLARE_ZONE_ID") }, "CLOUDFLARE_ZONE_ID"},
		{"zone mismatch", func(e map[string]string) {
			e["CLOUDFLARE_ZONE_IDS"] = "a,b"
			e["DOMAIN_NAMES"] = "a.com"
		}, "same number"},
		{"bad pattern", func(e map[string]string) { e["IGNORE_PATTERNS"] = "^ok$,(" }, "IGNORE_PATTERNS"},
		{"bad account", func(e map[string]string) { e["CLOUDFLARE_ACCOUNT_ID"] = "../x" }, "ACCOUNT_ID"},
		{"bad tunnel", func(e map[string]string) { e["CLOUDFLARE_TUNNEL_ID"] = "a b" }, "TUNNEL_ID"},
		{"bad zone", func(e map[string]string) { e["CLOUDFLARE_ZONE_ID"] = "z/1" }, "zone ID"},
		{"bad traefik url", func(e map[string]string) { e["TRAEFIK_API_ENDPOINT"] = "traefik:8080" }, "TRAEFIK_API_ENDPOINT"},
		{"credentials in url", func(e map[string]string) { e["TRAEFIK_API_ENDPOINT"] = "http://u:p@traefik" }, "credentials"},
		{"bad auth", func(e map[string]string) { e["DASHBOARD_AUTH"] = "basic" }, "DASHBOARD_AUTH"},
		{"short password", func(e map[string]string) { e["DASHBOARD_PASSWORD"] = "short" }, "12 characters"},
		{"bad addr", func(e map[string]string) { e["DASHBOARD_ADDR"] = "8080" }, "DASHBOARD_ADDR"},
		{"missing secret file", func(e map[string]string) { e["CLOUDFLARE_API_TOKEN_FILE"] = "/nope" }, "_FILE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := base()
			tc.edit(env)
			_, err := load(t, env, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestMultiZoneNeedsDomains(t *testing.T) {
	cfg := &Config{Zones: []Zone{{ID: "a"}, {ID: "b"}}}
	cfg.CloudflareToken, cfg.CloudflareAccountID, cfg.CloudflareTunnelID = "t", "a", "t"
	cfg.TraefikAPIEndpoint, cfg.TraefikServiceEndpoint = "http://t", "http://t"
	cfg.CloudflareAPIBase = DefaultCloudflareAPI
	cfg.TraefikEntrypoints = []string{"web"}
	cfg.Dashboard = Dashboard{Addr: ":8080", Auth: AuthPassword}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "domain name") {
		t.Fatalf("got %v", err)
	}
}

func TestWarningsFallBackToDefaults(t *testing.T) {
	env := base()
	env["POLL_INTERVAL"] = "soon"
	env["RESYNC_INTERVAL"] = "-1s"
	env["LOG_LEVEL"] = "loud"
	env["LOG_FORMAT"] = "xml"
	cfg := mustLoad(t, env)
	if !cfg.SkipTLSRoutes || cfg.PollInterval != 10*time.Second || cfg.ResyncInterval != 5*time.Minute {
		t.Fatalf("defaults not applied: %+v", cfg)
	}
	if cfg.LogFormat != "text" || len(cfg.Warnings) != 4 {
		t.Fatalf("warnings: %v", cfg.Warnings)
	}
	for _, w := range cfg.Warnings {
		if strings.Contains(w, "token") {
			t.Fatalf("warning leaks a secret: %s", w)
		}
	}
}

func TestExplicitInvalidBooleansFailClosed(t *testing.T) {
	for _, key := range []string{
		"DRY_RUN", "DNS_OVERWRITE", "ENABLE_DNS_CLEANUP", "ORIGIN_NO_TLS_VERIFY",
		"DASHBOARD_SECURE_COOKIE", "SKIP_TLS_ROUTES",
	} {
		t.Run(key, func(t *testing.T) {
			env := base()
			env[key] = "invalid-setting-synthetic-marker"
			cfg, err := load(t, env, nil)
			if cfg != nil || err == nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), env[key]) {
				t.Fatalf("invalid flag must fail without echoing its value, got %v, %v", cfg != nil, err)
			}
		})
	}
}

func TestPollIntervalMinimumAndResyncFloor(t *testing.T) {
	env := base()
	env["POLL_INTERVAL"] = "100ms"
	env["RESYNC_INTERVAL"] = "0"
	cfg := mustLoad(t, env)
	if cfg.PollInterval != time.Second || cfg.ResyncInterval != 0 {
		t.Fatalf("got %v %v", cfg.PollInterval, cfg.ResyncInterval)
	}
	env["POLL_INTERVAL"] = "1m"
	env["RESYNC_INTERVAL"] = "30s"
	cfg = mustLoad(t, env)
	if cfg.ResyncInterval != time.Minute {
		t.Fatalf("resync below poll: %v", cfg.ResyncInterval)
	}
}

func TestSecretsFromFiles(t *testing.T) {
	env := base()
	delete(env, "CLOUDFLARE_API_TOKEN")
	env["CLOUDFLARE_API_TOKEN_FILE"] = "/run/secrets/cf"
	env["DASHBOARD_PASSWORD_FILE"] = "/run/secrets/dash"
	env["DASHBOARD_PASSWORD"] = "ignored-because-file-wins"
	cfg, err := load(t, env, map[string]string{
		"/run/secrets/cf":   "from-file\n",
		"/run/secrets/dash": "correct horse battery\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CloudflareToken != "from-file" || cfg.Dashboard.Password != "correct horse battery" {
		t.Fatalf("got %q %q", cfg.CloudflareToken, cfg.Dashboard.Password)
	}
	if !cfg.Dashboard.Enabled() {
		t.Fatal("dashboard should be enabled with a password")
	}
}

func TestAuthNoneEnablesDashboard(t *testing.T) {
	env := base()
	env["DASHBOARD_AUTH"] = "NONE"
	if !mustLoad(t, env).Dashboard.Enabled() {
		t.Fatal("auth none should enable the dashboard")
	}
}

func TestIgnoredBy(t *testing.T) {
	env := base()
	env["IGNORE_PATTERNS"] = `^jellyfin\.,  ,^media\.`
	cfg := mustLoad(t, env)
	if len(cfg.IgnorePatterns) != 2 {
		t.Fatalf("patterns: %v", cfg.IgnorePatterns)
	}
	if cfg.IgnoredBy("jellyfin.example.com") != `^jellyfin\.` || cfg.IgnoredBy("app.example.com") != "" {
		t.Fatal("pattern match")
	}
}

func TestValidHostname(t *testing.T) {
	for host, want := range map[string]bool{
		"app.example.com":                true,
		"a-b.c_d.example.com":            true,
		"localhost":                      false,
		"-bad.example.com":               false,
		"bad-.example.com":               false,
		"*.example.com":                  false,
		"":                               false,
		"a..example.com":                 false,
		strings.Repeat("a", 64) + ".com": false,
	} {
		if got := ValidHostname(host); got != want {
			t.Errorf("%q: got %v", host, got)
		}
	}
	for host, want := range map[string]bool{
		"app.example.com":    true,
		"*.example.com":      true,
		"*.apps.example.com": true,
		"*.com":              false,
		"a.*.example.com":    false,
		"**.example.com":     false,
	} {
		if got := ValidPublicName(host); got != want {
			t.Errorf("public %q: got %v", host, got)
		}
	}
}

func TestPangolinSource(t *testing.T) {
	env := base()
	delete(env, "TRAEFIK_API_ENDPOINT")
	if _, err := load(t, env, nil); err == nil || !strings.Contains(err.Error(), "PANGOLIN_API_ENDPOINT") {
		t.Fatalf("got %v", err)
	}
	env["PANGOLIN_API_ENDPOINT"] = "http://pangolin:3001/api/v1/"
	env["PANGOLIN_API_TOKEN"] = "tok"
	cfg := mustLoad(t, env)
	if cfg.RouterSource() != "pangolin" || cfg.PangolinAPIEndpoint != "http://pangolin:3001/api/v1" || cfg.PangolinAPIToken != "tok" {
		t.Fatalf("got %+v", cfg)
	}
	env["PANGOLIN_API_ENDPOINT"] = "pangolin:3001"
	if _, err := load(t, env, nil); err == nil {
		t.Fatal("bad pangolin URL accepted")
	}
	if mustLoad(t, base()).RouterSource() != "traefik" {
		t.Fatal("default source")
	}
}
