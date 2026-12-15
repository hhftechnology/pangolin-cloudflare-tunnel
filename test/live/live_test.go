//go:build live

// Package live runs the service against a real Pangolin 1.28.3 stack and a
// real Cloudflare account, under one test subdomain. It is meant for a
// server of your own: run it with test/live/run.sh, which reads the token
// from test/live/.env. Nothing here runs in CI.
//
// What it may touch, and nothing else:
//   - one tunnel it creates, named pct-live-test-<random>, which it deletes;
//   - DNS records under LIVE_TEST_DOMAIN that point at that tunnel.
//
// It refuses to start if any DNS record already exists under
// LIVE_TEST_DOMAIN, and it never prints the token.
package live

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	tunnelPrefix = "pct-live-test-"
	ledgerPath   = "work/report.json"
	dashboard    = "http://127.0.0.1:18580"
	pangolinAPI  = "http://127.0.0.1:14000/api/v1"
	adminEmail   = "admin@pct-live-test.invalid"
	// Meets Pangolin's password rules; the stack is thrown away afterwards
	// and Pangolin listens on loopback only.
	adminPassword = "Live-test-0nly!"
)

var httpClient = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}
var providerID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type settings struct {
	token, account, zone, domain string
}

func load(t *testing.T) settings {
	t.Helper()
	s := settings{
		token:   os.Getenv("CLOUDFLARE_API_TOKEN"),
		account: os.Getenv("CLOUDFLARE_ACCOUNT_ID"),
		zone:    os.Getenv("CLOUDFLARE_ZONE_ID"),
		domain:  strings.ToLower(strings.TrimSuffix(strings.TrimSpace(os.Getenv("LIVE_TEST_DOMAIN")), ".")),
	}
	var missing []string
	for name, v := range map[string]string{
		"CLOUDFLARE_API_TOKEN": s.token, "CLOUDFLARE_ACCOUNT_ID": s.account,
		"CLOUDFLARE_ZONE_ID": s.zone, "LIVE_TEST_DOMAIN": s.domain,
	} {
		if v == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		t.Fatalf("set %s in test/live/.env", strings.Join(missing, ", "))
	}
	if !providerID.MatchString(s.account) || !providerID.MatchString(s.zone) {
		t.Fatal("Cloudflare account and zone IDs must contain only letters, digits, underscores, or hyphens")
	}
	// A subdomain, never a zone apex such as example.com.
	if labels := strings.Split(s.domain, "."); len(labels) < 3 || slices.Contains(labels, "") || strings.ContainsAny(s.domain, "*/ :") {
		t.Fatalf("LIVE_TEST_DOMAIN must be a subdomain such as pct-test.example.com, not %q", s.domain)
	}
	return s
}

// cf is a minimal Cloudflare client for setting up and checking the test.
// The service under test uses its own client.
type cf struct {
	settings
	ctx context.Context
}

type cfRecord struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
}

type cfTunnel struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	DeletedAt string `json:"deleted_at"`
}

func (c cf) do(method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background() // Cleanup must still run after t.Context ends.
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.cloudflare.com/client/v4"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		// The error names the URL, never the header with the token.
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("%s %s: reading the answer: %w", method, path, err)
	}
	var env struct {
		Success bool                       `json:"success"`
		Errors  []struct{ Message string } `json:"errors"`
		Result  json.RawMessage            `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("%s %s: %s with a body that is not JSON", method, path, resp.Status)
	}
	if !env.Success || resp.StatusCode >= 300 {
		var msgs []string
		for _, e := range env.Errors {
			msgs = append(msgs, e.Message)
		}
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, strings.Join(msgs, "; "))
	}
	if out != nil {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

// recordsUnder lists every DNS record at or below the test domain.
func (c cf) recordsUnder() ([]cfRecord, error) {
	var all []cfRecord
	for page := 1; page <= 20; page++ {
		var batch []cfRecord
		q := url.Values{"per_page": {"100"}, "page": {fmt.Sprint(page)}}
		if err := c.do(http.MethodGet, "/zones/"+c.zone+"/dns_records?"+q.Encode(), nil, &batch); err != nil {
			return nil, err
		}
		for _, r := range batch {
			name := strings.ToLower(r.Name)
			if name == c.domain || strings.HasSuffix(name, "."+c.domain) {
				all = append(all, r)
			}
		}
		if len(batch) < 100 {
			return all, nil
		}
	}
	return nil, errors.New("too many DNS records to list")
}

func (c cf) ingress(tunnel string) ([]map[string]any, error) {
	var out struct {
		Config struct {
			Ingress []map[string]any `json:"ingress"`
		} `json:"config"`
	}
	err := c.do(http.MethodGet, "/accounts/"+c.account+"/cfd_tunnel/"+tunnel+"/configurations", nil, &out)
	return out.Config.Ingress, err
}

// ledger records what the test created in Cloudflare and what it removed,
// for the report at the end.
type ledger struct {
	Account string     `json:"account"`
	Zone    string     `json:"zone"`
	Domain  string     `json:"domain"`
	Project string     `json:"project"`
	Tunnel  cfTunnel   `json:"tunnel"`
	Started bool       `json:"stackAttempted"`
	Created []cfRecord `json:"recordsCreated"`
	Removed []string   `json:"recordsRemoved"`
	Left    []cfRecord `json:"recordsLeft"`
	Deleted bool       `json:"tunnelDeleted"`
}

func (l ledger) validate(s settings) error {
	if l.Account != s.account || l.Zone != s.zone || l.Domain != s.domain {
		return errors.New("ledger belongs to a different account, zone, or domain")
	}
	if !providerID.MatchString(l.Account) || !providerID.MatchString(l.Zone) ||
		!strings.HasPrefix(l.Project, tunnelPrefix) || !providerID.MatchString(l.Project) ||
		l.Project != l.Tunnel.Name || !providerID.MatchString(l.Tunnel.ID) {
		return errors.New("ledger lacks a verified exact tunnel identity")
	}
	return nil
}

func (l *ledger) saw(records []cfRecord) {
	for _, r := range records {
		if !l.owns(r) {
			continue
		}
		if !slices.ContainsFunc(l.Created, func(c cfRecord) bool { return c.ID == r.ID }) {
			l.Created = append(l.Created, r)
		}
	}
}

// Ownership requires an exact fixture name in a preflight-verified empty
// namespace and that the record still targets the exact run tunnel.
func (l ledger) owns(r cfRecord) bool {
	name := strings.ToLower(strings.TrimSuffix(r.Name, "."))
	return providerID.MatchString(r.ID) && r.Type == "CNAME" &&
		(name == "grafana."+l.Domain || name == "files."+l.Domain) &&
		strings.EqualFold(strings.TrimSuffix(r.Content, "."), l.Tunnel.ID+".cfargotunnel.com")
}

func (l ledger) save() error {
	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(ledgerPath), ".report-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(append(raw, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), ledgerPath); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(ledgerPath))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

func readLedger() (ledger, error) {
	var l ledger
	f, err := os.Open(ledgerPath)
	if err != nil {
		return l, err
	}
	defer func() { _ = f.Close() }()
	decoder := json.NewDecoder(io.LimitReader(f, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&l); err != nil {
		return l, fmt.Errorf("read cleanup ledger: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return l, errors.New("cleanup ledger must contain exactly one JSON document")
	}
	return l, nil
}

// The lock is held until after t.Cleanup, so cleanup in another process
// cannot tear down a run still using this workspace. The OS releases it
// on exit, including when the process is interrupted.
func lockRun(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll("work", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod("work", 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile("work/run.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		t.Fatalf("live workspace is busy or cannot be locked: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
}

func random(t *testing.T, n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// prepare writes Pangolin's and Traefik's settings for the test domain into
// work/, from the disposable stack in test/pangolin, with fresh secrets.
func prepare(t *testing.T, s settings, configToken string) {
	t.Helper()
	replace := strings.NewReplacer(
		"test-stack-placeholder-config-token", configToken,
		"test-stack-placeholder-secret", random(t, 24),
		"example.com", s.domain,
	)
	for _, f := range []struct{ from, to string }{
		{"../pangolin/config/config.yml", "work/pangolin/config.yml"},
		{"../pangolin/traefik/traefik_config.yml", "work/traefik/traefik_config.yml"},
		{"../pangolin/traefik/dynamic_config.yml", "work/traefik/dynamic_config.yml"},
	} {
		b, err := os.ReadFile(f.from)
		if err != nil {
			t.Fatal(err)
		}
		// Read by containers that run as other users.
		writeFile(t, f.to, replace.Replace(string(b)), 0o644)
	}
}

// compose runs docker compose on this folder's stack. LIVE_COMPOSE_OVERRIDE
// may name one more compose file, for a host that needs changes to the
// stack, such as one whose kernel has no WireGuard for Gerbil.
func compose(project string, env []string, args ...string) error {
	files := []string{"compose", "-f", "compose.yml"}
	if extra := os.Getenv("LIVE_COMPOSE_OVERRIDE"); extra != "" {
		files = append(files, "-f", extra)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", append(append(files, "-p", project), args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		tail := string(out)
		if len(tail) > 4000 {
			tail = tail[len(tail)-4000:]
		}
		return fmt.Errorf("docker compose %s: %w\n%s", strings.Join(args, " "), err, tail)
	}
	return nil
}

func eventually(t *testing.T, what string, timeout time.Duration, check func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	ticker := time.NewTicker(2 * time.Second)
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

func TestLiveCloudflare(t *testing.T) {
	if os.Getenv("PCT_LIVE_MODE") != "run" {
		t.Skip("explicit live execution via test/live/run.sh is required")
	}
	s := load(t)
	c := cf{settings: s}
	lockRun(t)
	if prior, err := readLedger(); err == nil && !prior.Deleted {
		t.Fatal("a prior run has an unfinished ledger; clean up that exact run before starting a new one")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	name := tunnelPrefix + random(t, 8)
	led := &ledger{Account: s.account, Zone: s.zone, Domain: s.domain, Project: name, Tunnel: cfTunnel{Name: name}}

	// 1. Refuse to start next to anything that already exists.
	existing, err := c.recordsUnder()
	if err != nil {
		t.Fatalf("reading DNS records: %v (check the token has Zone DNS Edit on this zone)", err)
	}
	if len(existing) > 0 {
		var names []string
		for _, r := range existing {
			names = append(names, r.Type+" "+r.Name)
		}
		t.Fatalf("refusing to start: %d DNS record(s) already exist under %s: %s", len(existing), s.domain, strings.Join(names, ", "))
	}

	// 2. A throwaway tunnel, removed whatever happens next.
	if err := led.save(); err != nil {
		t.Fatalf("recording run before mutation: %v", err)
	}
	var created cfTunnel
	if err := c.do(http.MethodPost, "/accounts/"+s.account+"/cfd_tunnel",
		map[string]string{"name": name, "config_src": "cloudflare"}, &created); err != nil {
		t.Fatalf("creating the test tunnel: %v (check the token has Account Cloudflare Tunnel Edit); verify the exact run before cleanup", err)
	}
	if created.Name != name || !providerID.MatchString(created.ID) {
		t.Fatal("provider did not confirm the exact tunnel identity; inspect the exact run manually")
	}
	led.Tunnel = created
	if err := led.save(); err != nil {
		t.Fatalf("cannot persist exact tunnel %s (%s): %v; inspect this exact run manually", name, created.ID, err)
	}
	t.Logf("created tunnel %s (%s)", led.Tunnel.Name, led.Tunnel.ID)
	target := led.Tunnel.ID + ".cfargotunnel.com"

	configToken, password, setupToken := random(t, 24), random(t, 16), random(t, 16)
	env := []string{
		"PCT_LIVE_TUNNEL_ID=" + led.Tunnel.ID,
		"PCT_LIVE_SETUP_TOKEN=" + setupToken,
	}
	t.Cleanup(func() {
		if err := teardown(c, led, env); err != nil {
			t.Error(err)
		}
	})

	prepare(t, s, configToken)
	writeFile(t, "work/secrets/cloudflare_token", s.token, 0o644)
	writeFile(t, "work/secrets/dashboard_password", password, 0o644)
	writeFile(t, "work/secrets/pangolin_config_token", configToken, 0o644)
	// For watching or recording the dashboard while the test runs.
	writeFile(t, "work/dashboard-password", password, 0o600)

	// 3. Pangolin, Gerbil, Traefik and the service.
	led.Started = true
	if err := led.save(); err != nil {
		t.Fatalf("recording stack attempt: %v", err)
	}
	if err := compose(led.Project, env, "up", "--detach", "--build", "--wait", "--wait-timeout", "300"); err != nil {
		t.Fatal(err)
	}
	t.Logf("dashboard on %s (password in test/live/work/dashboard-password)", dashboard)

	p := &pangolin{t: t}
	ids := p.seed(setupToken, s.domain)
	grafana, files := "grafana."+s.domain, "files."+s.domain

	published := func(host string, want bool) func(context.Context) error {
		return func(ctx context.Context) error {
			c := c
			c.ctx = ctx
			rules, err := c.ingress(led.Tunnel.ID)
			if err != nil {
				return err
			}
			records, err := c.recordsUnder()
			if err != nil {
				return err
			}
			led.saw(records)
			if err := led.save(); err != nil {
				return fmt.Errorf("persisting observed records: %w", err)
			}
			route := slices.ContainsFunc(rules, func(r map[string]any) bool { return r["hostname"] == host })
			cname := slices.ContainsFunc(records, func(r cfRecord) bool {
				return strings.EqualFold(r.Name, host) && r.Type == "CNAME" && strings.EqualFold(r.Content, target) && r.Proxied
			})
			if route != want || cname != want {
				return fmt.Errorf("%s: route %v, proxied CNAME %v, want %v", host, route, cname, want)
			}
			return nil
		}
	}

	t.Run("publishes Pangolin's resources", func(t *testing.T) {
		eventually(t, "resources never reached Cloudflare", 3*time.Minute, published(grafana, true))
		eventually(t, "resources never reached Cloudflare", time.Minute, published(files, true))
		rules, err := c.ingress(led.Tunnel.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(rules) == 0 || rules[len(rules)-1]["hostname"] != nil || rules[len(rules)-1]["service"] != "http_status:404" {
			t.Error("last rule must be the 404 catch-all")
		}
	})

	d := &dash{t: t, password: password}
	d.login()

	t.Run("dashboard shows the routes as live", func(t *testing.T) {
		eventually(t, "routes never showed as live", time.Minute, func(ctx context.Context) error {
			return requireLiveHosts(d.stateContext(ctx).Status.Hosts, grafana, files)
		})
	})

	t.Run("removes a resource turned off in Pangolin", func(t *testing.T) {
		p.must(http.MethodPost, fmt.Sprintf("/resource/%d", ids[files]), map[string]any{"enabled": false}, nil)
		eventually(t, "the turned-off resource stayed in Cloudflare", 2*time.Minute, published(files, false))
		if err := published(grafana, true)(t.Context()); err != nil {
			t.Errorf("the other resource was affected: %v", err)
		}
	})

	t.Run("changes nothing while paused", func(t *testing.T) {
		d.pause(true)
		p.must(http.MethodPost, fmt.Sprintf("/resource/%d", ids[files]), map[string]any{"enabled": true}, nil)
		d.waitPolls(3)
		if err := published(files, false)(t.Context()); err != nil {
			t.Errorf("a paused service changed Cloudflare: %v", err)
		}
		d.pause(false)
		eventually(t, "the resource did not come back after resuming", 2*time.Minute, published(files, true))
	})

	t.Run("removes a resource deleted in Pangolin", func(t *testing.T) {
		p.must(http.MethodDelete, fmt.Sprintf("/resource/%d", ids[grafana]), nil, nil)
		eventually(t, "the deleted resource stayed in Cloudflare", 2*time.Minute, published(grafana, false))
	})
}

// teardown never sweeps tunnels by name or prefix. It deletes only the
// journaled tunnel after reading that exact resource back and checking the
// account and test name; DNS entries must still match this run.
func teardown(c cf, led *ledger, env []string) error {
	if err := led.validate(c.settings); err != nil {
		return err
	}
	if led.Started {
		if err := compose(led.Project, env, "down", "--volumes", "--remove-orphans"); err != nil {
			return fmt.Errorf("not changing Cloudflare while stack shutdown is unverified: %w", err)
		}
		led.Started = false
		if err := led.save(); err != nil {
			return err
		}
	}
	for _, dir := range []string{"work/secrets", "work/pangolin", "work/traefik"} {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove temporary fixture files in %s: %w", dir, err)
		}
	}
	if err := os.Remove("work/dashboard-password"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove temporary dashboard password: %w", err)
	}
	return cleanupCloudflare(c, led, led.save)
}

type cleanupProvider interface {
	do(method, path string, body, out any) error
	recordsUnder() ([]cfRecord, error)
}

func cleanupCloudflare(c cleanupProvider, led *ledger, save func() error) error {
	path := "/accounts/" + led.Account + "/cfd_tunnel/" + led.Tunnel.ID
	var current cfTunnel
	if err := c.do(http.MethodGet, path, nil, &current); err != nil {
		return fmt.Errorf("verify exact tunnel: %w", err)
	}
	if current.ID != led.Tunnel.ID || current.Name != led.Tunnel.Name {
		return errors.New("provider tunnel does not match the run ledger")
	}
	records, err := c.recordsUnder()
	if err != nil {
		return err
	}
	led.saw(records)
	if err := save(); err != nil {
		return err
	}
	for _, r := range records {
		if !led.owns(r) {
			continue
		}
		recordPath := "/zones/" + led.Zone + "/dns_records/" + r.ID
		var current cfRecord
		if err := c.do(http.MethodGet, recordPath, nil, &current); err != nil {
			return fmt.Errorf("verify fixture record %s: %w", r.Name, err)
		}
		if current.ID != r.ID || !strings.EqualFold(current.Name, r.Name) || !led.owns(current) {
			return fmt.Errorf("fixture record %s changed since listing; refusing deletion", r.Name)
		}
		if err := c.do(http.MethodDelete, recordPath, nil, nil); err != nil {
			return fmt.Errorf("delete fixture record %s: %w", r.Name, err)
		}
		led.Removed = append(led.Removed, r.ID)
		if err := save(); err != nil {
			return err
		}
	}
	led.Left, err = c.recordsUnder()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(led.Left, led.owns) {
		return errors.New("fixture DNS records remain; not deleting the tunnel")
	}
	// An unexpected name aimed at this tunnel also needs manual intervention.
	if slices.ContainsFunc(led.Left, func(r cfRecord) bool {
		return strings.EqualFold(strings.TrimSuffix(r.Content, "."), led.Tunnel.ID+".cfargotunnel.com")
	}) {
		if err := save(); err != nil {
			return err
		}
		return errors.New("an unowned DNS record targets this tunnel; inspect it before deleting the tunnel")
	}
	if current.DeletedAt == "" {
		if err := c.do(http.MethodDelete, path, nil, nil); err != nil {
			return fmt.Errorf("delete exact tunnel: %w", err)
		}
	}
	var after cfTunnel
	if err := c.do(http.MethodGet, path, nil, &after); err != nil {
		return fmt.Errorf("confirm tunnel removal: %w", err)
	}
	if after.DeletedAt == "" || after.ID != led.Tunnel.ID || after.Name != led.Tunnel.Name {
		return errors.New("tunnel deletion was not confirmed")
	}
	led.Deleted = true
	return save()
}

func TestCleanupLeftovers(t *testing.T) {
	if os.Getenv("PCT_LIVE_MODE") != "cleanup" {
		t.Skip("explicit cleanup via test/live/run.sh cleanup is required")
	}
	s := load(t)
	lockRun(t)
	led, err := readLedger()
	if err != nil {
		t.Fatalf("no usable exact run ledger: %v; refusing to discover or delete tunnels by prefix", err)
	}
	env := []string{"PCT_LIVE_TUNNEL_ID=" + led.Tunnel.ID, "PCT_LIVE_SETUP_TOKEN=cleanup-placeholder"}
	if err := teardown(cf{settings: s}, &led, env); err != nil {
		t.Fatal(err)
	}
}

// pangolin is a small client for Pangolin's API. It keeps the session
// cookie itself, because Pangolin marks it Secure and the stack is plain
// HTTP on loopback.
type pangolin struct {
	t      *testing.T
	cookie string
}

func (p *pangolin) call(ctx context.Context, method, path string, body any) (int, json.RawMessage, string) {
	p.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, pangolinAPI+path, rd)
	if err != nil {
		p.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", "x-csrf-protection")
	if p.cookie != "" {
		req.Header.Set("Cookie", p.cookie)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	var cookies []string
	for _, ck := range resp.Cookies() {
		if ck.Value != "" {
			cookies = append(cookies, ck.Name+"="+ck.Value)
		}
	}
	if len(cookies) > 0 {
		p.cookie = strings.Join(cookies, "; ")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		p.t.Fatalf("%s %s: reading the answer: %v", method, path, err)
	}
	var env struct {
		Data    json.RawMessage `json:"data"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(raw, &env) != nil && resp.StatusCode < 300 {
		p.t.Fatalf("%s %s: %s with a body that is not JSON", method, path, resp.Status)
	}
	return resp.StatusCode, env.Data, env.Message
}

func (p *pangolin) must(method, path string, body, out any) {
	p.t.Helper()
	code, data, msg := p.call(p.t.Context(), method, path, body)
	if code < 200 || code >= 300 {
		p.t.Fatalf("Pangolin %s %s: %d %s", method, path, code, msg)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			p.t.Fatalf("Pangolin %s %s: %v", method, path, err)
		}
	}
}

// seed makes the first admin, an organization, a local site and two HTTP
// resources, and returns their IDs by hostname.
func (p *pangolin) seed(setupToken, domain string) map[string]int {
	t := p.t
	eventually(t, "Pangolin's API never came up", 3*time.Minute, func(ctx context.Context) error {
		if code, _, msg := p.call(ctx, http.MethodGet, "/auth/initial-setup-complete", nil); code != http.StatusOK {
			return fmt.Errorf("%d %s", code, msg)
		}
		return nil
	})
	p.must(http.MethodPut, "/auth/set-server-admin", map[string]string{
		"email": adminEmail, "password": adminPassword, "setupToken": setupToken,
	}, nil)
	p.must(http.MethodPost, "/auth/login", map[string]string{"email": adminEmail, "password": adminPassword}, nil)
	var defaults struct {
		Subnet        string `json:"subnet"`
		UtilitySubnet string `json:"utilitySubnet"`
	}
	p.must(http.MethodGet, "/pick-org-defaults", nil, &defaults)
	p.must(http.MethodPut, "/org", map[string]string{
		"orgId": "pct-live", "name": "Live test", "subnet": defaults.Subnet, "utilitySubnet": defaults.UtilitySubnet,
	}, nil)
	var site struct {
		SiteID int `json:"siteId"`
	}
	p.must(http.MethodPut, "/org/pct-live/site", map[string]string{"name": "Home", "type": "local"}, &site)
	ids := map[string]int{}
	for _, name := range []string{"grafana", "files"} {
		var res struct {
			ResourceID int `json:"resourceId"`
		}
		p.must(http.MethodPut, "/org/pct-live/resource", map[string]any{
			"name": name, "subdomain": name, "domainId": "domain1", "mode": "http",
		}, &res)
		p.must(http.MethodPut, fmt.Sprintf("/resource/%d/target", res.ResourceID), map[string]any{
			"siteId": site.SiteID, "ip": "10.20.30.40", "port": 8080, "method": "http", "enabled": true,
		}, nil)
		ids[name+"."+domain] = res.ResourceID
	}
	return ids
}

// dash is a client for the service's own dashboard API.
type dash struct {
	t        *testing.T
	password string
	cookie   string
	csrf     string
}

type dashboardHost struct {
	Hostname string `json:"hostname"`
	Route    string `json:"route"`
}

func requireLiveHosts(hosts []dashboardHost, expected ...string) error {
	matches := make(map[string]string, len(hosts))
	for _, host := range hosts {
		matches[host.Hostname] = host.Route
	}
	for _, name := range expected {
		if matches[name] != "live" {
			return fmt.Errorf("required host %s missing or not live (route %q)", name, matches[name])
		}
	}
	return nil
}

type dashState struct {
	Status struct {
		Paused   bool            `json:"paused"`
		LastPoll string          `json:"lastPoll"`
		Hosts    []dashboardHost `json:"hosts"`
	} `json:"status"`
}

func (d *dash) call(ctx context.Context, method, path string, body, out any) {
	d.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, dashboard+"/api"+path, rd)
	if err != nil {
		d.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if d.cookie != "" {
		req.Header.Set("Cookie", d.cookie)
	}
	if d.csrf != "" && method != http.MethodGet {
		req.Header.Set("X-CSRF-Token", d.csrf)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		d.t.Fatalf("dashboard %s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	for _, ck := range resp.Cookies() {
		d.cookie = ck.Name + "=" + ck.Value
	}
	if resp.StatusCode >= 300 {
		d.t.Fatalf("dashboard %s %s: %s", method, path, resp.Status)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			d.t.Fatalf("dashboard %s %s: %v", method, path, err)
		}
	}
}

func (d *dash) login() {
	var s struct {
		CSRF string `json:"csrfToken"`
	}
	d.call(d.t.Context(), http.MethodPost, "/login", map[string]string{"password": d.password}, &s)
	d.csrf = s.CSRF
}

func (d *dash) state() dashState { return d.stateContext(d.t.Context()) }
func (d *dash) stateContext(ctx context.Context) dashState {
	var s dashState
	d.call(ctx, http.MethodGet, "/state", nil, &s)
	return s
}

func (d *dash) pause(on bool) {
	d.call(d.t.Context(), http.MethodPut, "/pause", map[string]bool{"paused": on}, nil)
}

// waitPolls waits until the service has finished n more polls.
func (d *dash) waitPolls(n int) {
	last := d.state().Status.LastPoll
	for range n {
		eventually(d.t, "the service stopped polling", time.Minute, func(ctx context.Context) error {
			if now := d.stateContext(ctx).Status.LastPoll; now != last {
				last = now
				return nil
			}
			return errors.New("no new poll yet")
		})
	}
}
