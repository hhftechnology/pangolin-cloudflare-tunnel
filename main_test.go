package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/fakes"
)

func listenerAddr(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://127.0.0.1")
}

func TestHealth(t *testing.T) {
	ok := listenerAddr(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
		}
	}))
	bad := listenerAddr(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, addr string
		want       int
	}{
		{"healthy", ok, 0},
		{"unhealthy", bad, 1},
		{"nothing listening", closed, 1},
		{"bad address", "no-port", 1},
	} {
		if got := health(tc.addr); got != tc.want {
			t.Errorf("%s: health(%q) = %d, want %d", tc.name, tc.addr, got, tc.want)
		}
	}
}

// syncBuffer lets the test read logs while run writes them.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestRun starts the whole service against the fake APIs, waits for the
// first sync and checks that it stops cleanly and keeps the token out of logs.
func TestRun(t *testing.T) {
	const token = "test-token-must-not-be-logged"
	cf := fakes.NewCloudflare(token, "acct", "tunnel", "zone-example-com", "zone-example-org")
	cfSrv := httptest.NewServer(cf)
	defer cfSrv.Close()
	tr := fakes.NewTraefik(fakes.DemoRouters()...)
	trSrv := httptest.NewServer(tr)
	defer trSrv.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	for k, v := range map[string]string{
		"CLOUDFLARE_API_TOKEN":     token,
		"CLOUDFLARE_ACCOUNT_ID":    "acct",
		"CLOUDFLARE_TUNNEL_ID":     "tunnel",
		"CLOUDFLARE_API_BASE_URL":  cfSrv.URL,
		"CLOUDFLARE_ZONE_IDS":      "zone-example-com,zone-example-org",
		"DOMAIN_NAMES":             "example.com,example.org",
		"TRAEFIK_API_ENDPOINT":     trSrv.URL,
		"TRAEFIK_SERVICE_ENDPOINT": "https://traefik:443",
		"TRAEFIK_ENTRYPOINTS":      "websecure",
		"SKIP_TLS_ROUTES":          "false",
		"POLL_INTERVAL":            "1s",
		"DATA_DIR":                 t.TempDir(),
		"DASHBOARD_ADDR":           addr,
		"DASHBOARD_PASSWORD":       "a-long-test-password",
		"DASHBOARD_UPDATE_CHECK":   "false",
	} {
		t.Setenv(k, v)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	logs := &syncBuffer{}
	done := make(chan error, 1)
	go func() { done <- run(ctx, logs) }()

	wait, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for health(addr) != 0 || len(cf.Ingress()) < 2 {
		select {
		case <-wait.Done():
			t.Fatalf("service did not become healthy and publish routes: %v; logs:\n%s", wait.Err(), logs.String())
		case <-ticker.C:
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not stop after cancel")
	}
	if strings.Contains(logs.String(), token) {
		t.Fatal("logs contain the API token")
	}
}

func TestRunRejectsBadConfig(t *testing.T) {
	t.Setenv("CLOUDFLARE_API_TOKEN", "")
	t.Setenv("CLOUDFLARE_API_TOKEN_FILE", "")
	if err := run(context.Background(), &bytes.Buffer{}); err == nil {
		t.Fatal("run accepted a configuration without a token")
	}
}
