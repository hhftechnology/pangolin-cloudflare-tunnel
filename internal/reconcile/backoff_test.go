package reconcile

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

// G4: during an outage the same failing input is retried with growing
// gaps, not on every poll, so history and the state file are not flooded.
func TestFailingSyncBacksOff(t *testing.T) {
	cfg := testConfig()
	cfg.PollInterval, cfg.ResyncInterval = 10*time.Second, 5*time.Minute
	e, src, cf, st := newEngine(t, cfg)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	ctx := context.Background()
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)")}, nil)
	cf.failWrite["set-ingress"] = errors.New("cloudflare is down")

	e.Poll(ctx, TriggerStartup, true)
	for range 12 {
		now = now.Add(cfg.PollInterval)
		e.Poll(ctx, TriggerChange, false)
	}
	runs := len(st.Snapshot().History)
	if runs > 4 {
		t.Fatalf("%d failed runs recorded in two minutes of polling", runs)
	}
	if runs < 2 {
		t.Fatalf("failed sync was never retried: %d runs", runs)
	}

	// A change in the routers is tried at once.
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)"), router("b", "Host(`b.example.com`)")}, nil)
	now = now.Add(cfg.PollInterval)
	e.Poll(ctx, TriggerChange, false)
	if got := len(st.Snapshot().History); got != runs+1 {
		t.Fatalf("changed routers waited for the back-off: %d -> %d runs", runs, got)
	}

	// Once Cloudflare recovers, the next retry succeeds and the gap resets.
	delete(cf.failWrite, "set-ingress")
	for range 40 {
		now = now.Add(cfg.PollInterval)
		if e.Poll(ctx, TriggerChange, false) {
			break
		}
	}
	if h := st.Snapshot().History; h[0].Result != "success" {
		t.Fatalf("no successful retry: %+v", h[0])
	}
	if e.retryDelay != 0 {
		t.Errorf("back-off not reset: %s", e.retryDelay)
	}
}
