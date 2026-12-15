package reconcile

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

const protectedFixture = "protected.example.com"

type accessFake struct {
	cloud       *fakeCF
	apps        []cloudflare.AccessApp
	events      []string
	digest      string
	post        int
	postErr     error
	commitError bool
	verifyErr   error
}

func (a *accessFake) AllowPolicies(_ context.Context) ([]cloudflare.AllowPolicy, error) {
	return []cloudflare.AllowPolicy{{ID: "employees", Name: "Employees"}}, nil
}
func (a *accessFake) ReviewAllowPolicy(context.Context, string) (cloudflare.AllowPolicy, string, error) {
	return cloudflare.AllowPolicy{ID: "employees", Name: "Employees"}, a.digest, nil
}
func (a *accessFake) CoveringAccessApps(context.Context, string, string) ([]cloudflare.AccessApp, error) {
	return slices.Clone(a.apps), nil
}
func (a *accessFake) CreateAccessApp(_ context.Context, host, marker, _ string) error {
	if len(a.cloud.calls) != 0 {
		return errors.New("tunnel or DNS changed before Access creation")
	}
	a.post++
	a.events = append(a.events, "create-access")
	if a.postErr == nil || a.commitError {
		a.apps = []cloudflare.AccessApp{{ID: "app-test", Name: marker, Domain: host, Type: "self_hosted", Audience: strings.Repeat("a", 64)}}
	}
	return a.postErr
}
func (a *accessFake) VerifyAccessApp(_ context.Context, id, host, marker, policy string) (cloudflare.AccessApp, error) {
	a.events = append(a.events, "verify-access")
	if a.verifyErr != nil {
		return cloudflare.AccessApp{}, a.verifyErr
	}
	if policy != "employees" || len(a.apps) != 1 || a.apps[0].ID != id || !a.apps[0].Exact(host, marker) {
		return cloudflare.AccessApp{}, errors.New("application failed scope check")
	}
	return a.apps[0], nil
}

type accessSource struct{ routers []traefik.Router }

func (a accessSource) Routers(context.Context) ([]traefik.Router, error) { return a.routers, nil }

func accessFixture(t *testing.T) (*Engine, *accessFake, *fakeCF, string) {
	t.Helper()
	dir := t.TempDir()
	st, _, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.CloudflareAPIBase = config.DefaultCloudflareAPI
	cfg.CloudflareAccountID = "test-account"
	cfg.AccessTeam = "test-team"
	cfg.AccessToken = "test-only"
	cfg.Dashboard = config.Dashboard{Auth: config.AuthPassword, Password: "fixture-password"}
	cf := newFakeCF()
	fake := &accessFake{cloud: cf, digest: "reviewed-policy-one"}
	e := New(cfg, accessSource{}, cf, st, nil)
	e.UseAccess(fake)
	return e, fake, cf, dir
}

func previewFixture(t *testing.T, e *Engine) store.AccessEnrollment {
	t.Helper()
	v, _, err := e.PreviewAccess(t.Context(), protectedFixture, "http://inert:8080", "employees")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestAccessPublicationIsScopedAndAccessFirst(t *testing.T) {
	e, provider, cf, dir := accessFixture(t)
	manual := cloudflare.IngressRule{Hostname: "outside.example.com", Path: "/only", Service: "https://unrelated:443"}
	cf.ingress = append([]cloudflare.IngressRule{manual}, cf.ingress...)
	cf.add("zone1", cloudflare.DNSRecord{ID: "untouched", Name: "outside.example.com", Type: "A", Content: "192.0.2.5"})
	v := previewFixture(t, e)
	if len(cf.calls) != 0 || provider.post != 0 || len(e.store.Snapshot().Access) != 0 {
		t.Fatal("preview mutated state")
	}
	if err := e.ApplyAccess(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	app := e.store.Snapshot().Access[protectedFixture]
	if !app.Published || !app.Ready() || provider.post != 1 || len(provider.events) < 3 ||
		provider.events[0] != "create-access" || provider.events[1] != "verify-access" {
		t.Fatalf("unexpected Access workflow: %+v, %v", app, provider.events)
	}
	if want := []string{"set-ingress", "create:" + protectedFixture}; !slices.Equal(cf.calls, want) {
		t.Fatalf("unrelated writes or publication out of order: %v", cf.calls)
	}
	if len(cf.ingress) != 3 || !cloudflare.SameIngress(cf.ingress[:1], []cloudflare.IngressRule{manual}) ||
		!matchesAccessOrigin(cf.ingress[1], app) || cf.records["zone1"][0].ID != "untouched" {
		t.Fatal("protected ingress did not preserve unrelated state")
	}
	reopened, _, err := store.Open(dir)
	if err != nil || reopened.Snapshot().Version != 2 || !reopened.Snapshot().Access[protectedFixture].Published {
		t.Fatalf("protected route did not persist a fail-closed state format: %v", err)
	}
	cf.takeCalls()
	provider.digest = "changed-policy"
	if _, err := e.Preview(t.Context()); err == nil || len(cf.calls) != 0 {
		t.Fatalf("policy drift should block writes: %v", err)
	}
}

func TestAccessUncertainCreateResumesWithoutDuplicate(t *testing.T) {
	e, provider, cf, dir := accessFixture(t)
	provider.postErr, provider.commitError = errors.New("fixture timeout after provider accepted the request"), true
	v := previewFixture(t, e)
	if err := e.ApplyAccess(t.Context(), v); err == nil || len(cf.calls) != 0 {
		t.Fatalf("unverified application allowed ingress or DNS: %v", err)
	}
	st, _, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e.store = st
	r := router("discovery", "Host(\x60"+protectedFixture+"\x60)")
	hosts, routes := Desired(e.cfg, "traefik", []traefik.Router{r}, st.Snapshot())
	if len(hosts) != 1 || !hosts[0].AccessManaged || hosts[0].Status == StatusPublished || len(routes) != 1 || routes[0].Hostname != "" {
		t.Fatal("a pending Access journal failed to hold an automatic route")
	}
	resumed := previewFixture(t, e)
	if err := e.ApplyAccess(t.Context(), resumed); err != nil || provider.post != 1 {
		t.Fatalf("recovery did not use verified original application: %v, POSTs %d", err, provider.post)
	}
}

type strippedIngress struct{ *fakeCF }

func (f strippedIngress) SetIngress(ctx context.Context, current, wanted []cloudflare.IngressRule) error {
	out := slices.Clone(wanted)
	for i := range out {
		if out[i].Hostname == protectedFixture {
			out[i].OriginRequest = nil
		}
	}
	return f.fakeCF.SetIngress(ctx, current, out)
}

func TestAccessNeverPublishesDNSWithoutVerifiedJWTGate(t *testing.T) {
	e, _, cf, _ := accessFixture(t)
	e.cf = strippedIngress{cf}
	v := previewFixture(t, e)
	if err := e.ApplyAccess(t.Context(), v); err == nil || !strings.Contains(err.Error(), "JWT gate") {
		t.Fatalf("missing JWT gate did not block: %v", err)
	}
	if !slices.Equal(cf.calls, []string{"set-ingress"}) || e.store.Snapshot().Access[protectedFixture].Published {
		t.Fatalf("unsafe DNS or status: %v", cf.calls)
	}
}

func TestAccessExistingOrWildcardHostnameRemainsUnchanged(t *testing.T) {
	for _, dns := range []string{protectedFixture, "*.example.com"} {
		t.Run(dns, func(t *testing.T) {
			e, p, cf, _ := accessFixture(t)
			cf.add("zone1", cloudflare.DNSRecord{Name: dns, Type: "A", Content: "192.0.2.7"})
			if _, _, err := e.PreviewAccess(t.Context(), protectedFixture, "http://inert:8080", "employees"); err == nil ||
				p.post != 0 || len(cf.calls) != 0 {
				t.Fatalf("existing path must never change: %v", err)
			}
		})
	}
}

func TestAccessDNSFailureResumesAfterVerifiedIngress(t *testing.T) {
	e, p, cf, _ := accessFixture(t)
	cf.failWrite["create:"+protectedFixture] = errors.New("dns unavailable")
	v := previewFixture(t, e)
	if err := e.ApplyAccess(t.Context(), v); err == nil {
		t.Fatal("DNS failure was lost")
	}
	a := e.store.Snapshot().Access[protectedFixture]
	if !a.Ready() || a.Published || len(cf.records["zone1"]) != 0 || len(cf.ingress) != 2 || !matchesAccessOrigin(cf.ingress[0], a) {
		t.Fatalf("bad persisted checkpoint: %+v", a)
	}
	cf.takeCalls()
	delete(cf.failWrite, "create:"+protectedFixture)
	if err := e.ApplyAccess(t.Context(), previewFixture(t, e)); err != nil {
		t.Fatal(err)
	}
	if p.post != 1 || !slices.Equal(cf.calls, []string{"create:" + protectedFixture}) || !e.store.Snapshot().Access[protectedFixture].Published {
		t.Fatalf("resumption repeated an earlier step: provider POSTs %d, writes %v", p.post, cf.calls)
	}
}

func TestAccessVerifiedPolicyChangeRefusesApply(t *testing.T) {
	e, p, cf, _ := accessFixture(t)
	v := previewFixture(t, e)
	p.digest = "different-policy"
	if err := e.ApplyAccess(t.Context(), v); err == nil || len(cf.calls) != 0 || p.post != 0 || len(e.store.Snapshot().Access) != 0 {
		t.Fatalf("stale review created provider state: %v", err)
	}
}

func TestDefinitivelyRejectedAccessPostCanBeReviewedAgain(t *testing.T) {
	e, p, cf, _ := accessFixture(t)
	p.postErr = &cloudflare.APIError{Status: 403}
	v := previewFixture(t, e)
	if err := e.ApplyAccess(t.Context(), v); err == nil || len(cf.calls) != 0 {
		t.Fatalf("denied Access setup wrote tunnel or DNS: %v", err)
	}
	journal := e.store.Snapshot().Access[protectedFixture]
	if journal.Marker == "" || journal.Attempted || journal.Ready() || journal.Published {
		t.Fatalf("rejected POST did not leave a retryable hold: %+v", journal)
	}
	p.postErr = nil
	if err := e.ApplyAccess(t.Context(), previewFixture(t, e)); err != nil || p.post != 2 {
		t.Fatalf("explicit retry did not complete: %v, creates %d", err, p.post)
	}
}
