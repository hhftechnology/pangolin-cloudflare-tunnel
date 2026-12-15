package reconcile

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

const (
	AccessUnpublish  = "unpublish"
	AccessMakePublic = "make-public"
)

type accessRetireProvider interface {
	AccessAppExists(context.Context, string) (bool, error)
	DeleteAccessApp(context.Context, string, string, string, string, string) error
}

// AccessRetirement is a comparable, server-side snapshot of a removal review.
type AccessRetirement struct {
	Hostname string
	Action   string

	enrollment    store.AccessEnrollment
	dnsID         string
	dnsDigest     string
	ingressDigest string
	appPresent    bool
	publicIntent  string
	publicAddRule bool
}

func retirementDigest(val any) (string, error) {
	buf, err := json.Marshal(val)
	if err != nil {
		return "", fmt.Errorf("fingerprint Access retirement: %w", err)
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:]), nil
}

func (e *Engine) retirementDNS(ctx context.Context, a store.AccessEnrollment) (cloudflare.DNSRecord, string, error) {
	recs, err := e.cf.DNSRecords(ctx, a.ZoneID)
	if err != nil {
		return cloudflare.DNSRecord{}, "", fmt.Errorf("verify DNS before Access removal: %w", err)
	}
	var match cloudflare.DNSRecord
	for _, r := range recs {
		if (r.Type != "A" && r.Type != "AAAA" && r.Type != "CNAME") ||
			!cloudflare.AccessOverlap(r.Name, a.Hostname) {
			continue
		}
		ownedComment := r.Comment == "Managed by pangolin-cloudflare-tunnel (Access)"
		if a.OwnedDNSID != "" {
			ownedComment = r.ID == a.OwnedDNSID &&
				(ownedComment || r.Comment == "Managed by pangolin-cloudflare-tunnel")
		}
		if match.ID != "" || r.ID == "" || !ownedComment || config.NormalizeHost(r.Name) != a.Hostname ||
			r.Type != "CNAME" || r.Proxied == nil || !*r.Proxied ||
			!strings.EqualFold(strings.TrimSuffix(r.Content, "."), e.cfg.TunnelTarget()) {
			return cloudflare.DNSRecord{}, "", errors.New("an unowned or overlapping DNS record covers this hostname")
		}
		match = r
	}
	if match.ID == "" {
		return match, "", nil
	}
	digest, err := retirementDigest(match)
	return match, digest, err
}

func (e *Engine) retirementIngress(ctx context.Context, a store.AccessEnrollment) ([]cloudflare.IngressRule, string, error) {
	routes, err := e.cf.Ingress(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("verify tunnel ingress before Access removal: %w", err)
	}
	if err := checkIngress(routes); err != nil {
		return nil, "", err
	}
	if accessRouteCollision(routes, a, true) {
		return nil, "", errors.New("an unowned or overlapping tunnel route covers this hostname")
	}
	for _, route := range routes {
		if route.Hostname == a.Hostname {
			original := protectedIngress(a)
			if !cloudflare.SameIngress([]cloudflare.IngressRule{route}, []cloudflare.IngressRule{original}) {
				return nil, "", errors.New("the managed Access ingress has changed; nothing was removed")
			}
			digest, err := retirementDigest(route)
			return routes, digest, err
		}
	}
	return routes, "", nil
}

// retirementApp verifies both account and legacy zone scope, followed by a
// direct read of the managed application. An empty list alone is insufficient.
func (e *Engine) retirementApp(ctx context.Context, provider accessRetireProvider, a store.AccessEnrollment) (bool, error) {
	apps, err := e.access.CoveringAccessApps(ctx, a.ZoneID, a.Hostname)
	if err != nil {
		return false, fmt.Errorf("check covering Access applications: %w", err)
	}
	if len(apps) == 0 {
		exists, err := provider.AccessAppExists(ctx, a.AppID)
		if err != nil {
			return false, fmt.Errorf("check recorded Access application: %w", err)
		}
		if exists || !a.RetirementAppDeleteAttempted {
			return false, errors.New("the managed Access application could not be verified")
		}
		return false, nil
	}
	if len(apps) != 1 || apps[0].ID != a.AppID || !apps[0].Exact(a.Hostname, a.Marker) || apps[0].Audience != a.Audience {
		return false, errors.New("an unowned or changed Access application covers this hostname")
	}
	app, err := e.access.VerifyAccessApp(ctx, a.AppID, a.Hostname, a.Marker, a.PolicyID)
	if err != nil || app.Audience != a.Audience {
		return false, errors.New("the owned Access application, policy or audience could not be verified")
	}
	_, digest, err := e.access.ReviewAllowPolicy(ctx, a.PolicyID)
	if err != nil || digest != a.PolicyDigest {
		return false, errors.New("the Access policy changed; application removal was refused")
	}
	return true, nil
}

// publicRetirementIntent verifies the normal route we will permit after
// removal. Never substitute a manual rule for a disabled or changed router.
func (e *Engine) publicRetirementIntent(ctx context.Context, st store.State, a store.AccessEnrollment) (string, bool, error) {
	routers, err := e.src.Routers(ctx)
	if err != nil {
		return "", false, fmt.Errorf("check source routing before public publication: %w", err)
	}
	exact := false
	for _, r := range st.Rules {
		if !cloudflare.AccessOverlap(r.Hostname, a.Hostname) {
			continue
		}
		if config.NormalizeHost(r.Hostname) != a.Hostname || exact {
			return "", false, errors.New("an ambiguous dashboard rule covers this hostname")
		}
		exact = true
	}
	matchingRouters, err := publicSourceRouters(routers, a.Hostname)
	if err != nil {
		return "", false, err
	}
	exact = exact || len(matchingRouters) != 0

	wanted := protectedIngress(a)
	if wanted.OriginRequest == nil {
		return "", false, errors.New("the original Access ingress could not be reconstructed")
	}
	origin := *wanted.OriginRequest
	origin.Access = nil
	wanted.OriginRequest = &origin
	if origin.IsZero() {
		wanted.OriginRequest = nil
	}
	delete(st.Access, a.Hostname)
	st.AccessModes[a.Hostname] = "public"
	addRule := !exact
	if addRule {
		if a.SourceBound {
			return "", false, errors.New("the original source is missing; no public route can be approved")
		}
		st.Rules = append(st.Rules, retirementPublicRule(a, "retirement-preview"))
	}
	hosts, routes := Desired(e.cfg, e.cfg.RouterSource(), routers, st)
	for _, route := range routes {
		if route.Hostname != "" && route.Hostname != a.Hostname && cloudflare.AccessOverlap(route.Hostname, a.Hostname) {
			return "", false, errors.New("another desired route overlaps the hostname")
		}
	}
	for _, route := range routes {
		if route.Hostname == a.Hostname && cloudflare.SameIngress([]cloudflare.IngressRule{route}, []cloudflare.IngressRule{wanted}) {
			for _, host := range hosts {
				if host.Hostname == a.Hostname && host.Status == StatusPublished {
					digest, err := publicIntentDigest(route, host.Source, matchingRouters)
					return digest, addRule, err
				}
			}
		}
	}
	return "", false, errors.New("the public route no longer matches the reviewed protected origin")
}

func publicSourceRouters(routers []traefik.Router, hostname string) ([]traefik.Router, error) {
	var matchingRouters []traefik.Router
	for _, router := range routers {
		parsed, err := traefik.ParseRule(router.Rule)
		if err != nil || parsed.Pattern {
			return nil, errors.New("a source router has unreadable hostname coverage")
		}
		matches := false
		for _, host := range parsed.Hosts {
			if !cloudflare.AccessOverlap(host, hostname) {
				continue
			}
			if host != hostname {
				return nil, errors.New("an overlapping source router covers this hostname")
			}
			matches = true
		}
		if matches {
			matchingRouters = append(matchingRouters, router)
		}
	}
	slices.SortFunc(matchingRouters, func(a, b traefik.Router) int { return cmp.Compare(a.Name, b.Name) })
	for i := 1; i < len(matchingRouters); i++ {
		if matchingRouters[i-1].Name == matchingRouters[i].Name {
			return nil, errors.New("duplicate source router identifiers cover this hostname")
		}
	}

	return matchingRouters, nil
}

func publicIntentDigest(route cloudflare.IngressRule, source string, routers []traefik.Router) (string, error) {
	return retirementDigest(struct {
		Route   cloudflare.IngressRule
		Source  string
		Routers []traefik.Router
	}{route, source, routers})
}

func retirementPublicRule(a store.AccessEnrollment, id string) store.Rule {
	rule := store.Rule{ID: id, Hostname: a.Hostname, Service: a.Service}
	if a.CustomOriginJSON != "" {
		// The stored DTO is validated when opened and is used only if the
		// reconstructed ordinary route matches the verified protected origin.
		if json.Unmarshal([]byte(a.CustomOriginJSON), &rule.OriginOptions) != nil {
			return store.Rule{ID: id, Hostname: a.Hostname, Disabled: true}
		}
	}
	origin := protectedIngress(a).OriginRequest
	rule.NoTLSVerify = origin != nil && origin.NoTLSVerify != nil && *origin.NoTLSVerify
	rule.HTTP2Origin = origin != nil && origin.HTTP2Origin != nil && *origin.HTTP2Origin
	return rule
}

// PreviewAccessRetirement is read-only; its server caller must hold Exclusive.
func (e *Engine) PreviewAccessRetirement(ctx context.Context, hostname, action string) (AccessRetirement, error) {
	var out AccessRetirement
	provider, capable := e.access.(accessRetireProvider)
	if !capable || !e.AccessAvailable() || e.cfg.DryRun || !validRetirementAction(action) {
		return out, errors.New("the Cloudflare Access retirement is not enabled for this action")
	}
	if config.NormalizeHost(hostname) != hostname || !config.ValidPublicName(hostname) || strings.Contains(hostname, "*") {
		return out, errors.New("choose an exact hostname managed by Cloudflare Access")
	}
	st := e.store.Snapshot()
	if st.Paused {
		return out, ErrPaused
	}
	a, ok := st.Access[hostname]
	zone, zoneOK := e.cfg.ZoneFor(hostname)
	if !ok || !a.Published || !a.Attempted || !a.Ready() || a.Hostname != hostname ||
		!zoneOK || zone.ID != a.ZoneID || a.AccountID != e.cfg.CloudflareAccountID ||
		a.TunnelID != e.cfg.CloudflareTunnelID || a.Team != e.cfg.AccessTeam {
		return out, errors.New("the published Access application does not belong to this profile")
	}
	if a.Retirement != "" && a.Retirement != action && action != AccessUnpublish {
		return out, errors.New("finish the outstanding Access retirement before changing its action")
	}
	record, dnsDigest, err := e.retirementDNS(ctx, a)
	if err != nil {
		return out, err
	}
	_, ingressDigest, err := e.retirementIngress(ctx, a)
	if err != nil {
		return out, err
	}
	if a.Retirement != "" && ((record.ID != "" && (record.ID != a.RetirementDNSID || dnsDigest != a.RetirementDNSDigest)) ||
		(ingressDigest != "" && ingressDigest != a.RetirementIngressDigest)) {
		return out, errors.New("the DNS or ingress changed after retirement started; nothing was removed")
	}
	appPresent, err := e.retirementApp(ctx, provider, a)
	if err != nil {
		return out, err
	}
	if a.RetirementAppDeleteAttempted && (record.ID != "" || ingressDigest != "") {
		return out, errors.New("a route reappeared after Access application removal; publication is held")
	}
	out = AccessRetirement{
		Hostname: hostname, Action: action, enrollment: a, dnsID: record.ID, dnsDigest: dnsDigest,
		ingressDigest: ingressDigest, appPresent: appPresent,
	}
	if action == AccessMakePublic {
		out.publicIntent, out.publicAddRule, err = e.publicRetirementIntent(ctx, st, a)
		if err != nil {
			return AccessRetirement{}, err
		}
	}
	return out, nil
}

func validRetirementAction(action string) bool {
	return action == AccessUnpublish || action == AccessMakePublic
}

func (e *Engine) saveRetirement(prior, next store.AccessEnrollment) error {
	return e.store.Update(func(st *store.State) error {
		if st.Paused {
			return ErrPaused
		}
		if st.Access[prior.Hostname] != prior {
			return errors.New("the Access retirement journal changed; review it again")
		}
		st.Access[prior.Hostname] = next
		return nil
	})
}

// ApplyAccessRetirement confirms only the specific reviewed action, and is
// deliberately not invoked by scheduled sync. Its caller holds Exclusive.
func (e *Engine) ApplyAccessRetirement(ctx context.Context, expected AccessRetirement) error {
	live, err := e.PreviewAccessRetirement(ctx, expected.Hostname, expected.Action)
	if err != nil {
		return err
	}
	if live != expected {
		return errors.New("the Access retirement review is stale; preview again")
	}
	provider, ok := e.access.(accessRetireProvider)
	if !ok {
		return errors.New("the Cloudflare Access removal is unavailable")
	}
	a := live.enrollment
	if a.Retirement != live.Action {
		next := a
		if a.Retirement == "" {
			next.RetirementDNSID, next.RetirementDNSDigest, next.RetirementIngressDigest = live.dnsID, live.dnsDigest, live.ingressDigest
		}
		next.Retirement = live.Action
		if err := e.saveRetirement(a, next); err != nil {
			return err
		}
		a = next
	}
	if err := e.withdrawRetirementRoutes(ctx, a, live); err != nil {
		return err
	}
	appPresent, err := e.retirementApp(ctx, provider, a)
	if err != nil {
		return err
	}
	if appPresent {
		if !a.RetirementAppDeleteAttempted {
			next := a
			next.RetirementAppDeleteAttempted = true
			if err := e.saveRetirement(a, next); err != nil {
				return err
			}
			a = next
		}
		if err := e.verifyRetirementRoutesAbsent(ctx, a); err != nil {
			return err
		}
		deleteErr := provider.DeleteAccessApp(ctx, a.AppID, a.Hostname, a.Marker, a.PolicyID, a.Audience)
		present, readErr := e.retirementApp(ctx, provider, a)
		if readErr != nil || present {
			if deleteErr != nil {
				return fmt.Errorf("the Access application removal was not verified; the hostname remains held: %w", deleteErr)
			}
			return errors.New("the Access application removal was not verified; the hostname remains held")
		}
	}
	if err := e.verifyRetirementRoutesAbsent(ctx, a); err != nil {
		return err
	}
	if live.Action == AccessMakePublic {
		intent, add, err := e.publicRetirementIntent(ctx, e.store.Snapshot(), a)
		if err != nil || intent != live.publicIntent || add != live.publicAddRule {
			return errors.New("the public route changed while Access was removed; the hostname remains held")
		}
	}
	if err := e.store.Update(func(st *store.State) error {
		if st.Paused {
			return ErrPaused
		}
		if st.Access[a.Hostname] != a {
			return errors.New("the Access retirement journal changed during finalization")
		}
		delete(st.Access, a.Hostname)
		if live.Action == AccessMakePublic {
			st.AccessModes[a.Hostname] = "public"
			st.AccessPublicRoutes[a.Hostname] = live.publicIntent
			if live.publicAddRule {
				rule := retirementPublicRule(a, store.NewID())
				rule.CreatedAt = e.now().UTC()
				st.Rules = append(st.Rules, rule)
			}
		} else {
			st.AccessModes[a.Hostname] = "unpublished"
		}
		names := slices.DeleteFunc(slices.Clone(st.Managed), func(name string) bool { return name == a.Hostname })
		st.TrackManaged(names, e.now())
		return nil
	}); err != nil {
		return err
	}
	e.Trigger(TriggerSettings)
	return nil
}

func (e *Engine) withdrawRetirementRoutes(ctx context.Context, a store.AccessEnrollment, live AccessRetirement) error {
	record, dnsDigest, err := e.retirementDNS(ctx, a)
	if err != nil {
		return err
	}
	if record.ID != live.dnsID || dnsDigest != live.dnsDigest {
		return errors.New("the reviewed DNS record changed; nothing was removed")
	}
	if record.ID != "" {
		deleteErr := e.cf.DeleteDNS(ctx, a.ZoneID, record.ID)
		record, _, readErr := e.retirementDNS(ctx, a)
		if readErr != nil || record.ID != "" {
			if deleteErr != nil {
				return fmt.Errorf("DNS removal was not verified; Access protection was not removed: %w", deleteErr)
			}
			return errors.New("DNS removal was not verified; Access protection was not removed")
		}
	}
	routes, ingressDigest, err := e.retirementIngress(ctx, a)
	if err != nil {
		return err
	}
	if ingressDigest != live.ingressDigest {
		return errors.New("the reviewed ingress changed; Access protection was not removed")
	}
	if ingressDigest != "" {
		next := slices.DeleteFunc(slices.Clone(routes), func(rule cloudflare.IngressRule) bool { return rule.Hostname == a.Hostname })
		writeErr := e.cf.SetIngress(ctx, routes, next)
		if err := e.verifyRetirementRoutesAbsent(ctx, a); err != nil {
			if writeErr != nil {
				return fmt.Errorf("ingress removal was not verified; Access protection was not removed: %w", writeErr)
			}
			return err
		}
		return nil
	}
	return e.verifyRetirementRoutesAbsent(ctx, a)
}

func (e *Engine) verifyRetirementRoutesAbsent(ctx context.Context, a store.AccessEnrollment) error {
	record, _, err := e.retirementDNS(ctx, a)
	if err != nil {
		return err
	}
	if record.ID != "" {
		return errors.New("DNS still covers this hostname; Access protection was not removed")
	}
	_, digest, err := e.retirementIngress(ctx, a)
	if err != nil {
		return err
	}
	if digest != "" {
		return errors.New("tunnel ingress still covers this hostname; Access protection was not removed")
	}
	return nil
}
