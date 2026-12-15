package reconcile

import (
	"context"
	"crypto/sha256"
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

// MaxAccessEnrollments bounds full provider verification and persistent
// recovery work per profile; pending reservations consume capacity too.
const MaxAccessEnrollments = 10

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

// protectedIngress preserves the reviewed origin options when adding the gate.
func protectedIngress(a store.AccessEnrollment) cloudflare.IngressRule {
	o := cloudflare.OriginRequest{}
	if a.BaseOriginJSON != "" && json.Unmarshal([]byte(a.BaseOriginJSON), &o) != nil {
		return cloudflare.IngressRule{Hostname: a.Hostname, Service: "http_status:404"}
	}
	o.Access = accessOrigin(a)
	return cloudflare.IngressRule{Hostname: a.Hostname, Service: a.Service, OriginRequest: &o}
}

func matchesAccessOrigin(r cloudflare.IngressRule, a store.AccessEnrollment) bool {
	if r.Path != "" || r.Service != a.Service || r.OriginRequest == nil {
		return false
	}
	var p cloudflare.AccessOrigin
	if json.Unmarshal(r.OriginRequest.Access, &p) != nil || !p.Required || p.TeamName != a.Team ||
		len(p.AUDTag) != 1 || p.AUDTag[0] != a.Audience {
		return false
	}
	if !a.SourceBound && a.BaseOriginJSON == "" {
		return true // preserve compatibility with legacy enrollments and their extra options
	}
	// Match the caller-reviewed options as well as the JWT audience.
	want := protectedIngress(a)
	return want.Service == a.Service && cloudflare.SameIngress([]cloudflare.IngressRule{r}, []cloudflare.IngressRule{want})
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
	if owned > 1 {
		return []DNSChange{{Action: "conflict", ZoneID: zone.ID, Zone: zone.Domain, Name: host, Reason: "multiple DNS records cover this protected hostname"}}
	}
	if owned == 1 {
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
	return e.PreviewAccessWithOrigin(ctx, host, service, policyID, cloudflare.OriginOptions{})
}

// PreviewAccessWithOrigin accepts only the typed editable origin settings;
// neither the caller nor the saved defaults can supply Access/JWT fields.
func (e *Engine) PreviewAccessWithOrigin(ctx context.Context, host, service, policyID string, custom cloudflare.OriginOptions) (store.AccessEnrollment, cloudflare.AllowPolicy, error) {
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
	if mode := st.AccessModes[host]; mode == "unpublished" || mode == "public" {
		return store.AccessEnrollment{}, cloudflare.AllowPolicy{}, errors.New("the hostname has a reviewed publication hold or already-managed route")
	}
	policy, digest, err := e.access.ReviewAllowPolicy(ctx, policyID)
	if err != nil {
		return store.AccessEnrollment{}, policy, err
	}
	a, reserved := st.Access[host]
	if reserved {
		if a.SourceBound || a.Retirement != "" || a.Published || a.PolicyDigest != digest || a.PolicyID != policyID || a.Service != service ||
			a.ZoneID != zone.ID || a.Team != e.cfg.AccessTeam || a.AccountID != e.cfg.CloudflareAccountID || a.TunnelID != e.cfg.CloudflareTunnelID {
			return store.AccessEnrollment{}, policy, errors.New("the hostname already has an Access enrollment with different or published settings")
		}
	} else {
		a = store.AccessEnrollment{Hostname: host, Service: service, PolicyID: policyID, PolicyDigest: digest,
			Marker: "pct-access-" + store.NewID(), Team: e.cfg.AccessTeam, ZoneID: zone.ID, AccountID: e.cfg.CloudflareAccountID, TunnelID: e.cfg.CloudflareTunnelID}
	}
	if reserved && !custom.Empty() {
		raw, err := json.Marshal(custom)
		if err != nil || string(raw) != a.CustomOriginJSON {
			return a, policy, errors.New("the previously reviewed origin options changed")
		}
	}
	if !reserved {
		baseline, captured := st.OriginDefaultSnapshots[host]
		if !captured {
			baseline = st.OriginDefaults
		}
		if !baseline.Empty() {
			if !captured && len(st.OriginDefaultSnapshots) >= maxOriginSnapshots {
				return a, policy, errors.New("the profile's origin-default snapshot limit is reached")
			}
			b, err := json.Marshal(baseline)
			if err != nil {
				return a, policy, fmt.Errorf("review profile origin defaults: %w", err)
			}
			a.OriginSnapshotJSON = string(b)
		}
		if !custom.Empty() {
			b, err := json.Marshal(custom)
			if err != nil {
				return a, policy, fmt.Errorf("review origin overrides: %w", err)
			}
			a.CustomOriginJSON = string(b)
		}
		if effective := baseline.WithOverrides(custom); !effective.Empty() {
			origin := cloudflare.OriginRequest{}
			origin.ApplyOptions(effective)
			b, err := json.Marshal(origin)
			if err != nil {
				return a, policy, fmt.Errorf("review effective origin options: %w", err)
			}
			a.BaseOriginJSON = string(b)
		}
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

// SetDefaultAccess changes only durable intent. Editing the default does not
// convert existing routes or affect individual Access enrollments.
func (e *Engine) SetDefaultAccess(ctx context.Context, policyID string) error {
	if !e.AccessAvailable() || e.cfg.DryRun {
		return errors.New("the Cloudflare Access feature requires a configured token, persistent state and live sync enabled")
	}
	next := store.AccessDefault{}
	previous := e.store.Snapshot()
	if policyID == "" && previous.AccessDefault.PolicyID != "" {
		routers, err := e.src.Routers(ctx)
		if err != nil {
			return errors.New("cannot turn off the default while hostname discovery is unavailable")
		}
		previous.AccessDefault = store.AccessDefault{}
		hosts, _ := Desired(e.cfg, e.cfg.RouterSource(), routers, previous)
		for _, h := range hosts {
			if h.Status == StatusPublished && !h.AccessManaged && previous.AccessModes[h.Hostname] == "" &&
				!slices.Contains(previous.Managed, h.Hostname) {
				return errors.New("turning off the default could publish a held hostname; resolve pending hosts before disabling it")
			}
		}
	}
	if policyID != "" {
		_, digest, err := e.access.ReviewAllowPolicy(ctx, policyID)
		if err != nil {
			return fmt.Errorf("review the default Allow policy: %w", err)
		}
		if digest == "" {
			return errors.New("the default Allow policy could not be verified")
		}
		next = store.AccessDefault{PolicyID: policyID, PolicyDigest: digest}
	}
	if err := e.store.Update(func(st *store.State) error {
		st.AccessDefault = next
		return nil
	}); err != nil {
		return err
	}
	e.accessAutoNext = time.Time{} // caller holds Exclusive
	e.accessAutoAfter = ""
	e.Trigger(TriggerSettings)
	return nil
}

// sourceAccessCandidates gets only the source's normal desired exact-host
// routes, with no automatic-publication gate. It is never itself a write plan.
func (e *Engine) sourceAccessCandidates(routers []traefik.Router, st store.State, host string) (map[string]cloudflare.IngressRule, error) {
	for _, router := range routers {
		if !router.Enabled() || !router.OnEntrypoint(e.cfg.TraefikEntrypoints) {
			continue
		}
		parsed, err := traefik.ParseRule(router.Rule)
		if err != nil || parsed.Pattern {
			return nil, errors.New("cannot verify whole-host Access while the scope of an existing router is unclear")
		}
		for _, name := range parsed.Hosts {
			if host != "" && name != host && cloudflare.AccessOverlap(name, host) {
				return nil, errors.New("an overlapping source router covers this hostname")
			}
		}
	}
	for _, rule := range st.Rules {
		name := config.NormalizeHost(rule.Hostname)
		if host != "" && !rule.Disabled && name != host && cloudflare.AccessOverlap(name, host) {
			return nil, errors.New("an overlapping dashboard rule covers this hostname")
		}
	}
	st.AccessDefault = store.AccessDefault{}
	st.Access = maps.Clone(st.Access)
	st.AccessModes = maps.Clone(st.AccessModes)
	// An explicit review may override an exclusion but may not republish an
	// unpublished hostname just by changing its protection preference.
	delete(st.Access, host)
	if st.AccessModes[host] == "exclude" {
		delete(st.AccessModes, host)
	}
	_, rules := Desired(e.cfg, e.cfg.RouterSource(), routers, st)
	found := make(map[string]cloudflare.IngressRule)
	for _, r := range rules {
		if !config.ValidPublicName(r.Hostname) || strings.Contains(r.Hostname, "*") || r.Path != "" ||
			!validProtectedOrigin(r.Service) || (r.OriginRequest != nil && len(r.OriginRequest.Access) != 0) {
			continue
		}
		found[r.Hostname] = r
	}
	return found, nil
}

func exactAccessRoute(rules []cloudflare.IngressRule, name string) (*cloudflare.IngressRule, error) {
	if len(rules) > 0 {
		last := rules[len(rules)-1]
		if last.Hostname != "" || last.Path != "" || last.Service != "http_status:404" {
			return nil, errors.New("existing catch-all scope prevents proving Access coverage")
		}
	}
	var exact *cloudflare.IngressRule
	for i := range rules {
		r := &rules[i]
		if r.Hostname == "" {
			if r.Service != "http_status:404" || r.Path != "" {
				return nil, errors.New("existing catch-all scope prevents proving Access coverage")
			}
			continue
		}
		if !cloudflare.AccessOverlap(r.Hostname, name) {
			continue
		}
		if r.Hostname != name || r.Path != "" || exact != nil {
			return nil, errors.New("an existing wildcard, duplicate, or path rule covers this hostname")
		}
		exact = r
	}
	return exact, nil
}

func accessRouteDigest(r cloudflare.IngressRule) string {
	data, err := cloudflare.CanonicalIngress([]cloudflare.IngressRule{r})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func accessDNSMatch(records []cloudflare.DNSRecord, host, target, comment string) (string, error) {
	var found string
	for _, r := range records {
		if !cloudflare.AccessOverlap(r.Name, host) {
			continue
		}
		if found != "" || r.ID == "" || config.NormalizeHost(r.Name) != host || r.Type != "CNAME" ||
			!strings.EqualFold(strings.TrimSuffix(r.Content, "."), target) || r.Proxied == nil || !*r.Proxied ||
			r.Comment != comment {
			return "", errors.New("existing DNS cannot be verified as the single expected managed record")
		}
		found = r.ID
	}
	return found, nil
}

// PreviewManagedAccess reviews an exact existing, app-owned hostname or an
// eligible staged source host that has never been published in this profile.
func (e *Engine) PreviewManagedAccess(ctx context.Context, host, policyID string) (store.AccessEnrollment, cloudflare.AllowPolicy, error) {
	if !e.AccessAvailable() || e.cfg.DryRun {
		return store.AccessEnrollment{}, cloudflare.AllowPolicy{}, errors.New("the Cloudflare Access feature requires persistent state and live sync enabled")
	}
	routers, err := e.src.Routers(ctx)
	if err != nil {
		return store.AccessEnrollment{}, cloudflare.AllowPolicy{}, errors.New("the route source could not be verified")
	}
	return e.previewSourceAccess(ctx, host, policyID, routers)
}

func (e *Engine) previewSourceAccess(ctx context.Context, host, policyID string, routers []traefik.Router) (store.AccessEnrollment, cloudflare.AllowPolicy, error) {
	var a store.AccessEnrollment
	var p cloudflare.AllowPolicy
	zone, ok := e.cfg.ZoneFor(host)
	if !ok || host != config.NormalizeHost(host) || !config.ValidPublicName(host) || strings.Contains(host, "*") {
		return a, p, errors.New("choose an exact hostname in the selected profile")
	}
	st := e.store.Snapshot()
	if st.Paused {
		return a, p, ErrPaused
	}
	live, err := e.cf.Ingress(ctx)
	if err != nil {
		return a, p, err
	}
	exact, err := exactAccessRoute(live, host)
	if err != nil {
		return a, p, err
	}
	var snapshotJSON string
	if _, reserved := st.Access[host]; !reserved && exact == nil {
		staged, err := prepareOriginSnapshots(&st, []Host{{Hostname: host, Status: StatusPublished}}, live)
		if err != nil {
			return a, p, err
		}
		if origin, ok := staged[host]; ok {
			raw, err := json.Marshal(origin)
			if err != nil {
				return a, p, fmt.Errorf("review profile origin defaults: %w", err)
			}
			snapshotJSON = string(raw)
		}
	}

	desired, err := e.sourceAccessCandidates(routers, st, host)
	if err != nil {
		return a, p, err
	}
	rule, ok := desired[host]
	if !ok {
		return a, p, errors.New("this hostname is not an eligible enabled HTTP(S) route in the selected profile")
	}
	options := ""
	if rule.OriginRequest != nil {
		b, err := json.Marshal(rule.OriginRequest)
		if err != nil {
			return a, p, fmt.Errorf("review current origin options: %w", err)
		}
		options = string(b)
	}
	for name := range st.Access {
		if name != host && cloudflare.AccessOverlap(host, name) {
			return a, p, errors.New("another managed Access hostname covers this route")
		}
	}
	records, err := e.cf.DNSRecords(ctx, zone.ID)
	if err != nil {
		return a, p, err
	}
	p, digest, err := e.access.ReviewAllowPolicy(ctx, policyID)
	if err != nil {
		return a, p, err
	}
	prior, reserved := st.Access[host]
	if reserved {
		if !prior.SourceBound || prior.Published || prior.Retirement != "" || prior.PolicyID != policyID ||
			prior.PolicyDigest != digest || prior.Service != rule.Service || prior.BaseOriginJSON != options ||
			prior.ZoneID != zone.ID || prior.Team != e.cfg.AccessTeam || prior.AccountID != e.cfg.CloudflareAccountID ||
			prior.TunnelID != e.cfg.CloudflareTunnelID {
			return a, p, errors.New("the existing Access enrollment no longer matches this route or policy")
		}
		a = prior
	} else {
		a = store.AccessEnrollment{Hostname: host, Service: rule.Service, BaseOriginJSON: options, OriginSnapshotJSON: snapshotJSON, SourceBound: true,
			PolicyID: policyID, PolicyDigest: digest, Marker: "pct-access-" + store.NewID(), Team: e.cfg.AccessTeam,
			ZoneID: zone.ID, AccountID: e.cfg.CloudflareAccountID, TunnelID: e.cfg.CloudflareTunnelID}
		if exact != nil {
			if !slices.Contains(st.Managed, host) || st.ManagedSince[host].IsZero() ||
				!cloudflare.SameIngress([]cloudflare.IngressRule{*exact}, []cloudflare.IngressRule{rule}) {
				return a, p, errors.New("existing ingress is not a verified route owned by this profile")
			}
			a.ReplacesIngress = accessRouteDigest(*exact)
			a.OwnedDNSID, err = accessDNSMatch(records, host, e.cfg.TunnelTarget(), "Managed by pangolin-cloudflare-tunnel")
			if err != nil || a.OwnedDNSID == "" || a.ReplacesIngress == "" {
				return a, p, errors.New("existing route does not have exactly one verified managed DNS record")
			}
		} else if slices.Contains(st.Managed, host) {
			return a, p, errors.New("previously managed ingress is missing; preview after reconciling the route")
		}
	}
	if err := e.checkSourceAccessProvider(a, exact, records); err != nil {
		return a, p, err
	}
	apps, err := e.access.CoveringAccessApps(ctx, zone.ID, host)
	if err != nil {
		return a, p, err
	}
	if len(apps) != 0 && !(reserved && a.Attempted && len(apps) == 1 && apps[0].Exact(host, a.Marker)) {
		return a, p, errors.New("an existing Access application covers this hostname; it was not adopted")
	}
	return a, p, nil
}

func (e *Engine) checkSourceAccessProvider(a store.AccessEnrollment, exact *cloudflare.IngressRule, records []cloudflare.DNSRecord) error {
	if a.ReplacesIngress != "" {
		id, err := accessDNSMatch(records, a.Hostname, e.cfg.TunnelTarget(), "Managed by pangolin-cloudflare-tunnel")
		if err != nil || a.OwnedDNSID == "" || a.OwnedDNSID != id || exact == nil ||
			(accessRouteDigest(*exact) != a.ReplacesIngress && !(a.Ready() && matchesAccessOrigin(*exact, a))) {
			return errors.New("the reviewed managed ingress or DNS changed; Access conversion was held")
		}
		return nil
	}
	if exact != nil && !(a.Ready() && matchesAccessOrigin(*exact, a)) {
		return errors.New("an unreviewed tunnel route covers this hostname")
	}
	id, err := accessDNSMatch(records, a.Hostname, e.cfg.TunnelTarget(), "Managed by pangolin-cloudflare-tunnel (Access)")
	if err != nil || (!a.Ready() && id != "") {
		return errors.New("an unreviewed DNS record covers this hostname")
	}
	return nil
}

// ApplyAccess journals intent before POST and never retries an ambiguous create
// without a verified exact-host application and matching operation marker.
func (e *Engine) ApplyAccess(ctx context.Context, expected store.AccessEnrollment) error {
	return e.applyReviewedAccess(ctx, expected, false)
}

func (e *Engine) applyReviewedAccess(ctx context.Context, expected store.AccessEnrollment, auto bool) error {
	var live store.AccessEnrollment
	var err error
	if expected.SourceBound {
		live, _, err = e.PreviewManagedAccess(ctx, expected.Hostname, expected.PolicyID)
	} else {
		var opts cloudflare.OriginOptions
		if expected.CustomOriginJSON != "" {
			if json.Unmarshal([]byte(expected.CustomOriginJSON), &opts) != nil {
				return errors.New("the reviewed origin overrides could not be read")
			}
		}
		live, _, err = e.PreviewAccessWithOrigin(ctx, expected.Hostname, expected.Service, expected.PolicyID, opts)
	}
	if err != nil {
		return err
	}
	// A fresh recheck minted a new marker before any journal exists.
	st := e.store.Snapshot()
	if !live.Attempted && st.Access[live.Hostname].Marker == "" {
		live.Marker = expected.Marker
		if auto {
			live.Automatic = true
		}
	}
	if auto && (!live.Automatic || live.ReplacesIngress != "" || st.AccessModes[live.Hostname] != "" ||
		st.AccessDefault.PolicyID != live.PolicyID || st.AccessDefault.PolicyDigest != live.PolicyDigest) {
		return errors.New("the selected default or hostname mode changed; the hostname remains held")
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
			} else if len(s.Access) >= MaxAccessEnrollments {
				return errors.New("the Access enrollment limit has been reached")
			}
			for _, r := range s.Rules {
				if cloudflare.AccessOverlap(r.Hostname, live.Hostname) && (!live.SourceBound || config.NormalizeHost(r.Hostname) != live.Hostname) {
					return errors.New("a dashboard rule appeared during the review")
				}
			}
			if live.OriginSnapshotJSON != "" {
				var defaults cloudflare.OriginOptions
				if err := json.Unmarshal([]byte(live.OriginSnapshotJSON), &defaults); err != nil || defaults.Empty() {
					return errors.New("reviewed Access origin defaults could not be recovered")
				}
				if existing, ok := s.OriginDefaultSnapshots[live.Hostname]; ok {
					raw, err := json.Marshal(existing)
					if err != nil || string(raw) != live.OriginSnapshotJSON {
						return errors.New("hostname origin defaults changed since reviewing Access")
					}
				} else {
					if len(s.OriginDefaultSnapshots) >= maxOriginSnapshots {
						return errors.New("the profile's origin-default snapshot limit is reached")
					}
					s.OriginDefaultSnapshots[live.Hostname] = defaults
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
						return fmt.Errorf("the Access creation was rejected; %s. Review again to retry: %w", incompleteAccessState(live), err)
					}
				}
			}
			return fmt.Errorf("the Access creation was not confirmed; %s. Preview again to check provider state", incompleteAccessState(live))
		}
	}
	apps, err := e.access.CoveringAccessApps(ctx, live.ZoneID, live.Hostname)
	if err != nil {
		return err
	}
	if len(apps) != 1 || !apps[0].Exact(live.Hostname, live.Marker) {
		return fmt.Errorf("the Access application is not yet verified; %s. No duplicate creation was attempted", incompleteAccessState(live))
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
		if mode := s.AccessModes[live.Hostname]; mode == "exclude" || mode == "public" {
			delete(s.AccessModes, live.Hostname)
			delete(s.AccessPublicRoutes, live.Hostname)
		}
		if !slices.Contains(s.Managed, live.Hostname) {
			s.TrackManaged(append(s.Managed, live.Hostname), e.now())
		}
		return nil
	})
}

func incompleteAccessState(a store.AccessEnrollment) string {
	if a.ReplacesIngress != "" {
		return "the conversion is incomplete and the previously public route may still be reachable"
	}
	return "the hostname remains held"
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
	exact, err := exactAccessRoute(current, a.Hostname)
	if err != nil {
		return err
	}
	if a.SourceBound {
		records, err := e.cf.DNSRecords(ctx, a.ZoneID)
		if err != nil {
			return err
		}
		if err := e.checkSourceAccessProvider(a, exact, records); err != nil {
			return err
		}
	} else if accessRouteCollision(current, a, true) {
		return errors.New("another tunnel route covers the hostname; no DNS was changed")
	}
	if exact == nil || !matchesAccessOrigin(*exact, a) {
		rule := protectedIngress(a)
		if !matchesAccessOrigin(rule, a) {
			return errors.New("the reviewed origin options could not be verified")
		}
		next := slices.Clone(current)
		if exact != nil {
			for i := range current {
				if &current[i] == exact {
					next[i] = rule
					break
				}
			}
		} else {
			if len(next) == 0 {
				next = append(next, cloudflare.IngressRule{Service: "http_status:404"})
			}
			next = slices.Insert(next, len(next)-1, rule)
		}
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
	if a.ReplacesIngress != "" {
		id, err := accessDNSMatch(records, a.Hostname, target, "Managed by pangolin-cloudflare-tunnel")
		if err != nil || id != a.OwnedDNSID {
			return errors.New("reviewed managed DNS changed; existing DNS was not modified")
		}
		return nil // no DNS mutation is needed for in-place managed conversion
	}
	if a.SourceBound {
		if _, err := accessDNSMatch(records, a.Hostname, target, "Managed by pangolin-cloudflare-tunnel (Access)"); err != nil {
			return err
		}
	}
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
		if !a.SourceBound {
			return nil
		}
		id, ownerErr := accessDNSMatch(records, a.Hostname, target, "Managed by pangolin-cloudflare-tunnel (Access)")
		if ownerErr == nil && id != "" {
			return nil
		}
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
	for _, name := range slices.Sorted(maps.Keys(st.Access)) {
		a := st.Access[name]
		if a.Retirement != "" || (a.ReplacesIngress != "" && !a.Published) {
			return accessVerificationFailure("the reviewed Access change for %s is incomplete; resume it before normal writes", name)
		}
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

const (
	automaticAccessInterval = 30 * time.Second
	automaticAccessBatch    = 2
	automaticAccessBudget   = 20 * time.Second
)

// automaticAccess runs inside the profile's sync lock. Advancement is bounded
// and round-robin so one pending hostname cannot starve the others.
func (e *Engine) automaticAccess(ctx context.Context, routers []traefik.Router) {
	st := e.store.Snapshot()
	if st.Paused || e.cfg.DryRun || !e.AccessAvailable() || st.AccessDefault.PolicyID == "" ||
		e.now().Before(e.accessAutoNext) {
		return
	}
	e.accessAutoNext = e.now().Add(automaticAccessInterval)
	for _, a := range st.Access {
		if a.Retirement != "" || (a.ReplacesIngress != "" && !a.Published) {
			return // no provider writes alongside an unresolved transaction
		}
	}
	if err := e.checkSourceAccessDiscovery(st, routers); err != nil {
		return
	}
	rules, err := e.sourceAccessCandidates(routers, st, "")
	if err != nil {
		return // displayed as held by the ordinary read-only preview
	}
	names := make(map[string]bool)
	for name := range rules {
		if st.AccessModes[name] == "" && !slices.Contains(st.Managed, name) {
			names[name] = len(st.Access) < MaxAccessEnrollments
		}
	}
	for name, a := range st.Access {
		names[name] = st.AccessModes[name] == "" && a.Automatic && a.SourceBound && !a.Published &&
			a.Retirement == "" && a.ReplacesIngress == "" && a.PolicyID == st.AccessDefault.PolicyID &&
			a.PolicyDigest == st.AccessDefault.PolicyDigest
	}
	ordered := slices.Sorted(maps.Keys(names))
	ordered = slices.DeleteFunc(ordered, func(n string) bool { return !names[n] })
	if len(ordered) == 0 {
		return
	}
	at, _ := slices.BinarySearch(ordered, e.accessAutoAfter)
	if at < len(ordered) && ordered[at] == e.accessAutoAfter {
		at++
	}
	ordered = slices.Concat(ordered[at:], ordered[:at])
	if len(ordered) > automaticAccessBatch {
		ordered = ordered[:automaticAccessBatch]
	}
	ctx, cancel := context.WithTimeout(ctx, automaticAccessBudget)
	defer cancel()
	run := store.Run{ID: store.NewID(), Trigger: "access-auto", StartedAt: e.now().UTC()}
	for _, name := range ordered {
		if ctx.Err() != nil || e.store.Snapshot().Paused {
			break
		}
		e.accessAutoAfter = name
		op := store.Operation{Kind: "access", Action: "protect", Target: name, Result: "success"}
		v, _, err := e.previewSourceAccess(ctx, name, st.AccessDefault.PolicyID, routers)
		if err == nil {
			v.Automatic = true
			if v.ReplacesIngress != "" {
				err = errors.New("automatic Access cannot convert existing ingress")
			} else {
				err = e.applyReviewedAccess(ctx, v, true)
			}
		}
		if err != nil {
			op.Result, op.Error = "failed", "Access could not be verified; the hostname remains held. Review the hostname in Services."
		}
		if op.Result != "failed" || !recentAutoFailure(st.History, name, e.now()) {
			run.Operations = append(run.Operations, op)
		}
	}
	if len(run.Operations) != 0 {
		run.FinishedAt = e.now().UTC()
		run.Result = result(run.Operations)
		e.record(run)
	}
}

func recentAutoFailure(history []store.Run, hostname string, now time.Time) bool {
	for _, prior := range history {
		if prior.Trigger != "access-auto" || now.Sub(prior.FinishedAt) > 5*time.Minute {
			continue
		}
		for _, op := range prior.Operations {
			if op.Target == hostname {
				return op.Result == "failed"
			}
		}
	}
	return false
}

// withholdUnprotectedDNS keeps an older managed ingress from turning public
// through a new or replacement DNS record after auto-protect is enabled.
func withholdUnprotectedDNS(st store.State, hosts []Host, changes []DNSChange) []DNSChange {
	managed := managedHostSet(st.Managed)
	index := make(map[string]int, len(hosts))
	for i, h := range hosts {
		index[h.Hostname] = i
	}
	out := changes[:0]
	for _, c := range changes {
		if c.Action == "delete" {
			// Under the automatic Access rollout, cleanup cannot delete a
			// foreign record merely because its CNAME points at this tunnel.
			if managed[c.Name] && c.base.Comment == "Managed by pangolin-cloudflare-tunnel" {
				out = append(out, c)
			}
			continue
		}
		if i, ok := index[c.Name]; ok && !hosts[i].AccessManaged && st.AccessModes[c.Name] == "" && c.Action != "conflict" {
			hosts[i].DNS = DNSConflict
			c.Action = "conflict"
			c.Reason = "Access is required before publishing or changing DNS for this hostname"
		}
		out = append(out, c)
	}
	return out
}

// checkSourceAccessDiscovery never lets a rediscovered or changed route silently
// replace the signed and fingerprinted service of a source-bound enrollment.
func (e *Engine) checkSourceAccessDiscovery(st store.State, routers []traefik.Router) error {
	for _, name := range slices.Sorted(maps.Keys(st.Access)) {
		a := st.Access[name]
		if !a.SourceBound || !a.Published || a.Retirement != "" {
			continue
		}
		routes, err := e.sourceAccessCandidates(routers, st, name)
		rule, ok := routes[name]
		if err == nil && ok && rule.Service == a.Service {
			opts := ""
			if rule.OriginRequest != nil {
				b, err := json.Marshal(rule.OriginRequest)
				if err != nil {
					return fmt.Errorf("encode origin options: %w", err)
				}
				opts = string(b)
			}
			if opts == a.BaseOriginJSON {
				continue
			}
		}
		return accessVerificationFailure("the reviewed source for %s changed; existing Access was left in place", name)
	}
	return nil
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
