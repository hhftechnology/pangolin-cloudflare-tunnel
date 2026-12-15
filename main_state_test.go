package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

func TestStartupDoesNotContactProviderWhenStateIsInvalid(t *testing.T) {
	for _, tc := range []struct{ name, data, reason string }{
		{"corrupt file", `{"version":1,"paused":`, "invalid JSON"},
		{"future version", `{"version":99,"paused":true}`, "unsupported version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				http.Error(w, "fixture only", http.StatusServiceUnavailable)
			}))
			t.Cleanup(srv.Close)
			dir := t.TempDir()
			path := filepath.Join(dir, store.FileName)
			if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}
			for k, v := range map[string]string{
				"CLOUDFLARE_API_TOKEN": "synthetic-token", "CLOUDFLARE_ACCOUNT_ID": "acct",
				"CLOUDFLARE_TUNNEL_ID": "tunnel", "CLOUDFLARE_API_BASE_URL": srv.URL,
				"CLOUDFLARE_ZONE_IDS": "zone", "DOMAIN_NAMES": "example.com",
				"TRAEFIK_API_ENDPOINT": srv.URL, "TRAEFIK_SERVICE_ENDPOINT": "http://app:8080",
				"TRAEFIK_ENTRYPOINTS": "websecure", "DATA_DIR": dir,
			} {
				t.Setenv(k, v)
			}
			for range 2 {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				err := run(ctx, io.Discard)
				cancel()
				if err == nil || !strings.Contains(err.Error(), tc.reason) {
					t.Fatalf("startup did not stop on invalid state: %v", err)
				}
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("startup performed %d requests with invalid state", got)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != tc.data {
				t.Fatalf("state changed: %q, %v", data, err)
			}
		})
	}
}

func TestStartupDoesNotContactProviderWhenSafetyOptionIsInvalid(t *testing.T) {
	for _, key := range []string{"DRY_RUN", "DNS_OVERWRITE", "ENABLE_DNS_CLEANUP"} {
		t.Run(key, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				http.Error(w, "synthetic fixture", http.StatusServiceUnavailable)
			}))
			t.Cleanup(srv.Close)
			for k, v := range map[string]string{
				"CLOUDFLARE_API_TOKEN": "synthetic-token", "CLOUDFLARE_ACCOUNT_ID": "acct",
				"CLOUDFLARE_TUNNEL_ID": "tunnel", "CLOUDFLARE_API_BASE_URL": srv.URL,
				"CLOUDFLARE_ZONE_IDS": "zone", "DOMAIN_NAMES": "example.com",
				"TRAEFIK_API_ENDPOINT": srv.URL, "TRAEFIK_SERVICE_ENDPOINT": "http://app:8080",
				"TRAEFIK_ENTRYPOINTS": "websecure", "DATA_DIR": t.TempDir(),
				"DASHBOARD_ADDR": "127.0.0.1:0",
				key:              "yes",
			} {
				t.Setenv(k, v)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if err := run(ctx, io.Discard); err == nil || !strings.Contains(err.Error(), key+" must be a boolean") {
				t.Fatalf("startup did not reject %s: %v", key, err)
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("startup performed %d requests with invalid %s", got, key)
			}
		})
	}
}
