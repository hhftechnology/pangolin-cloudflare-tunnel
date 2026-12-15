package reconcile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

func TestRemovalLimitComparesUnroundedRatio(t *testing.T) {
	for _, tc := range []struct {
		initial, retained int
		held              bool
	}{{101, 50, true}, {100, 50, false}} {
		t.Run(fmt.Sprintf("%d of %d removed", tc.initial-tc.retained, tc.initial), func(t *testing.T) {
			cfg := testConfig()
			cfg.MaxRemovePercent = 50
			e, src, cf, st := newEngine(t, cfg)
			names := make([]string, tc.initial)
			for i := range names {
				names[i] = fmt.Sprintf("app-%03d", i)
			}
			publish(t, e, src, manyRouters(names...)...)
			cf.takeCalls()
			src.set(manyRouters(names[:tc.retained]...), nil)
			if applied := e.Poll(t.Context(), TriggerChange, false); applied == tc.held {
				t.Fatalf("unexpected decision: %+v", st.Snapshot().History[0])
			}
			if tc.held {
				if writes := cf.takeCalls(); len(writes) != 0 {
					t.Fatalf("held sync made writes: %v", writes)
				}
				if got := len(cf.hostnames()); got != tc.initial {
					t.Fatalf("held sync lost routes: %d", got)
				}
			} else if got := len(cf.hostnames()); got != tc.retained {
				t.Fatalf("exact limit did not apply: %d", got)
			}
		})
	}
}

func TestHeldStartupAdvancesSchedule(t *testing.T) {
	cfg := testConfig()
	cfg.MaxRemovePercent, cfg.ResyncInterval = 50, time.Minute
	e, src, cf, st := newEngine(t, cfg)
	e.now = func() time.Time { return time.Date(2026, time.December, 15, 0, 0, 0, 0, time.UTC) }
	publish(t, e, src, manyRouters("a", "b", "c", "d", "e")...)
	cf.takeCalls()
	src.set(manyRouters("a"), nil)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ticks, done := make(chan time.Time), make(chan struct{})
	go func() {
		defer close(done)
		e.run(ctx, ticks)
	}()
	// Each send starts the next poll after the previous one is complete.
	for range 3 {
		select {
		case ticks <- e.now():
		case <-ctx.Done():
			t.Fatal("poll did not finish")
		}
	}
	cancel()
	<-done
	if got := e.Status().NextResync; got != e.now().Add(cfg.ResyncInterval) {
		t.Fatalf("held sync did not advance schedule: %v", got)
	}
	if got := st.Snapshot().History; len(got) != 2 || got[0].Result != "held" {
		t.Fatalf("recent runs: %+v", got)
	}
	if writes := cf.takeCalls(); len(writes) != 0 {
		t.Fatalf("held schedule performed writes: %v", writes)
	}
}

func TestDisabledHostStillShowsLiveRemoval(t *testing.T) {
	e, src, cf, st := newEngine(t, testConfig())
	publish(t, e, src, manyRouters("a")...)
	if err := st.Update(func(s *store.State) error {
		s.Paused = true
		s.Overrides["a.example.com"] = store.HostOverride{Disabled: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.Poll(t.Context(), TriggerChange, false)
	assertRemoving := func() {
		t.Helper()
		h := hostByName(t, e.Status().Hosts, "a.example.com")
		if h.Status != StatusRemoving || h.Route != RouteRemoving || !slices.Contains(cf.hostnames(), h.Hostname) {
			t.Fatalf("disabled service no longer shown as still routed: %+v", h)
		}
	}
	assertRemoving()
	if err := st.Update(func(s *store.State) error { s.Paused = false; return nil }); err != nil {
		t.Fatal(err)
	}
	cf.failWrite["set-ingress"] = errors.New("refused")
	if _, err := e.SyncNow(t.Context(), TriggerManual); err == nil {
		t.Fatal("refused ingress reported success")
	}
	assertRemoving()
	delete(cf.failWrite, "set-ingress")
	if !e.Poll(t.Context(), TriggerChange, false) {
		t.Fatal("failed removal did not retry")
	}
	h := hostByName(t, e.Status().Hosts, "a.example.com")
	if h.Status != StatusDisabled || h.Route != "" || len(cf.hostnames()) != 0 {
		t.Fatalf("completed removal still displayed as live: %+v", h)
	}
}

func TestDryRunUsesObservedRouteState(t *testing.T) {
	cfg := testConfig()
	cfg.DryRun = true
	e, src, cf, _ := newEngine(t, cfg)
	cf.ingress = []cloudflare.IngressRule{
		{Hostname: "live.example.com", Service: cfg.TraefikServiceEndpoint},
		{Service: "http_status:404"},
	}
	src.set(manyRouters("live", "pending"), nil)
	run, err := e.SyncNow(t.Context(), TriggerManual)
	if err != nil || run.Published != 1 {
		t.Fatalf("dry-run count included unpublished route: %+v %v", run, err)
	}
	if got := hostByName(t, e.Status().Hosts, "live.example.com").Route; got != RouteLive {
		t.Fatalf("existing route: %q", got)
	}
	if got := hostByName(t, e.Status().Hosts, "pending.example.com").Route; got != RoutePending {
		t.Fatalf("new route: %q", got)
	}
	if writes := cf.takeCalls(); len(writes) != 0 {
		t.Fatalf("dry-run wrote to provider: %v", writes)
	}
}

func TestOwnershipSurvivesTransientStateFailure(t *testing.T) {
	cfg := testConfig()
	parent := t.TempDir()
	data, backup := filepath.Join(parent, "state"), filepath.Join(parent, "offline")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	st, _, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	const name = "manual.example.com"
	if err := st.Update(func(s *store.State) error {
		s.Rules = []store.Rule{{ID: "fixture", Hostname: name, Service: "http://app:8080"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cf := newFakeCF()
	e := New(cfg, &fakeSource{}, cf, st, nil)
	if err := os.Rename(data, backup); err != nil {
		t.Fatal(err)
	}
	run, err := e.SyncNow(t.Context(), TriggerManual)
	if err == nil || run.Result != "partial" || len(st.Snapshot().Managed) != 0 || !slices.Contains(cf.hostnames(), name) {
		t.Fatalf("state failure lost confirmed route or was hidden: %+v, %v", run, err)
	}
	if err := os.Rename(backup, data); err != nil {
		t.Fatal(err)
	}
	if err := st.Update(func(s *store.State) error { s.Rules = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if !e.Poll(t.Context(), TriggerChange, false) {
		t.Fatal("engine did not reconcile after storage recovered")
	}
	if slices.Contains(cf.hostnames(), name) || len(cf.records["zone1"]) != 0 {
		t.Fatal("previously written dashboard route was left behind")
	}
}

type ingressDriftProvider struct {
	*fakeCF
	reads int
}

func (p *ingressDriftProvider) Ingress(ctx context.Context) ([]cloudflare.IngressRule, error) {
	p.reads++
	if p.reads == 2 {
		p.mu.Lock()
		p.ingress = slices.Insert(p.ingress, len(p.ingress)-1,
			cloudflare.IngressRule{Hostname: "manual.example.com", Service: "http://app:8080"})
		p.mu.Unlock()
	}
	return p.fakeCF.Ingress(ctx)
}

func TestDNSOnlySyncReplansAfterIngressDrift(t *testing.T) {
	e, src, cf, _ := newEngine(t, testConfig())
	publish(t, e, src, manyRouters("a")...)
	cf.add("zone1", cloudflare.DNSRecord{Type: "CNAME", Name: "manual.example.com", Content: target, Proxied: ptr(true)})
	cf.takeCalls()
	provider := &ingressDriftProvider{fakeCF: cf}
	e.cf = provider
	if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
		t.Fatal(err)
	}
	if provider.reads < 3 || !slices.Contains(cf.hostnames(), "manual.example.com") {
		t.Fatalf("never replanned on ingress drift: reads=%d", provider.reads)
	}
	if writes := cf.takeCalls(); len(writes) != 0 || len(cf.records["zone1"]) != 2 {
		t.Fatalf("DNS for the hand-created route was changed: %v", writes)
	}
}
