package fakes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

func TestTraefikControl(t *testing.T) {
	tr := NewTraefik(DemoRouters()...)
	srv := httptest.NewServer(tr)
	defer srv.Close()

	post := func(path, body string) int {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	count := func() int {
		resp, err := http.Get(srv.URL + "/_fake/routers")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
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
	if resp, _ := http.Get(srv.URL + "/api/http/routers"); resp.StatusCode != 503 {
		t.Fatalf("want 503, got %d", resp.StatusCode)
	}
	if post("/_fake/reset", "") != 204 || count() != demo {
		t.Fatal("reset did not restore the demo routers")
	}
	if resp, _ := http.Get(srv.URL + "/api/http/routers?per_page=100"); resp.StatusCode != 200 {
		t.Fatalf("reset kept the failure: %d", resp.StatusCode)
	}
	if post("/_fake/routers", "nope") != 400 {
		t.Fatal("bad body accepted")
	}
}
