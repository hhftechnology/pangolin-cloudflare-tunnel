package main

import (
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traffic"
)

// trafficScopes reads only confirmed attribution, not planned routes or
// unowned DNS. A paused profile can still serve traffic; an inactive profile
// no longer contributes. Legacy state waits for the next confirmed sync.
func trafficScopes(cfg *config.Config, st *store.Store, dir *tunnelDirectory) []traffic.Scope {
	out := []traffic.Scope{}
	if cfg.HasLegacyTunnel() {
		out = appendTrafficScopes(out, "default", "Environment tunnel", cfg.AnalyticsToken, cfg, st, true)
	}
	if dir == nil {
		return out
	}
	dir.mu.RLock()
	defer dir.mu.RUnlock()
	for _, p := range dir.registry.List() {
		if rt := dir.runtimes[p.ID]; rt != nil {
			out = appendTrafficScopes(out, p.ID, p.Label, p.AnalyticsToken, rt.cfg, rt.state, p.Active)
		}
	}
	return out
}

func appendTrafficScopes(out []traffic.Scope, id, label, token string, cfg *config.Config, st *store.Store, active bool) []traffic.Scope {
	start := len(out)
	for _, z := range cfg.Zones {
		scope := traffic.Scope{ProfileID: id, ProfileLabel: label, ZoneID: z.ID, Domain: z.Domain}
		switch {
		case !active:
			scope.Reason = "Tunnel profile inactive"
		case z.Domain == "":
			// An implicit catch-all has no verified domain boundary.
			scope.Reason = "Set an explicit domain for this environment tunnel"
		default:
			scope.Token = token
		}
		out = append(out, scope)
	}
	if !active {
		return out
	}
	for host, since := range st.ManagedOwnership() {
		zone, found := cfg.ZoneFor(host)
		if !found || zone.Domain == "" || since.IsZero() {
			continue
		}
		for i := start; i < len(out); i++ {
			scope := &out[i]
			if scope.ZoneID == zone.ID && scope.Domain == zone.Domain {
				if scope.Hosts == nil {
					scope.Hosts = make(map[string]time.Time)
				}
				scope.Hosts[host] = since
				break
			}
		}
	}
	return out
}
