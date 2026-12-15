package config

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestProfilesOnlyBootstrapAndInvalidKey(t *testing.T) {
	env := base()
	for _, s := range []string{"CLOUDFLARE_API_TOKEN", "CLOUDFLARE_ACCOUNT_ID", "CLOUDFLARE_TUNNEL_ID", "CLOUDFLARE_ZONE_ID", "DOMAIN_NAME"} {
		delete(env, s)
	}
	env["DASHBOARD_PASSWORD"] = "local-fixture-password"
	env["TUNNEL_PROFILES_KEY_FILE"] = "/run/test-key"
	files := map[string]string{"/run/test-key": base64.StdEncoding.EncodeToString(make([]byte, 32))}
	cfg, err := load(t, env, files)
	if err != nil || cfg.HasLegacyTunnel() || len(cfg.TunnelProfilesKey) != 32 {
		t.Fatalf("profile-only boot failed: %v", err)
	}
	env["CLOUDFLARE_TUNNEL_ID"] = "partial-legacy"
	if _, err := load(t, env, files); err == nil || !strings.Contains(err.Error(), "CLOUDFLARE_API_TOKEN") {
		t.Fatalf("partial legacy configuration was not rejected: %v", err)
	}
	delete(env, "CLOUDFLARE_TUNNEL_ID")
	delete(env, "DASHBOARD_PASSWORD")
	if _, err := load(t, env, files); err == nil || !strings.Contains(err.Error(), "password-protected") {
		t.Fatalf("unprotected profile store was not rejected: %v", err)
	}
	env["DASHBOARD_PASSWORD"] = "local-fixture-password"
	files["/run/test-key"] = "fixture-secret-do-not-report"
	if _, err := load(t, env, files); err == nil || strings.Contains(err.Error(), files["/run/test-key"]) {
		t.Fatalf("invalid key should fail without exposing contents: %v", err)
	}
}
