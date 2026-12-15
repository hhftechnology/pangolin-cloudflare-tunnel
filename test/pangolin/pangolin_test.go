//go:build pangolin

// Package pangolin tests the service against a real Pangolin 1.28.3 stack:
// the one in compose.yml in this directory. It creates resources through
// Pangolin's own API, then checks what Traefik and Pangolin report and what
// the service wrote to each fake Cloudflare.
//
// Start from a fresh stack (docker compose down -v), because the test makes
// the first admin and an organization.
package pangolin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

const (
	tunnelTarget = "6ff42ae2-765d-4adf-8112-31c55c1551ef.cfargotunnel.com"
	setupToken   = "pcttestsetuptoken000000000000001"
	configToken  = "test-stack-placeholder-config-token"
	adminEmail   = "admin@example.com"
	// Placeholder that meets Pangolin's password rules; the stack is disposable.
	adminPassword = "Test-stack-0nly!"
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

var (
	pangolinAPI      = env("PCT_PANGOLIN_API", "http://127.0.0.1:13000/api/v1")
	pangolinInternal = env("PCT_PANGOLIN_INTERNAL_API", "http://127.0.0.1:13001/api/v1")
	traefikAPI       = env("PCT_TRAEFIK_API", "http://127.0.0.1:18380")
	cfTraefik        = env("PCT_CF_TRAEFIK", "http://127.0.0.1:18181")
	cfPangolin       = env("PCT_CF_PANGOLIN", "http://127.0.0.1:18281")
)

// httpClient gives every request in this test a deadline, so a hung
// container fails the run quickly instead of holding it until the job ends.
var httpClient = &http.Client{Timeout: 20 * time.Second}

// api is a small client for Pangolin's external API. It keeps the session
// cookie itself, because Pangolin marks it Secure and the stack is plain HTTP.
type api struct {
	t      *testing.T
	cookie string
}

type envelope struct {
	Data    json.RawMessage `json:"data"`
	Success bool            `json:"success"`
	Message string          `json:"message"`
	Status  int             `json:"status"`
}

func (a *api) call(ctx context.Context, method, path string, body any) (int, envelope) {
	a.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, pangolinAPI+path, rd)
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", "x-csrf-protection")
	if a.cookie != "" {
		req.Header.Set("Cookie", a.cookie)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, envelope{Message: err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	var cookies []string
	for _, c := range resp.Cookies() {
		if c.Value != "" {
			cookies = append(cookies, c.Name+"="+c.Value)
		}
	}
	if len(cookies) > 0 {
		a.cookie = strings.Join(cookies, "; ")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		a.t.Fatalf("%s %s: reading the answer: %v", method, path, err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		if resp.StatusCode < 300 {
			a.t.Fatalf("%s %s: %d with a body that is not JSON: %.200s", method, path, resp.StatusCode, raw)
		}
		env = envelope{}
	}
	if env.Message == "" && resp.StatusCode >= 400 {
		env.Message = string(raw)
	}
	return resp.StatusCode, env
}

// must calls the API and fails the test unless it succeeds, decoding data
// into out when out is not nil.
func (a *api) must(method, path string, body, out any) {
	a.t.Helper()
	code, env := a.call(a.t.Context(), method, path, body)
	if code < 200 || code >= 300 {
		a.t.Fatalf("%s %s: %d %s", method, path, code, env.Message)
	}
	if out != nil {
		if err := json.Unmarshal(env.Data, out); err != nil {
			a.t.Fatalf("%s %s: decoding %s: %v", method, path, env.Data, err)
		}
	}
}

func eventually(t *testing.T, what string, timeout time.Duration, check func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		err := check(ctx)
		if err == nil && ctx.Err() == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %v (last check: %v)", what, ctx.Err(), err)
		case <-ticker.C:
		}
	}
}

type ingressRule struct {
	Hostname      string         `json:"hostname"`
	Service       string         `json:"service"`
	OriginRequest map[string]any `json:"originRequest"`
}

type cfState struct {
	Config struct {
		Ingress []ingressRule `json:"ingress"`
	} `json:"config"`
	Records map[string][]struct {
		Type    string `json:"type"`
		Name    string `json:"name"`
		Content string `json:"content"`
	} `json:"records"`
}

func cloudflare(ctx context.Context, base string) (cfState, error) {
	var st cfState
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/_fake/state", nil)
	if err != nil {
		return st, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return st, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return st, fmt.Errorf("fake Cloudflare state: %s", resp.Status)
	}
	return st, json.NewDecoder(resp.Body).Decode(&st)
}

func (s cfState) rule(host string) *ingressRule {
	for i := range s.Config.Ingress {
		if s.Config.Ingress[i].Hostname == host {
			return &s.Config.Ingress[i]
		}
	}
	return nil
}

func (s cfState) cname(host string) bool {
	for _, list := range s.Records {
		for _, r := range list {
			if r.Name == host && r.Type == "CNAME" && r.Content == tunnelTarget {
				return true
			}
		}
	}
	return false
}

// hostsOf parses every enabled router's rule and returns the hostnames,
// keyed by router name.
func hostsOf(t *testing.T, routers []traefik.Router) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, r := range routers {
		h, err := traefik.ParseRule(r.Rule)
		if err != nil {
			t.Errorf("router %s: rule %q does not parse: %v", r.Name, r.Rule, err)
			continue
		}
		out[r.Name] = h.Hosts
	}
	return out
}

func saveArtifact(t *testing.T, name string, v any) {
	dir := os.Getenv("PCT_ARTIFACTS")
	if dir == "" {
		return
	}
	b, err := json.MarshalIndent(v, "", " ")
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, name), append(b, '\n'), 0o644)
	}
	if err != nil {
		t.Logf("saving %s: %v", name, err)
	}
}

type seeded struct {
	grafana  string // router name without provider, as Pangolin names it
	apps     string // empty when this Pangolin build refuses wildcard resources
	wildcard bool
}

// seed makes the first admin, an organization, a local site and three
// resources: an HTTP one, a wildcard one and a raw TCP one.
func seed(t *testing.T) seeded {
	a := &api{t: t}
	eventually(t, "Pangolin's API never came up", 3*time.Minute, func(ctx context.Context) error {
		code, env := a.call(ctx, http.MethodGet, "/auth/initial-setup-complete", nil)
		if code != http.StatusOK {
			return fmt.Errorf("%d %s", code, env.Message)
		}
		return nil
	})

	code, env := a.call(t.Context(), http.MethodPut, "/auth/set-server-admin", map[string]string{
		"email": adminEmail, "password": adminPassword, "setupToken": setupToken,
	})
	if code < 200 || code >= 300 && !strings.Contains(env.Message, "already exists") {
		t.Fatalf("creating the admin: %d %s", code, env.Message)
	}
	a.must(http.MethodPost, "/auth/login", map[string]string{"email": adminEmail, "password": adminPassword}, nil)
	if a.cookie == "" {
		t.Fatal("logging in set no session cookie")
	}

	var defaults struct {
		Subnet        string `json:"subnet"`
		UtilitySubnet string `json:"utilitySubnet"`
	}
	a.must(http.MethodGet, "/pick-org-defaults", nil, &defaults)
	code, env = a.call(t.Context(), http.MethodPut, "/org", map[string]string{
		"orgId": "pct-test", "name": "Tunnel test", "subnet": defaults.Subnet, "utilitySubnet": defaults.UtilitySubnet,
	})
	if code < 200 || code >= 300 {
		t.Fatalf("creating the organization: %d %s (start from a fresh stack: docker compose down -v)", code, env.Message)
	}

	var site struct {
		SiteID int `json:"siteId"`
	}
	a.must(http.MethodPut, "/org/pct-test/site", map[string]string{"name": "Home", "type": "local"}, &site)

	type resource struct {
		ResourceID int `json:"resourceId"`
	}
	target := func(id, port int, mode string) {
		body := map[string]any{"siteId": site.SiteID, "ip": "10.20.30.40", "port": port, "enabled": true}
		if mode == "http" {
			body["method"] = "http"
		}
		a.must(http.MethodPut, fmt.Sprintf("/resource/%d/target", id), body, nil)
	}

	var grafana resource
	a.must(http.MethodPut, "/org/pct-test/resource", map[string]any{
		"name": "Grafana", "subdomain": "grafana", "domainId": "domain1", "mode": "http",
	}, &grafana)
	target(grafana.ResourceID, 3000, "http")

	out := seeded{grafana: fmt.Sprintf("%d-Grafana-router", grafana.ResourceID)}
	var apps resource
	code, env = a.call(t.Context(), http.MethodPut, "/org/pct-test/resource", map[string]any{
		"name": "Apps", "subdomain": "*.apps", "domainId": "domain1", "mode": "http", "matchBaseDomain": true,
	})
	switch {
	case code >= 200 && code < 300:
		if err := json.Unmarshal(env.Data, &apps); err != nil {
			t.Fatal(err)
		}
		target(apps.ResourceID, 8080, "http")
		out.apps, out.wildcard = fmt.Sprintf("%d-Apps-router", apps.ResourceID), true
	case code == http.StatusForbidden:
		// Wildcard resources need a Pangolin licence; the community build
		// refuses them. The parser is still checked against the recorded
		// 1.28.3 output in internal/traefik/testdata.
		t.Logf("Pangolin refused a wildcard resource, so that case is skipped: %s", env.Message)
	default:
		t.Fatalf("creating the wildcard resource: %d %s", code, env.Message)
	}

	var ssh resource
	a.must(http.MethodPut, "/org/pct-test/resource", map[string]any{
		"name": "SSH", "mode": "tcp", "proxyPort": 2222,
	}, &ssh)
	target(ssh.ResourceID, 22, "tcp")
	return out
}

func TestPangolin1283(t *testing.T) {
	s := seed(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	wantRouters := []string{s.grafana}
	if s.wildcard {
		wantRouters = append(wantRouters, s.apps)
	}

	t.Run("Traefik reports Pangolin's routers", func(t *testing.T) {
		var routers []traefik.Router
		eventually(t, "Traefik never listed the resources", 2*time.Minute, func(ctx context.Context) error {
			var err error
			routers, err = traefik.NewClient(traefikAPI).Routers(ctx)
			if err != nil {
				return err
			}
			for _, name := range wantRouters {
				if !slices.ContainsFunc(routers, func(r traefik.Router) bool { return r.Name == name+"@http" && r.Enabled() }) {
					return fmt.Errorf("no enabled router %s yet", name)
				}
			}
			return nil
		})
		saveArtifact(t, "traefik-routers.json", routers)
		hosts := hostsOf(t, routers)
		if got := hosts[s.grafana+"@http"]; !slices.Equal(got, []string{"grafana.example.com"}) {
			t.Errorf("Grafana router hosts = %v", got)
		}
		if got := hosts["next-router@file"]; !slices.Equal(got, []string{"pangolin.example.com"}) {
			t.Errorf("Pangolin's own router hosts = %v", got)
		}
		if s.wildcard {
			want := []string{"*.apps.example.com", "apps.example.com"}
			if got := hosts[s.apps+"@http"]; !slices.Equal(got, want) {
				t.Errorf("wildcard router hosts = %v, want %v", got, want)
			}
		}
		for _, r := range routers {
			if r.Name == s.grafana+"@http" && !slices.ContainsFunc(r.Middlewares, func(m string) bool {
				name, _, _ := strings.Cut(m, "@")
				return name == "badger"
			}) {
				t.Errorf("Grafana router has no badger middleware: %v", r.Middlewares)
			}
		}
	})

	t.Run("Pangolin's traefik-config parses", func(t *testing.T) {
		if _, err := traefik.NewPangolinClient(pangolinInternal, "wrong-token").Routers(ctx); err == nil {
			t.Error("Pangolin served its config with a wrong token")
		}
		routers, err := traefik.NewPangolinClient(pangolinInternal, configToken).Routers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		saveArtifact(t, "pangolin-routers.json", routers)
		hosts := hostsOf(t, routers)
		for _, name := range wantRouters {
			if _, ok := hosts[name]; !ok {
				t.Errorf("no router %s in %v", name, slices.Sorted(maps.Keys(hosts)))
			}
		}
		// Keep the raw document too, to refresh the recorded fixture.
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, pangolinInternal+"/traefik-config", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+configToken)
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("reading the raw traefik-config: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("raw traefik-config: %s", resp.Status)
		}
		var doc any
		if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
			t.Fatalf("raw traefik-config is not JSON: %v", err)
		}
		saveArtifact(t, "pangolin-traefik-config.json", doc)
	})

	check := func(t *testing.T, base string, dashboard bool) {
		var st cfState
		eventually(t, "the service never published the resources", 2*time.Minute, func(ctx context.Context) error {
			var err error
			if st, err = cloudflare(ctx, base); err != nil {
				return err
			}
			for _, h := range []string{"grafana.example.com"} {
				if st.rule(h) == nil || !st.cname(h) {
					return fmt.Errorf("%s has no route and CNAME yet", h)
				}
			}
			if s.wildcard && (st.rule("*.apps.example.com") == nil || !st.cname("*.apps.example.com")) {
				return fmt.Errorf("the wildcard has no route and CNAME yet")
			}
			return nil
		})
		saveArtifact(t, strings.ReplaceAll(strings.TrimPrefix(base, "http://"), ":", "-")+"-cloudflare.json", st)

		g := st.rule("grafana.example.com")
		if g.Service != "https://gerbil:443" {
			t.Errorf("grafana service = %q", g.Service)
		}
		if g.OriginRequest["httpHostHeader"] != "grafana.example.com" || g.OriginRequest["originServerName"] != "grafana.example.com" {
			t.Errorf("grafana originRequest = %v", g.OriginRequest)
		}
		if s.wildcard {
			w := st.rule("*.apps.example.com")
			if w.OriginRequest["matchSNItoHost"] != true {
				t.Errorf("wildcard originRequest = %v", w.OriginRequest)
			}
			if st.rule("apps.example.com") == nil {
				t.Error("the base name of the wildcard is not published")
			}
		}
		if last := st.Config.Ingress[len(st.Config.Ingress)-1]; last.Hostname != "" || last.Service != "http_status:404" {
			t.Errorf("last ingress rule = %+v, want the 404 catch-all", last)
		}
		// Pangolin's own dashboard comes from Traefik's file provider, so only
		// the copy that reads Traefik sees it.
		if got := st.rule("pangolin.example.com") != nil; got != dashboard {
			t.Errorf("pangolin.example.com published = %v, want %v", got, dashboard)
		}
		for _, r := range st.Config.Ingress {
			if strings.Contains(r.Hostname, "ssh") {
				t.Errorf("raw TCP resource was published: %+v", r)
			}
		}
	}
	t.Run("service reading Traefik publishes them", func(t *testing.T) { check(t, cfTraefik, true) })
	t.Run("service reading Pangolin publishes them", func(t *testing.T) { check(t, cfPangolin, false) })
}
