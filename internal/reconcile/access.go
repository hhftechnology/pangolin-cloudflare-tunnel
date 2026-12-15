package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

type AccessProvider interface {
	AllowPolicies(context.Context) ([]cloudflare.AllowPolicy, error)
	ReviewAllowPolicy(context.Context, string) (cloudflare.AllowPolicy, string, error)
	CoveringAccessApps(context.Context, string, string) ([]cloudflare.AccessApp, error)
	CreateAccessApp(context.Context, string, string, string) error
	VerifyAccessApp(context.Context, string, string, string, string) (cloudflare.AccessApp, error)
}

// UseAccess attaches a distinct Cloudflare token before the engine starts.
func (e *Engine) UseAccess(p AccessProvider) { e.access = p }

func (e *Engine) AccessAvailable() bool {
	return e.access != nil && e.cfg.AccessEnabled() && e.store.Persistent()
}

func (e *Engine) AccessPolicies(ctx context.Context) ([]cloudflare.AllowPolicy, error) {
	if !e.AccessAvailable() {
		return nil, errors.New("the Cloudflare Access is not configured")
	}
	return e.access.AllowPolicies(ctx)
}

func accessOrigin(a store.AccessEnrollment) json.RawMessage {
	raw, err := json.Marshal(cloudflare.AccessOrigin{Required: true, TeamName: a.Team, AUDTag: []string{a.Audience}})
	if err != nil {
		return json.RawMessage(`{"required":true,"audTag":[]}`)
	}
	return raw
}

func matchesAccessOrigin(r cloudflare.IngressRule, a store.AccessEnrollment) bool {
	if r.Path != "" || r.Service != a.Service || r.OriginRequest == nil {
		return false
	}
	var p cloudflare.AccessOrigin
	return json.Unmarshal(r.OriginRequest.Access, &p) == nil && p.Required && p.TeamName == a.Team &&
		len(p.AUDTag) == 1 && p.AUDTag[0] == a.Audience
}

func accessRouteCollision(rules []cloudflare.IngressRule, a store.AccessEnrollment, allowOwned bool) bool {
	if len(rules) > 0 {
		last := rules[len(rules)-1]
		if last.Hostname != "" || last.Path != "" || last.Service != "http_status:404" {
			return true
		}
	}
	exact := 0
	for _, r := range rules {
		if r.Hostname == "" {
			if r.Path != "" || r.Service != "http_status:404" {
				return true
			}
			continue
		}
		if !cloudflare.AccessOverlap(r.Hostname, a.Hostname) {
			continue
		}
		if !allowOwned || r.Hostname != a.Hostname || !matchesAccessOrigin(r, a) {
			return true
		}
		exact++
	}
	return exact > 1
}

func planProtectedDNS(zone config.Zone, host, target string, records []cloudflare.DNSRecord) []DNSChange {
	owned := 0
	for _, r := range records {
		if !cloudflare.AccessOverlap(r.Name, host) {
			continue
		}
		if config.NormalizeHost(r.Name) == host && r.Type == "CNAME" &&
			strings.EqualFold(strings.TrimSuffix(r.Content, "."), target) && r.Proxied != nil && *r.Proxied {
			owned++
			continue
		}
		return []DNSChange{{Action: "conflict", ZoneID: zone.ID, Zone: zone.Domain, Name: host, Reason: "existing DNS covers this protected hostname; nothing was replaced"}}
	}
	if owned > 0 {
		return nil
	}
	return []DNSChange{{Action: "create", ZoneID: zone.ID, Zone: zone.Domain, Name: host, Type: "CNAME", To: target}}
}

func validProtectedOrigin(service string) bool {
	u, err := url.Parse(service)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return ip.IsGlobalUnicast() && !ip.IsLinkLocalUnicast() && ip.Zone() == ""
	}
	return !slices.Contains([]string{"localhost", "host.docker.internal", "gateway.docker.internal",
		"metadata.google.internal", "pangolin-cloudflare-tunnel", "cloudflared"}, host)
}

// PreviewAccess is read-only. The caller serializes it with sync via Exclusive.
func (e *Engine) PreviewAccess(ctx context.Context, host, service, policyID string) (store.AccessEnrollment, cloudflare.AllowPolicy, error) {
	if !e.AccessAvailable() || e.cfg.DryRun {
		return store.AccessEnrollment{}, cloudflare.AllowPolicy{}, errors.New("the Cloudflare Access setup requires persistent state and live sync enabled")
	}
	zone, ok := e.cfg.ZoneFor(host)
	if !ok || !config.ValidPublicName(host) || strings.Contains(host, "*") {
		return store.AccessEnrollment{}, cloudflare.AllowPolicy{}, errors.New("choose a new exact hostname in a configured Cloudflare zone")
	}
	if !validProtectedOrigin(service) {
		return store.AccessEnrollment{}, cloudflare.AllowPolicy{}, errors.New("choose an HTTP(S) application origin, not a loopback or control endpoint")
	}
	st := e.store.Snapshot()
	if st.Paused {
		return store.AccessEnrollment{}, cloudflare.AllowPolicy{}, ErrPaused
	}
	policy, digest, err := e.access.ReviewAllowPolicy(ctx, policyID)
	if err != nil {
		return store.AccessEnrollment{}, policy, err
	}
	a, reserved := st.Access[host]
	if reserved {
		if a.Published || a.PolicyDigest != digest || a.PolicyID != policyID || a.Service != service ||
			a.ZoneID != zone.ID || a.Team != e.cfg.AccessTeam || a.AccountID != e.cfg.CloudflareAccountID || a.TunnelID != e.cfg.CloudflareTunnelID {
			return store.AccessEnrollment{}, policy, errors.New("the hostname already has an Access enrollment with different or published settings")
		}
	} else {
		a = store.AccessEnrollment{Hostname: host, Service: service, PolicyID: policyID, PolicyDigest: digest,
			Marker: "pct-access-" + store.NewID(), Team: e.cfg.AccessTeam, ZoneID: zone.ID, AccountID: e.cfg.CloudflareAccountID, TunnelID: e.cfg.CloudflareTunnelID}
	}
	for _, r := range st.Rules {
		if cloudflare.AccessOverlap(r.Hostname, host) {
			return a, policy, errors.New("existing dashboard rule covers this hostname")
		}
	}
	for _, previous := range st.Managed {
		if cloudflare.AccessOverlap(previous, host) {
			return a, policy, errors.New("existing managed route covers this hostname")
		}
	}
	routers, err := e.src.Routers(ctx)
	if err != nil {
		return a, policy, fmt.Errorf("check router ownership: %w", err)
	}
	for _, r := range routers {
		parsed, err := traefik.ParseRule(r.Rule)
		if err != nil || parsed.Pattern {
			return a, policy, errors.New("cannot prove the hostname is new while an existing router's scope is unclear")
		}
		for _, n := range parsed.Hosts {
			if cloudflare.AccessOverlap(n, host) {
				return a, policy, errors.New("an existing source router covers this hostname")
			}
		}
	}
	routes, err := e.cf.Ingress(ctx)
	if err != nil {
		return a, policy, err
	}
	if err = checkIngress(routes); err != nil {
		return a, policy, err
	}
	if accessRouteCollision(routes, a, a.Ready()) {
		return a, policy, errors.New("an existing tunnel route covers this hostname")
	}
	recs, err := e.cf.DNSRecords(ctx, zone.ID)
	if err != nil {
		return a, policy, err
	}
	if a.Ready() {
		if dns := planProtectedDNS(zone, host, e.cfg.TunnelTarget(), recs); len(dns) > 0 && dns[0].Action == "conflict" {
			return a, policy, errors.New("existing DNS covers this hostname")
		}
	} else {
		for _, r := range recs {
			if cloudflare.AccessOverlap(r.Name, host) {
				return a, policy, errors.New("existing DNS covers this hostname")
			}
		}
	}
	apps, err := e.access.CoveringAccessApps(ctx, zone.ID, host)
	if err != nil {
		return a, policy, err
	}
	onlyOurs := reserved && a.Attempted && len(apps) == 1 && apps[0].Exact(host, a.Marker)
	if len(apps) != 0 && !onlyOurs {
		return a, policy, errors.New("an existing Access application covers this hostname")
	}
	return a, policy, nil
}

// ApplyAccess journals intent before POST and never retries an ambiguous create
// without a verified exact-host application and matching operation marker.
func (e *Engine) ApplyAccess(ctx context.Context, expected store.AccessEnrollment) error {
	live, _, err := e.PreviewAccess(ctx, expected.Hostname, expected.Service, expected.PolicyID)
	if err != nil {
		return err
	}
	// A fresh recheck minted a new marker before any journal exists.
	if !live.Attempted && e.store.Snapshot().Access[live.Hostname].Marker == "" {
		live.Marker = expected.Marker
	}
	if live != expected {
		return errors.New("the Access review is stale; preview the current settings again")
	}
	if !live.Attempted {
		prior := live
		live.Attempted = true
		if err = e.store.Update(func(s *store.State) error {
			if s.Paused {
				return ErrPaused
			}
			if existing, reserved := s.Access[live.Hostname]; reserved {
				if existing != prior {
					return errors.New("the Access journal changed during the review")
				}
			} else if len(s.Access) >= 10 {
				return errors.New("the Access enrollment limit has been reached")
			}
			for _, r := range s.Rules {
				if cloudflare.AccessOverlap(r.Hostname, live.Hostname) {
					return errors.New("a dashboard rule appeared during the review")
				}
			}
			s.Access[live.Hostname] = live
			return nil
		}); err != nil {
			return err
		}
		if err = e.access.CreateAccessApp(ctx, live.Hostname, live.Marker, live.PolicyID); err != nil {
			var rejected *cloudflare.APIError
			if errors.As(err, &rejected) && (rejected.Status == 400 || rejected.Status == 401 ||
				rejected.Status == 403 || rejected.Status == 422) {
				apps, readErr := e.access.CoveringAccessApps(ctx, live.ZoneID, live.Hostname)
				if readErr == nil && len(apps) == 0 {
					retry := e.store.Update(func(st *store.State) error {
						if st.Access[live.Hostname] != live {
							return errors.New("the Access journal changed")
						}
						next := live
						next.Attempted = false
						st.Access[live.Hostname] = next
						return nil
					})
					if retry == nil {
						return fmt.Errorf("the Access creation was rejected; the hostname is held and can be reviewed again: %w", err)
					}
				}
			}
			return errors.New("the Access creation was not confirmed; the hostname remains held. Preview again to check provider state")
		}
	}
	apps, err := e.access.CoveringAccessApps(ctx, live.ZoneID, live.Hostname)
	if err != nil {
		return err
	}
	if len(apps) != 1 || !apps[0].Exact(live.Hostname, live.Marker) {
		return errors.New("the Access application is not yet verified; the hostname remains held without a retrying create")
	}
	app, err := e.access.VerifyAccessApp(ctx, apps[0].ID, live.Hostname, live.Marker, live.PolicyID)
	if err != nil {
		return err
	}
	if live.Ready() && (live.AppID != app.ID || live.Audience != app.Audience) {
		return errors.New("the staged Access application or audience changed")
	}
	_, digest, err := e.access.ReviewAllowPolicy(ctx, live.PolicyID)
	if err != nil || digest != live.PolicyDigest {
		return errors.New("the Allow policy could not be reverified; publication remains held")
	}
	prior := live
	live.AppID, live.Audience = app.ID, app.Audience
	if err := e.store.Update(func(s *store.State) error {
		if s.Access[live.Hostname] != prior {
			return errors.New("the Access journal changed while verifying")
		}
		s.Access[live.Hostname] = live
		return nil
	}); err != nil {
		return err
	}
	if err := e.publishAccess(ctx, live); err != nil {
		return err
	}
	return e.store.Update(func(s *store.State) error {
		if s.Access[live.Hostname] != live {
			return errors.New("the Access journal changed while finalizing")
		}
		live.Published = true
		s.Access[live.Hostname] = live
		if !slices.Contains(s.Managed, live.Hostname) {
			s.TrackManaged(append(s.Managed, live.Hostname), e.now())
		}
		return nil
	})
}

// publishAccess changes only the reviewed exact hostname. It never runs a
// general sync or alters any existing DNS record, policy, or app.
func (e *Engine) publishAccess(ctx context.Context, a store.AccessEnrollment) error {
	current, err := e.cf.Ingress(ctx)
	if err != nil {
		return err
	}
	if err := checkIngress(current); err != nil {
		return err
	}
	if accessRouteCollision(current, a, true) {
		return errors.New("another tunnel route covers the hostname; no DNS was changed")
	}
	if !slices.ContainsFunc(current, func(r cloudflare.IngressRule) bool { return r.Hostname == a.Hostname }) {
		rule := cloudflare.IngressRule{Hostname: a.Hostname, Service: a.Service,
			OriginRequest: &cloudflare.OriginRequest{Access: accessOrigin(a)}}
		next := slices.Clone(current)
		if len(next) == 0 {
			next = append(next, cloudflare.IngressRule{Service: "http_status:404"})
		}
		next = slices.Insert(next, len(next)-1, rule)
		if err := e.cf.SetIngress(ctx, current, next); err != nil {
			return err
		}
	}
	got, err := e.cf.Ingress(ctx)
	if err != nil || accessRouteCollision(got, a, true) || !slices.ContainsFunc(got, func(r cloudflare.IngressRule) bool {
		return r.Hostname == a.Hostname && matchesAccessOrigin(r, a)
	}) {
		return errors.New("the connector JWT gate was not verified; DNS was not changed")
	}
	covered, err := e.access.CoveringAccessApps(ctx, a.ZoneID, a.Hostname)
	if err != nil || len(covered) != 1 || covered[0].ID != a.AppID || !covered[0].Exact(a.Hostname, a.Marker) {
		return errors.New("the Access application scope changed; DNS was not changed")
	}
	app, err := e.access.VerifyAccessApp(ctx, a.AppID, a.Hostname, a.Marker, a.PolicyID)
	if err != nil || app.Audience != a.Audience {
		return errors.New("the Access application could not be reverified; DNS was not changed")
	}
	_, digest, err := e.access.ReviewAllowPolicy(ctx, a.PolicyID)
	if err != nil || digest != a.PolicyDigest {
		return errors.New("the Allow policy changed after preparing ingress; DNS was not changed")
	}
	records, err := e.cf.DNSRecords(ctx, a.ZoneID)
	if err != nil {
		return err
	}
	zone, ok := e.cfg.ZoneFor(a.Hostname)
	if !ok || zone.ID != a.ZoneID {
		return errors.New("DNS scope changed; no DNS was changed")
	}
	target := e.cfg.TunnelTarget()
	changes := planProtectedDNS(zone, a.Hostname, target, records)
	if len(changes) == 0 {
		return nil
	}
	if changes[0].Action != "create" {
		return errors.New("existing DNS was preserved; the hostname remains held")
	}
	proxy := true
	_, createErr := e.cf.CreateDNS(ctx, a.ZoneID, cloudflare.DNSRecord{
		Name: a.Hostname, Type: "CNAME", Content: target, Proxied: &proxy, TTL: 1,
		Comment: "Managed by pangolin-cloudflare-tunnel (Access)",
	})
	records, err = e.cf.DNSRecords(ctx, a.ZoneID)
	if err == nil && len(planProtectedDNS(zone, a.Hostname, target, records)) == 0 {
		return nil
	}
	if createErr != nil {
		return fmt.Errorf("protected DNS was not verified: %w", createErr)
	}
	return errors.New("protected DNS was not verified; preview again to resume")
}

// checkAccessBindings ensures a journal entry still applies to its original
// Cloudflare account, tunnel, zone, and team before any write is planned.
func (e *Engine) checkAccessBindings(st store.State) error {
	for _, name := range slices.Sorted(maps.Keys(st.Access)) {
		a := st.Access[name]
		zone, ok := e.cfg.ZoneFor(a.Hostname)
		if !ok || zone.ID != a.ZoneID {
			return accessVerificationFailure("the configured DNS zone for %s changed; protected routes were left untouched", name)
		}
		if !e.AccessAvailable() || a.Team != e.cfg.AccessTeam || a.TunnelID != e.cfg.CloudflareTunnelID ||
			a.AccountID != e.cfg.CloudflareAccountID || (a.Published && !a.Ready()) {
			return accessVerificationFailure("the Cloudflare Access settings for %s changed; protected routes were left untouched", name)
		}
	}
	return nil
}

func checkAccessDiscovery(hosts []Host) error {
	for _, h := range hosts {
		if h.accessOverlap != "" {
			return accessVerificationFailure("discovered hostname %s overlaps Access reservation %s; nothing was written", h.Hostname, h.accessOverlap)
		}
	}
	return nil
}

func checkAccessIngress(st store.State, rules []cloudflare.IngressRule) error {
	for _, name := range slices.Sorted(maps.Keys(st.Access)) {
		a := st.Access[name]
		if accessRouteCollision(rules, a, a.Ready()) {
			return accessVerificationFailure("unverified tunnel route overlaps protected hostname %s; nothing was written", name)
		}
		if a.Published && !slices.ContainsFunc(rules, func(r cloudflare.IngressRule) bool {
			return r.Hostname == a.Hostname && matchesAccessOrigin(r, a)
		}) {
			return accessVerificationFailure("the connector JWT gate for %s could not be verified; nothing was written", name)
		}
	}
	return nil
}

func (e *Engine) verifyAccessPlan(ctx context.Context, st store.State, current []cloudflare.IngressRule) error {
	if err := e.checkAccessBindings(st); err != nil {
		return err
	}
	if err := checkAccessIngress(st, current); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for _, name := range slices.Sorted(maps.Keys(st.Access)) {
		a := st.Access[name]
		if !a.Published {
			continue
		}
		apps, err := e.access.CoveringAccessApps(ctx, a.ZoneID, a.Hostname)
		if err != nil || len(apps) != 1 || apps[0].ID != a.AppID || !apps[0].Exact(a.Hostname, a.Marker) {
			return accessVerificationFailure("the Access scope for %s could not be verified; nothing was written", a.Hostname)
		}
		app, err := e.access.VerifyAccessApp(ctx, a.AppID, a.Hostname, a.Marker, a.PolicyID)
		if err != nil || app.Audience != a.Audience {
			return accessVerificationFailure("the Access enforcement for %s could not be verified; nothing was written", a.Hostname)
		}
		_, digest, err := e.access.ReviewAllowPolicy(ctx, a.PolicyID)
		if err != nil || digest != a.PolicyDigest {
			return accessVerificationFailure("reviewed Access policy for %s changed; nothing was written", a.Hostname)
		}
	}
	return nil
}

// setAccessObservation affects only already-published Access rows. Pending
// entries still use their separate publication-hold reason.
func setAccessObservation(hosts []Host, st store.State, verified bool, issue string) {
	for i := range hosts {
		h := &hosts[i]
		if a, ok := st.Access[h.Hostname]; h.AccessManaged && ok && a.Published {
			h.AccessVerified, h.AccessIssue = verified, issue
		}
	}
}

// refreshAccessObservation verifies current ingress and Access without
// writing anything. It can run while paused or periodic sync is disabled.
func (e *Engine) refreshAccessObservation(ctx context.Context, st store.State) error {
	current, err := e.cf.Ingress(ctx)
	if err != nil {
		return errors.New("current tunnel ingress could not be read")
	}
	if err := checkIngress(current); err != nil {
		return errors.New("current tunnel ingress could not be verified")
	}
	return e.verifyAccessPlan(ctx, st, current)
}

func accessIssue(err error) string {
	if err == nil {
		return ""
	}
	// Only Access checks supply their own display-safe diagnostic. Other
	// planning errors may contain provider or transport details.
	var diagnostic *accessVerificationError
	if errors.As(err, &diagnostic) {
		return diagnostic.Error()
	}
	return "Cloudflare Access enforcement could not be verified; see Activity for the sync result"
}

type accessVerificationError struct{ message string }

func (e *accessVerificationError) Error() string { return e.message }

func accessVerificationFailure(format string, args ...any) error {
	return &accessVerificationError{message: fmt.Sprintf(format, args...)}
}
