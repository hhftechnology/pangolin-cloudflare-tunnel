package fakes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

func TestTraefikControl(t *testing.T) {
	tr := NewTraefik(DemoRouters()...)
	srv := httptest.NewServer(tr)
	defer srv.Close()

	client := &http.Client{Timeout: 5 * time.Second}
	post := func(path, body string) int {
		resp, err := client.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	count := func() int {
		resp, err := client.Get(srv.URL + "/_fake/routers")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("reading fake routers: %s", resp.Status)
		}
		var routers []traefik.Router
		if err := json.NewDecoder(resp.Body).Decode(&routers); err != nil {
			t.Fatal(err)
		}
		return len(routers)
	}
	demo := len(DemoRouters())
	if n := count(); n != demo {
		t.Fatalf("start with %d routers, want %d", n, demo)
	}
	if post("/_fake/routers", `[{"name":"x@http","rule":"Host(`+"`x.example.com`"+`)"}]`) != 204 || count() != 1 {
		t.Fatal("replacing routers failed")
	}
	if post("/_fake/status", `{"status":503}`) != 204 {
		t.Fatal("status")
	}
	status := func(path string) int {
		resp, err := client.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	if got := status("/api/http/routers"); got != 503 {
		t.Fatalf("want 503, got %d", got)
	}
	if post("/_fake/reset", "") != 204 || count() != demo {
		t.Fatal("reset did not restore the demo routers")
	}
	if got := status("/api/http/routers?per_page=100"); got != 200 {
		t.Fatalf("reset kept the failure: %d", got)
	}
	if post("/_fake/routers", "nope") != 400 {
		t.Fatal("bad body accepted")
	}
}
