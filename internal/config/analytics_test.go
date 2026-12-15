package config

import (
	"strings"
	"testing"
)

func TestAnalyticsTokenFileAndIsolation(t *testing.T) {
	env := base()
	env["CLOUDFLARE_API_TOKEN"] = "fixture-tunnel-write-credential"
	env["DASHBOARD_PASSWORD"] = "synthetic-dashboard-password"
	env["CLOUDFLARE_ANALYTICS_TOKEN"] = "unused-token"
	env["CLOUDFLARE_ANALYTICS_TOKEN_FILE"] = "/read-token"
	cfg, err := load(t, env, map[string]string{"/read-token": "fixture-analytics-credential\n"})
	if err != nil || cfg.AnalyticsToken != "fixture-analytics-credential" {
		t.Fatalf("could not read independent analytics token: %v", err)
	}
	for _, bad := range []string{env["CLOUDFLARE_API_TOKEN"], "contains\na-newline", strings.Repeat("a", 4097)} {
		_, err := load(t, env, map[string]string{"/read-token": bad})
		if err == nil || !strings.Contains(err.Error(), "separate") || strings.Contains(err.Error(), bad) {
			t.Fatal("bad Analytics token was not rejected without disclosure")
		}
	}
	delete(env, "CLOUDFLARE_ANALYTICS_TOKEN_FILE")
	env["DASHBOARD_AUTH"] = AuthNone
	if _, err := load(t, env, nil); err == nil {
		t.Fatal("analytics was accepted without dashboard session authentication")
	}
}
