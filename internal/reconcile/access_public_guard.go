package reconcile

import (
	"context"
	"slices"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

// checkPublicAccessHold gates the first public publication after withdrawal.
// Existing external DNS, wildcard routes, and Access applications must not be
// replaced or treated as permission to expose a newly republished hostname.
// Ordinary DNS planning for these exact names also remains create-only.
func checkPublicAccessHold(ctx context.Context, e *Engine, st store.State, hosts []Host, routers []traefik.Router, desired, current []cloudflare.IngressRule) error {
	for _, h := range hosts {
		if h.Status != StatusPublished || !h.accessPublic || h.AccessManaged || slices.Contains(st.Managed, h.Hostname) {
			continue
		}
		target := slices.IndexFunc(desired, func(r cloudflare.IngressRule) bool { return r.Hostname == h.Hostname && r.Path == "" })
		matching, err := publicSourceRouters(routers, h.Hostname)
		if err != nil || target < 0 {
			return accessVerificationFailure("the reviewed public route for %s changed; nothing was written", h.Hostname)
		}
		digest, err := publicIntentDigest(desired[target], h.Source, matching)
		if err != nil || digest == "" || digest != st.AccessPublicRoutes[h.Hostname] {
			return accessVerificationFailure("the reviewed public route for %s changed; nothing was written", h.Hostname)
		}
		if !e.AccessAvailable() {
			return accessVerificationFailure("Cloudflare Access could not be checked before public publication for %s; nothing was written", h.Hostname)
		}
		reservation := store.AccessEnrollment{Hostname: h.Hostname}
		if accessRouteCollision(current, reservation, false) {
			return accessVerificationFailure("an existing tunnel route covers the public publication for %s; nothing was written", h.Hostname)
		}
		apps, err := e.access.CoveringAccessApps(ctx, h.ZoneID, h.Hostname)
		if err != nil || len(apps) != 0 {
			return accessVerificationFailure("another Access application may cover %s; public publication was held", h.Hostname)
		}
		records, err := e.cf.DNSRecords(ctx, h.ZoneID)
		if err != nil {
			return accessVerificationFailure("DNS could not be checked before public publication for %s; nothing was written", h.Hostname)
		}
		for _, rec := range records {
			if cloudflare.AccessOverlap(rec.Name, h.Hostname) {
				return accessVerificationFailure("existing DNS covers the public publication for %s; nothing was written", h.Hostname)
			}
		}
	}
	return nil
}
