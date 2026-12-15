package reconcile

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

const maxOriginSnapshots = 5000

func prepareOriginSnapshots(st *store.State, hosts []Host, current []cloudflare.IngressRule) (map[string]cloudflare.OriginOptions, error) {
	if st.OriginDefaults.Empty() {
		return nil, nil
	}
	present := managedHostSet(st.Managed)
	for _, r := range current {
		if r.Hostname != "" {
			present[config.NormalizeHost(r.Hostname)] = true
		}
	}
	pending := map[string]cloudflare.OriginOptions{}
	for _, h := range hosts {
		if h.Status != StatusPublished || h.AccessManaged {
			continue
		}
		if _, exists := st.OriginDefaultSnapshots[h.Hostname]; exists {
			continue
		}
		if len(st.OriginDefaultSnapshots) >= maxOriginSnapshots {
			return nil, errors.New("the profile's origin-default snapshot limit is reached; no origin was changed")
		}
		opts := st.OriginDefaults
		if present[h.Hostname] {
			opts = cloudflare.OriginOptions{} // freeze legacy publication, including after a later restart
		}
		st.OriginDefaultSnapshots[h.Hostname] = opts
		pending[h.Hostname] = opts
	}
	return pending, nil
}

func ingressDigest(r cloudflare.IngressRule) string {
	// The provider's response and the desired rule are normalized through
	// the same schema, including opaque settings. Canonical generic JSON
	// orders object keys independent of named versus additional fields.
	data, err := cloudflare.CanonicalIngress([]cloudflare.IngressRule{r})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func visibleReceipt(st store.State, r cloudflare.IngressRule) (store.RouteReceipt, bool) {
	h := config.NormalizeHost(r.Hostname)
	digest := ingressDigest(r)
	// Try staged first: a written route may survive an interrupted run,
	// but only its exact path and payload prove which attempt landed.
	for _, receipts := range []map[string]store.RouteReceipt{st.PendingRouteReceipts, st.ManagedRouteReceipts} {
		if rec, ok := receipts[h]; ok && rec.Path == r.Path && rec.Digest == digest && digest != "" {
			return rec, true
		}
	}
	return store.RouteReceipt{}, false
}

func ownedRule(cfg *config.Config, r cloudflare.IngressRule, st store.State, mine map[string]bool) bool {
	h := config.NormalizeHost(r.Hostname)
	if h == "" {
		return false
	}
	if _, ok := visibleReceipt(st, r); ok {
		_, scoped := cfg.ZoneFor(h)
		return scoped
	}
	if r.Path != "" || st.ManagedRouteReceipts[h].Path != "" || st.PendingRouteReceipts[h].Path != "" {
		return false
	}
	return ownedWholeHost(cfg, r, mine)
}

func touchesPathScope(a, b cloudflare.IngressRule) bool {
	if a.Hostname == "" {
		// The supported terminal 404 is not a alternate route.
		return a.Service != "http_status:404" || a.Path != ""
	}
	if b.Hostname == "" {
		return false
	}
	x, y := config.NormalizeHost(a.Hostname), config.NormalizeHost(b.Hostname)
	return cloudflare.AccessOverlap(x, y) || cloudflare.AccessOverlap(y, x)
}

// checkPathOwnership treats ambiguity as a hold. In particular, an external
// path, broader wildcard or non-404 fallback must not silently win traffic
// previously matched by the manager's path, even on a delete.
func checkPathOwnership(cfg *config.Config, desired, current []cloudflare.IngressRule, st store.State) error {
	selected := map[string]cloudflare.IngressRule{}
	for _, r := range desired {
		if r.Path != "" {
			selected[r.Hostname] = r
		}
	}
	for _, receipts := range []map[string]store.RouteReceipt{st.ManagedRouteReceipts, st.PendingRouteReceipts} {
		for host, rec := range receipts {
			if rec.Path != "" && selected[host].Path == "" {
				selected[host] = cloudflare.IngressRule{Hostname: host, Path: rec.Path}
			}
		}
	}
	mine := managedHostSet(st.Managed)
	for host, r := range selected {
		count := 0
		for _, ext := range current {
			if !touchesPathScope(ext, r) {
				continue
			}
			exact := config.NormalizeHost(ext.Hostname) == host
			owned := exact && ownedRule(cfg, ext, st, mine)
			// A new path is never inferred from a matching service or
			// hostname. A tracked whole-host route can explicitly narrow.
			if exact && ext.Path == "" && !mine[host] {
				_, owned = visibleReceipt(st, ext)
			}
			if !owned || (ext.OriginRequest != nil && len(ext.OriginRequest.Access) > 0) {
				return fmt.Errorf("path route for %s is held because an overlapping tunnel route is not owned by this editor", host)
			}
			count++
		}
		if count > 1 {
			return fmt.Errorf("path route for %s is held because more than one route matches the hostname", host)
		}
		for _, another := range desired {
			if another.Hostname != host && touchesPathScope(another, r) {
				return fmt.Errorf("path route for %s overlaps another managed hostname or wildcard", host)
			}
		}
	}
	return nil
}

func makeRouteReceipts(st store.State, hosts []Host, desired, held []cloudflare.IngressRule) map[string]store.RouteReceipt {
	opts := make(map[string][]string, len(hosts))
	for _, h := range hosts {
		if !h.OriginOptions.Empty() && h.Status == StatusPublished {
			opts[h.Hostname] = h.OriginOptions.ExtraKeys()
		}
	}
	next := map[string]store.RouteReceipt{}
	for _, r := range desired {
		keys, tuned := opts[r.Hostname]
		wasPath := st.ManagedRouteReceipts[r.Hostname].Path != "" || st.PendingRouteReceipts[r.Hostname].Path != ""
		if r.Hostname == "" || (r.Path == "" && !tuned && !wasPath) {
			continue
		}
		next[r.Hostname] = store.RouteReceipt{Path: r.Path, Digest: ingressDigest(r), OriginKeys: keys}
	}
	for _, r := range held {
		if rec, ok := visibleReceipt(st, r); ok {
			next[r.Hostname] = rec
		}
	}
	return next
}

func sameRouteReceipts(a, b map[string]store.RouteReceipt) bool {
	if len(a) != len(b) {
		return false
	}
	for k, x := range a {
		y, ok := b[k]
		if !ok || x.Path != y.Path || x.Digest != y.Digest || !slices.Equal(x.OriginKeys, y.OriginKeys) {
			return false
		}
	}
	return true
}

// stageHostnameOptions writes the exact new ownership intent before the
// remote ingress PUT. A restart may recover only a matching pending receipt;
// a drifted or independently added path remains untouched.
func (e *Engine) stageHostnameOptions(p Plan) error {
	st := e.store.Snapshot()
	if len(p.originSnapshots) == 0 && (sameRouteReceipts(st.ManagedRouteReceipts, p.originReceipts) ||
		sameRouteReceipts(st.PendingRouteReceipts, p.originReceipts)) {
		return nil
	}
	if !e.store.Persistent() {
		return errors.New("hostname options require durable ownership state")
	}
	return e.store.Update(func(next *store.State) error {
		for _, r := range p.current {
			host := config.NormalizeHost(r.Hostname)
			if pending, exists := next.PendingRouteReceipts[host]; exists && pending.Path == r.Path && pending.Digest == ingressDigest(r) {
				next.ManagedRouteReceipts[host] = pending
			}
			if r.Path == "" && p.originReceipts[host].Path != "" && slices.Contains(next.Managed, host) {
				// Capture the previously verified whole-host ownership
				// before staging a change in scope. A retry only sees
				// this baseline or the pending path as ours.
				next.ManagedRouteReceipts[host] = store.RouteReceipt{Digest: ingressDigest(r), OriginKeys: next.ManagedRouteReceipts[host].OriginKeys}
			}
		}
		next.PendingRouteReceipts = p.originReceipts
		for host, defaults := range p.originSnapshots {
			if _, exists := next.OriginDefaultSnapshots[host]; !exists {
				next.OriginDefaultSnapshots[host] = defaults
			}
		}
		return nil
	})
}
