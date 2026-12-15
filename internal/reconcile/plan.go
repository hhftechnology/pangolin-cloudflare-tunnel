// Package reconcile turns Traefik routers and dashboard settings into a
// Cloudflare tunnel ingress list and DNS records, and applies the difference.
package reconcile

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

// Host statuses.
const (
	StatusPublished      = "published"
	StatusDisabled       = "disabled"
	StatusIgnored        = "ignored"
	StatusTLSSkipped     = "tls-skipped"
	StatusNoZone         = "no-zone"
	StatusEntrypoint     = "other-entrypoint"
	StatusRouterDisabled = "router-disabled"
	StatusPattern        = "pattern-rule"
	StatusInvalid        = "invalid"
	StatusShadowed       = "shadowed"
	// StatusRemoving is a hostname that is still on the tunnel although no
	// router publishes it any more, such as while syncing is paused.
	StatusRemoving = "removing"
)

// Route states of a hostname on the tunnel.
const (
	RouteLive     = "live"
	RoutePending  = "pending"
	RouteRemoving = "removing"
	RouteFailed   = "failed"
)

// DNS states of a published host.
const (
	DNSOK       = "ok"
	DNSCreate   = "create"
	DNSUpdate   = "update"
	DNSConflict = "conflict"
	DNSUnknown  = "unknown"
	DNSError    = "error"
)

// Host is one hostname found in Traefik or added in the dashboard.
type Host struct {
	Hostname    string   `json:"hostname"`
	Source      string   `json:"source"`
	Routers     []string `json:"routers,omitempty"`
	RuleID      string   `json:"ruleId,omitempty"`
	Service     string   `json:"service"`
	Zone        string   `json:"zone,omitempty"`
	ZoneID      string   `json:"zoneId,omitempty"`
	Status      string   `json:"status"`
	Reason      string   `json:"reason,omitempty"`
	NoTLSVerify bool     `json:"noTLSVerify"`
	HTTP2Origin bool     `json:"http2Origin"`
	// Protected is set when Pangolin's auth check (badger) is on every
	// router that serves the hostname, and ProtectedPartly when it is on
	// some of them only, such as a public path beside a protected one.
	Protected       bool `json:"protected"`
	ProtectedPartly bool `json:"protectedPartly"`
	// Route says whether the tunnel already has this hostname's route:
	// live, pending (the next sync adds it), removing (still on the tunnel,
	// the next sync removes it) or failed (the last write did not land).
	Route string `json:"route,omitempty"`
	// PangolinUI marks Pangolin's own dashboard and API.
	PangolinUI        bool   `json:"pangolinUI"`
	AccessRetirement  string `json:"accessRetirement,omitempty"`
	AccessSourceBound bool   `json:"accessSourceBound,omitempty"`
	AccessAutomatic   bool   `json:"accessAutomatic,omitempty"`
	AccessManaged     bool   `json:"accessManaged,omitempty"`
	AccessVerified    bool   `json:"accessVerified,omitempty"`
	AccessIssue       string `json:"accessIssue,omitempty"`
	accessPublic      bool
	accessOverlap     string                   // overlapping reservation detected in router discovery
	AccessPolicyID    string                   `json:"accessPolicyId,omitempty"`
	Override          *store.HostOverride      `json:"override,omitempty"`
	DNS               string                   `json:"dns,omitempty"`
	Path              string                   `json:"path,omitempty"`
	OriginOptions     cloudflare.OriginOptions `json:"originOptions,omitzero"`
	OriginDefaults    cloudflare.OriginOptions `json:"originDefaults,omitzero"`
}

// DNSChange is one planned DNS change.
type DNSChange struct {
	Action   string `json:"action"` // create, update, replace, delete, conflict
	ZoneID   string `json:"zoneId"`
	Zone     string `json:"zone,omitempty"`
	Name     string `json:"name"`
	RecordID string `json:"recordId,omitempty"`
	Type     string `json:"type,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// Remove holds, for a replace, the records that share the name with the
	// one being repointed. They are removed first, because a CNAME cannot
	// share its name, and put back if the repoint fails.
	Remove []cloudflare.DNSRecord `json:"remove,omitempty"`
	base   cloudflare.DNSRecord   // original value behind RecordID, for verified mutation
}

// Plan is the difference between the desired and the current state.
type Plan struct {
	Hosts          []Host                   `json:"hosts"`
	Ingress        []cloudflare.IngressRule `json:"ingress"`
	IngressChanged bool                     `json:"ingressChanged"`
	IngressAdded   []string                 `json:"ingressAdded"`
	IngressRemoved []string                 `json:"ingressRemoved"`
	// IngressKept names routes added outside this service. They stay.
	IngressKept []string `json:"ingressKept"`
	// IngressHeld names routes this service published before that a router
	// with an unreadable rule may still need. They stay until it is fixed.
	IngressHeld []string    `json:"ingressHeld"`
	DNS         []DNSChange `json:"dns"`
	Warnings    []string    `json:"warnings"`
	// Unreadable lists the zones whose DNS records could not be read. Their
	// hosts get no DNS changes, and the sync counts as incomplete.
	Unreadable []string `json:"unreadableZones"`

	// desired is the fingerprint of the routes this service manages.
	desired string
	// current is the tunnel's ingress list the plan was made from.
	current         []cloudflare.IngressRule
	advancedEdit    bool
	originReceipts  map[string]store.RouteReceipt
	originSnapshots map[string]cloudflare.OriginOptions
	// managed identifies the hostnames owned by the service after this plan.
	managed []string
	// priorManaged is the observed set before the plan is applied.
	priorManaged []string
}

// Changes counts the changes the plan would make.
func (p Plan) Changes() int {
	n := 0
	if p.IngressChanged {
		n++
	}
	for _, c := range p.DNS {
		if c.Action != "conflict" {
			n++
		}
	}
	return n
}

// Desired computes hosts and ingress rules from routers and dashboard state.
// It needs no network access.
func Desired(cfg *config.Config, source string, routers []traefik.Router, st store.State) ([]Host, []cloudflare.IngressRule) {
	byName := map[string]*Host{}
	var order []string
	add := func(h Host) *Host {
		if existing, ok := byName[h.Hostname]; ok {
			return existing
		}
		byName[h.Hostname] = &h
		order = append(order, h.Hostname)
		return &h
	}

	// Reservations suppress automatic publication even if a router appears mid-review.
	for name, access := range st.Access {
		h := add(Host{Hostname: name, Source: "manual", RuleID: access.Marker, Service: access.Service,
			AccessManaged: true, AccessPolicyID: access.PolicyID, AccessRetirement: access.Retirement,
			AccessSourceBound: access.SourceBound, AccessAutomatic: access.Automatic})
		classify(cfg, h, !access.Published || !access.Ready())
		if access.Retirement != "" {
			h.Status, h.Reason = StatusDisabled, "Cloudflare Access removal is in progress; the hostname is held"
		} else if !access.Published {
			h.Reason = "Protected publication is on hold until Access, ingress and DNS are verified"
		} else {
			h.AccessIssue = "Waiting to verify Cloudflare Access enforcement"
		}
	}

	// Rules added in the dashboard take precedence over Traefik.
	for _, r := range st.Rules {
		host := config.NormalizeHost(r.Hostname)
		h := add(Host{
			Hostname: host, Source: "manual", RuleID: r.ID, Service: r.Service,
			NoTLSVerify: r.NoTLSVerify, HTTP2Origin: r.HTTP2Origin,
			Path: r.Path, OriginDefaults: st.OriginDefaultSnapshots[host],
		})
		if h.RuleID == r.ID {
			h.OriginOptions = h.OriginDefaults.WithOverrides(r.OriginOptions)
			if r.NoTLSVerify && h.OriginDefaults.NoTLSVerify != nil && r.OriginOptions.NoTLSVerify == nil {
				h.OriginOptions.NoTLSVerify = boolPtr(true)
			}
			if r.HTTP2Origin && h.OriginDefaults.HTTP2Origin != nil && r.OriginOptions.HTTP2Origin == nil {
				h.OriginOptions.HTTP2Origin = boolPtr(true)
			}
		}
		if h.RuleID != r.ID {
			continue // a duplicate rule for the same hostname
		}
		classify(cfg, h, r.Disabled)
	}

	offEntry, offStatus := map[string][]string{}, map[string]bool{}
	// cover counts, per hostname, the routers that serve it and how many of
	// them run Pangolin's auth check.
	type coverage struct{ serving, protected int }
	cover := map[string]*coverage{}
	routerByName := make(map[string]traefik.Router, len(routers))
	for _, r := range routers {
		routerByName[r.Name] = r
	}
	for _, router := range routers {
		parsed, err := traefik.ParseRule(router.Rule)
		if err != nil || (len(parsed.Hosts) == 0 && parsed.Pattern) {
			continue
		}
		status, reason := routerStatus(cfg, router)
		protected := hasSSO(router.Middlewares)
		redirect := redirectTwin(cfg, router, routerByName)
		for _, name := range parsed.Hosts {
			if cfg.IsolatedTunnelProfile {
				if _, ok := cfg.ZoneFor(name); !ok {
					continue
				}
			}
			h, isNew := byName[name], false
			if h == nil {
				h, isNew = add(Host{Hostname: name, Source: source, Service: cfg.TraefikServiceEndpoint}), true
			}
			for reserved, enrolled := range st.Access {
				if name == reserved && enrolled.SourceBound {
					continue
				}
				if cloudflare.AccessOverlap(name, reserved) && (h.accessOverlap == "" || reserved < h.accessOverlap) {
					h.accessOverlap = reserved
				}
			}
			if h.accessOverlap != "" {
				if !h.AccessManaged {
					h.Status, h.Reason = StatusShadowed, "overlaps a protected Cloudflare Access hostname"
				}
				continue
			}
			if h.Source == "manual" {
				if h.Status == StatusPublished || h.Status == StatusDisabled {
					h.Reason = "a dashboard rule replaces router " + router.Name
				}
				continue
			}
			h.PangolinUI = h.PangolinUI || pangolinUI(router.Name)
			if !router.OnEntrypoint(cfg.TraefikEntrypoints) {
				// Pangolin gives each resource a -redirect twin on the web
				// entrypoint. List such routers only for a host that has no
				// router on an allowed entrypoint.
				offEntry[name] = append(offEntry[name], router.Name)
				if !isNew {
					continue
				}
				offStatus[name] = true
			} else {
				h.Routers = append(h.Routers, router.Name)
				if status == StatusPublished && !redirect {
					c := cover[name]
					if c == nil {
						c = &coverage{}
						cover[name] = c
					}
					c.serving++
					if protected {
						c.protected++
					}
				}
				if offStatus[name] {
					// Traefik lists "x-router-redirect" before "x-router", so
					// the router that counts can arrive second.
					delete(offStatus, name)
					isNew = true
				}
			}
			if !isNew && h.Status == StatusPublished {
				continue
			}
			if status == StatusPublished || isNew {
				h.Status, h.Reason = status, reason
			}
		}
	}

	// Retired manual hosts still need a visible, persistent dashboard row.
	for name, mode := range st.AccessModes {
		if mode == "unpublished" && byName[name] == nil {
			add(Host{Hostname: name, Source: "manual", Status: StatusDisabled})
		}
	}
	managed := make(map[string]bool, len(st.Managed))
	for _, name := range st.Managed {
		managed[name] = true
	}
	hosts := make([]Host, 0, len(order))
	for _, name := range order {
		h := byName[name]
		if h.Source != "manual" && len(h.Routers) == 0 {
			h.Routers = offEntry[name]
		}
		if c := cover[name]; c != nil && h.Source != "manual" {
			h.Protected = c.protected == c.serving
			h.ProtectedPartly = c.protected > 0 && c.protected < c.serving
		}
		if h.Source != "manual" {
			if h.Status == StatusPublished {
				classify(cfg, h, false)
			}
			o := st.Overrides[h.Hostname]
			applyOverride(cfg, h, o)
			h.OriginDefaults = st.OriginDefaultSnapshots[h.Hostname]
			h.OriginOptions = h.OriginDefaults.WithOverrides(o.OriginOptions)
			if o.NoTLSVerify != nil && h.OriginDefaults.NoTLSVerify != nil && o.OriginOptions.NoTLSVerify == nil {
				h.OriginOptions.NoTLSVerify = o.NoTLSVerify
			}
			if o.HTTP2Origin && h.OriginDefaults.HTTP2Origin != nil && o.OriginOptions.HTTP2Origin == nil {
				h.OriginOptions.HTTP2Origin = boolPtr(true)
			}
		}
		if h.OriginOptions.NoTLSVerify != nil {
			h.NoTLSVerify = *h.OriginOptions.NoTLSVerify
		}
		if h.OriginOptions.HTTP2Origin != nil {
			h.HTTP2Origin = *h.OriginOptions.HTTP2Origin
		}
		if heldByRetirement(h.Hostname, st.AccessModes) {
			h.Status, h.Reason = StatusDisabled, "Unpublished by the Cloudflare Access removal action"
		} else if st.AccessDefault.PolicyID != "" && !h.AccessManaged && !managed[h.Hostname] &&
			st.AccessModes[h.Hostname] != "exclude" && st.AccessModes[h.Hostname] != "public" && h.Status == StatusPublished {
			h.Status, h.Reason = StatusDisabled, "Waiting for automatic Cloudflare Access verification"
			if h.Path != "" {
				h.Reason = "Automatic Access requires a whole hostname; this path route is held"
			}
		}
		h.accessPublic = st.AccessModes[h.Hostname] == "public"
		hosts = append(hosts, *h)
	}
	slices.SortFunc(hosts, func(a, b Host) int { return cmp.Compare(a.Hostname, b.Hostname) })

	var ingress []cloudflare.IngressRule
	for _, h := range hosts {
		if h.Status != StatusPublished {
			continue
		}
		if h.AccessManaged {
			a := st.Access[h.Hostname]
			if a.Ready() {
				ingress = append(ingress, protectedIngress(a))
			}
			continue
		}
		rule := cloudflare.IngressRule{Hostname: h.Hostname, Path: h.Path, Service: h.Service}
		or := &cloudflare.OriginRequest{}
		if h.Source != "manual" {
			if strings.HasPrefix(h.Hostname, "*.") {
				// No one name fits a wildcard, so pass the visitor's own on.
				or.MatchSNIToHost = true
			} else {
				or.HTTPHostHeader, or.OriginServerName = h.Hostname, h.Hostname
			}
			or.NoTLSVerify = boolPtr(h.NoTLSVerify)
		} else if h.NoTLSVerify {
			or.NoTLSVerify = boolPtr(true)
		}
		if h.HTTP2Origin {
			or.HTTP2Origin = boolPtr(true)
		}
		if !h.AccessManaged {
			or.ApplyOptions(h.OriginOptions)
		}
		if !or.IsZero() {
			rule.OriginRequest = or
		}
		ingress = append(ingress, rule)
	}
	ingress = append(ingress, cloudflare.IngressRule{Service: "http_status:404"})
	return hosts, ingress
}

func heldByRetirement(host string, modes map[string]string) bool {
	if modes[host] == "unpublished" {
		return true
	}
	if !strings.Contains(host, "*") {
		return false
	}
	for name, mode := range modes {
		if mode == "unpublished" && cloudflare.AccessOverlap(host, name) {
			return true
		}
	}
	return false
}

func boolPtr(b bool) *bool { return &b }

// redirectTwin recognizes the Pangolin HTTP-to-HTTPS redirect only when
// its corresponding HTTPS router is eligible to serve the identical rule.
// Other HTTP routers still count as traffic paths in the protection badge.
func redirectTwin(cfg *config.Config, r traefik.Router, routers map[string]traefik.Router) bool {
	if r.TLS != nil || !slices.Equal(r.EntryPoints, []string{"web"}) || len(r.Middlewares) != 1 {
		return false
	}
	name, provider, qualified := strings.Cut(r.Name, "@")
	mw, mwProvider, mwQualified := strings.Cut(r.Middlewares[0], "@")
	if mw != "redirect-to-https" || (mwQualified && mwProvider != provider) ||
		!strings.HasSuffix(name, "-router-redirect") {
		return false
	}
	peerName := strings.TrimSuffix(name, "-redirect")
	if qualified {
		peerName += "@" + provider
	}
	peer, ok := routers[peerName]
	if !ok || peer.TLS == nil || peer.Rule != r.Rule || peer.Service != r.Service ||
		!slices.Contains(peer.EntryPoints, "websecure") {
		return false
	}
	status, _ := routerStatus(cfg, peer)
	return status == StatusPublished
}

// hasSSO reports whether Pangolin's authentication middleware protects a router.
func hasSSO(middlewares []string) bool {
	for _, m := range middlewares {
		if name, _, _ := strings.Cut(m, "@"); name == "badger" {
			return true
		}
	}
	return false
}

// pangolinUI reports whether a router serves Pangolin's own dashboard.
func pangolinUI(name string) bool {
	base, _, _ := strings.Cut(name, "@")
	switch base {
	case "api-router", "next-router", "ws-router", "main-app-router-redirect":
		return true
	}
	return false
}

func routerStatus(cfg *config.Config, r traefik.Router) (string, string) {
	switch {
	case !r.Enabled():
		return StatusRouterDisabled, "router " + r.Name + " is " + cmp.Or(r.Status, "not enabled")
	case !r.OnEntrypoint(cfg.TraefikEntrypoints):
		return StatusEntrypoint, "router " + r.Name + " is not on " + strings.Join(cfg.TraefikEntrypoints, ", ")
	case cfg.SkipTLSRoutes && r.HasTLS():
		return StatusTLSSkipped, "router " + r.Name + " has TLS and SKIP_TLS_ROUTES is on"
	}
	return StatusPublished, ""
}

// UnreadableRouters names the routers that would be published but whose rule
// this service cannot read. Their hostnames are unknown, so a sync keeps the
// routes it published before instead of removing them.
func UnreadableRouters(cfg *config.Config, routers []traefik.Router) []string {
	var names []string
	for _, r := range routers {
		if !r.Enabled() || !r.OnEntrypoint(cfg.TraefikEntrypoints) {
			continue
		}
		if _, err := traefik.ParseRule(r.Rule); err != nil {
			names = append(names, r.Name)
		}
	}
	return names
}

// classify checks hostname validity, ignore patterns and the zone.
func classify(cfg *config.Config, h *Host, disabled bool) {
	h.Status, h.Reason = StatusPublished, ""
	if !config.ValidPublicName(h.Hostname) {
		h.Status, h.Reason = StatusInvalid, "not a valid public hostname"
		return
	}
	if pattern := cfg.IgnoredBy(h.Hostname); pattern != "" && h.Source != "manual" {
		h.Status, h.Reason = StatusIgnored, "matches IGNORE_PATTERNS entry "+pattern
		return
	}
	zone, ok := cfg.ZoneFor(h.Hostname)
	if !ok {
		h.Status, h.Reason = StatusNoZone, "no configured zone covers this hostname"
		return
	}
	h.Zone, h.ZoneID = zone.Domain, zone.ID
	if disabled {
		h.Status, h.Reason = StatusDisabled, "turned off in the dashboard"
	}
}

func applyOverride(cfg *config.Config, h *Host, o store.HostOverride) {
	h.NoTLSVerify = cfg.OriginNoTLSVerify
	if o.NoTLSVerify != nil {
		h.NoTLSVerify = *o.NoTLSVerify
	}
	h.HTTP2Origin = o.HTTP2Origin
	if !o.Empty() {
		copy := o
		h.Override = &copy
	}
	if o.Disabled && h.Status == StatusPublished {
		h.Status, h.Reason = StatusDisabled, "turned off in the dashboard"
	}
}

// DNSReader reads a zone's records.
type DNSReader interface {
	DNSRecords(ctx context.Context, zoneID string) ([]cloudflare.DNSRecord, error)
}

// PlanDNS compares published hosts with the records in every configured zone.
// A zone that cannot be read gets no changes, and its hosts show DNS unknown.
// Cleanup never removes the records of kept, the routes added outside this
// service.
func PlanDNS(ctx context.Context, cfg *config.Config, dns DNSReader, hosts []Host, kept []string) ([]DNSChange, []string, []string) {
	target := cfg.TunnelTarget()
	keptNames := managedHostSet(kept)
	wanted := map[string]bool{}
	for _, h := range hosts {
		if h.Status == StatusPublished {
			wanted[h.Hostname] = true
		}
	}
	var changes []DNSChange
	var warnings, unreadable []string
	for _, zone := range cfg.Zones {
		records, err := dns.DNSRecords(ctx, zone.ID)
		if err != nil {
			unreadable = append(unreadable, cmp.Or(zone.Domain, zone.ID))
			warnings = append(warnings, "could not read DNS records for "+cmp.Or(zone.Domain, zone.ID)+": "+err.Error())
			for i := range hosts {
				if hosts[i].ZoneID == zone.ID && hosts[i].Status == StatusPublished {
					hosts[i].DNS = DNSUnknown
				}
			}
			continue
		}
		byName := map[string][]cloudflare.DNSRecord{}
		for _, r := range records {
			switch r.Type {
			case "A", "AAAA", "CNAME":
				name := config.NormalizeHost(r.Name)
				byName[name] = append(byName[name], r)
			}
		}
		for i := range hosts {
			h := &hosts[i]
			if h.ZoneID != zone.ID || h.Status != StatusPublished {
				continue
			}
			var hostChanges []DNSChange
			if h.AccessManaged || h.accessPublic || h.Path != "" {
				hostChanges = planProtectedDNS(zone, h.Hostname, target, records)
			} else {
				hostChanges = planHost(cfg, zone, h.Hostname, target, byName[h.Hostname])
			}
			h.DNS = DNSOK
			for _, c := range hostChanges {
				switch c.Action {
				case "conflict":
					h.DNS = DNSConflict
				case "create":
					h.DNS = DNSCreate
				default:
					if h.DNS == DNSOK {
						h.DNS = DNSUpdate
					}
				}
			}
			changes = append(changes, hostChanges...)
		}
		if !cfg.EnableDNSCleanup {
			continue
		}
		for _, r := range records {
			name := config.NormalizeHost(r.Name)
			if r.Type == "CNAME" && strings.EqualFold(r.Content, target) && !wanted[name] && !keptCovers(keptNames, name) {
				changes = append(changes, DNSChange{
					Action: "delete", ZoneID: zone.ID, Zone: zone.Domain, Name: name, RecordID: r.ID,
					Type: r.Type, From: r.Content, Reason: "no longer published", base: r,
				})
			}
		}
	}
	return changes, warnings, unreadable
}

// A manual wildcard can use explicit CNAMEs as well as a wildcard CNAME.
// An empty kept hostname marks an independently managed rule for any
// hostname. In either case, we cannot prove the covered records are stale.
func keptCovers(kept map[string]bool, name string) bool {
	if kept[""] || kept[name] {
		return true
	}
	for tail := name; ; {
		_, suffix, ok := strings.Cut(tail, ".")
		if !ok {
			return false
		}
		if kept["*."+suffix] {
			return true
		}
		tail = suffix
	}
}

func customCatchAll(current []cloudflare.IngressRule) bool {
	for _, r := range current {
		if r.Hostname == "" && r.Service != "http_status:404" {
			return true
		}
	}
	return false
}

// addressPair reports whether records are exactly one A and one AAAA record.
func addressPair(records []cloudflare.DNSRecord) bool {
	if len(records) != 2 {
		return false
	}
	a, b := records[0].Type, records[1].Type
	return (a == "A" && b == "AAAA") || (a == "AAAA" && b == "A")
}

func planHost(cfg *config.Config, zone config.Zone, host, target string, existing []cloudflare.DNSRecord) []DNSChange {
	base := DNSChange{ZoneID: zone.ID, Zone: zone.Domain, Name: host, Type: "CNAME", To: target}
	if len(existing) == 0 {
		c := base
		c.Action = "create"
		return []DNSChange{c}
	}
	if len(existing) == 1 {
		r := existing[0]
		ours := r.Type == "CNAME" && strings.EqualFold(r.Content, target)
		if ours && r.Proxied != nil && *r.Proxied {
			return nil
		}
		if ours || cfg.DNSOverwrite {
			c := base
			c.Action, c.RecordID, c.From = "update", r.ID, r.Type+" "+r.Content
			c.base = r
			c.Reason = map[bool]string{true: "turn on the Cloudflare proxy", false: "point the record at this tunnel"}[ours]
			return []DNSChange{c}
		}
	}
	if !cfg.DNSOverwrite {
		c := base
		c.Action, c.From = "conflict", describe(existing)
		c.Reason = "an existing record does not point at this tunnel; set DNS_OVERWRITE=true to replace it"
		return []DNSChange{c}
	}
	if !addressPair(existing) {
		c := base
		c.Action, c.From = "conflict", describe(existing)
		c.Reason = "multiple records cannot be replaced automatically except a single A and AAAA pair"
		return []DNSChange{c}
	}
	// Overwrite an A and AAAA pair: one replace
	// removes the others and repoints the first, and undoes the removals if
	// the repoint fails.
	c := base
	c.Action, c.RecordID, c.From = "replace", existing[0].ID, describe(existing)
	c.Remove = slices.Clone(existing[1:])
	c.base = existing[0]
	c.Reason = "replace existing records with the tunnel record"
	return []DNSChange{c}
}

func describe(records []cloudflare.DNSRecord) string {
	parts := make([]string, len(records))
	for i, r := range records {
		parts[i] = r.Type + " " + r.Content
	}
	return strings.Join(parts, ", ")
}

// ownedWholeHost reports prior ownership using only persisted hostnames
// or the legacy Traefik service. A discovered hostname or new dashboard rule
// expresses intent but does not prove ownership of an existing route.
func ownedWholeHost(cfg *config.Config, r cloudflare.IngressRule, managed map[string]bool) bool {
	name := config.NormalizeHost(r.Hostname)
	if name == "" || r.Path != "" {
		return false
	}
	if cfg.IsolatedTunnelProfile {
		_, ok := cfg.ZoneFor(name)
		return ok && managed[name]
	}
	return managed[name] || sameService(r.Service) == sameService(cfg.TraefikServiceEndpoint)
}

func managedHostSet(managed []string) map[string]bool {
	names := make(map[string]bool, len(managed))
	for _, name := range managed {
		names[config.NormalizeHost(name)] = true
	}
	return names
}

func existingManaged(cfg *config.Config, current []cloudflare.IngressRule, st store.State) []string {
	mine := managedHostSet(st.Managed)
	var names []string
	for _, r := range current {
		if ownedRule(cfg, r, st, mine) {
			names = append(names, config.NormalizeHost(r.Hostname))
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// OtherRules returns the routes this service does not own in their current
// order. A path rule is always separate from the managed whole hostname.
func OtherRules(cfg *config.Config, current []cloudflare.IngressRule, managed []string) []cloudflare.IngressRule {
	return otherRulesOwned(cfg, current, store.State{Managed: managed})
}

func otherRulesOwned(cfg *config.Config, current []cloudflare.IngressRule, st store.State) []cloudflare.IngressRule {
	mine := managedHostSet(st.Managed)
	var out []cloudflare.IngressRule
	for _, r := range current {
		if (r.Path == "" && r.Hostname == "") || ownedRule(cfg, r, st, mine) {
			continue
		}
		r.Hostname = config.NormalizeHost(r.Hostname)
		out = append(out, r)
	}
	return out
}

// mergeManagedIngress preserves independently configured Cloudflare settings
// while applying only the settings this service models. Stop planning when
// a wanted hostname already belongs to an unrelated whole-host rule.
func mergeManagedIngress(cfg *config.Config, desired, current []cloudflare.IngressRule, managed []string) ([]cloudflare.IngressRule, error) {
	return mergeIngressOwned(cfg, desired, current, store.State{Managed: managed}, nil)
}

func mergeIngressOwned(cfg *config.Config, desired, current []cloudflare.IngressRule, st store.State, hosts []Host) ([]cloudflare.IngressRule, error) {
	if err := checkPathOwnership(cfg, desired, current, st); err != nil {
		return nil, err
	}
	mine := managedHostSet(st.Managed)
	options := make(map[string]cloudflare.OriginOptions, len(hosts))
	for _, h := range hosts {
		options[h.Hostname] = h.OriginOptions
	}
	byHost := make(map[string]cloudflare.IngressRule, len(current))
	for _, r := range current {
		name := config.NormalizeHost(r.Hostname)
		if name == "" || (r.Path != "" && !ownedRule(cfg, r, st, mine)) {
			continue
		}
		// Keep a non-owned rule in the index even if another rule for that
		// hostname is owned. The collision must not silently take precedence.
		if prior, ok := byHost[name]; !ok || ownedRule(cfg, prior, st, mine) {
			byHost[name] = r
		}
	}
	out := slices.Clone(desired)
	for i, wanted := range desired {
		existing, ok := byHost[wanted.Hostname]
		if !ok {
			continue
		}
		if !ownedRule(cfg, existing, st, mine) {
			return nil, fmt.Errorf("hostname %s already has a whole-host tunnel route managed outside this service", wanted.Hostname)
		}
		recorded, ok := visibleReceipt(st, existing)
		if !ok {
			recorded = st.ManagedRouteReceipts[wanted.Hostname]
		}
		if existing.OriginRequest != nil && len(existing.OriginRequest.Access) > 0 && !options[wanted.Hostname].Empty() {
			return nil, fmt.Errorf("origin changes for %s are held; its Access gate is not editable through origin settings", wanted.Hostname)
		}
		existing.Hostname, existing.Service, existing.Path = wanted.Hostname, wanted.Service, wanted.Path
		var origin cloudflare.OriginRequest
		if existing.OriginRequest != nil {
			origin = *existing.OriginRequest
		}
		var owned cloudflare.OriginRequest
		if wanted.OriginRequest != nil {
			owned = *wanted.OriginRequest
		}
		if len(owned.Access) > 0 && !sameAccessGate(origin.Access, owned.Access) {
			origin.Access = owned.Access
		}
		origin.HTTPHostHeader, origin.OriginServerName = owned.HTTPHostHeader, owned.OriginServerName
		origin.NoTLSVerify, origin.HTTP2Origin, origin.MatchSNIToHost = owned.NoTLSVerify, owned.HTTP2Origin, owned.MatchSNIToHost
		origin.MergeOptionExtras(owned, recorded.OriginKeys, options[wanted.Hostname].ExtraKeys())
		existing.OriginRequest = nil
		if !origin.IsZero() {
			existing.OriginRequest = &origin
		}
		out[i] = existing
	}
	return out, nil
}

// HeldRules returns the hostname routes in current that this service put
// there and that are no longer published. Plan keeps them while a router has
// an unreadable rule, since that router may still serve them.
func heldRulesOwned(cfg *config.Config, current []cloudflare.IngressRule, hosts []Host, st store.State) []cloudflare.IngressRule {
	published, mine := map[string]bool{}, map[string]bool{}
	for _, h := range hosts {
		if h.Status == StatusPublished {
			published[h.Hostname] = true
		}
	}
	for _, name := range st.Managed {
		mine[config.NormalizeHost(name)] = true
	}
	var out []cloudflare.IngressRule
	for _, r := range current {
		name := config.NormalizeHost(r.Hostname)
		if name == "" || published[name] {
			continue
		}
		if ownedRule(cfg, r, st, mine) {
			r.Hostname = name
			out = append(out, r)
		}
	}
	return out
}

func sameService(s string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(s)), "/")
}

// sameAccessGate compares the fields that enforce the JWT check. Keep
// the provider's original object when that check already matches.
func sameAccessGate(existing, wanted json.RawMessage) bool {
	var a, b cloudflare.AccessOrigin
	return json.Unmarshal(existing, &a) == nil && json.Unmarshal(wanted, &b) == nil &&
		a.Required == b.Required && a.TeamName == b.TeamName && slices.Equal(a.AUDTag, b.AUDTag)
}

// Arrange retains the existing relative priority of all surviving rules.
// New whole-host rules must come after overlapping paths and narrower hosts,
// but before broader pathless rules that would otherwise hide them. If both
// constraints cannot be met without reordering live rules, hold the plan.
func Arrange(desired, extra, current []cloudflare.IngressRule) ([]cloudflare.IngressRule, error) {
	n := len(desired) - 1
	candidates := slices.Concat(desired[:n], extra)
	slices.SortStableFunc(candidates, func(a, b cloudflare.IngressRule) int {
		if c := cmp.Compare(rank(a), rank(b)); c != 0 {
			return c
		}
		if a.Path == "" && b.Path == "" {
			return cmp.Compare(a.Hostname, b.Hostname)
		}
		return 0
	})
	key := func(r cloudflare.IngressRule) [2]string {
		return [2]string{config.NormalizeHost(r.Hostname), r.Path}
	}
	indexes := map[[2]string][]int{}
	for i, r := range candidates {
		k := key(r)
		indexes[k] = append(indexes[k], i)
	}
	body := make([]cloudflare.IngressRule, 0, len(candidates)+1)
	used := make([]bool, len(candidates))
	for _, r := range current {
		k := key(r)
		waiting := indexes[k]
		if len(waiting) == 0 {
			continue
		}
		i := waiting[0]
		indexes[k] = waiting[1:]
		used[i] = true
		body = append(body, candidates[i])
	}
	for i, r := range candidates {
		if used[i] {
			continue
		}
		// Path rules come from the existing configuration in production;
		// when bootstrapping a new list, deterministic specificity applies.
		lower, upper := 0, len(body)
		for j, prior := range body {
			a, b := config.NormalizeHost(prior.Hostname), config.NormalizeHost(r.Hostname)
			if a != "" && b != "" && !cloudflare.AccessOverlap(a, b) && !cloudflare.AccessOverlap(b, a) {
				continue
			}
			if prior.Path != "" && r.Path == "" {
				lower = max(lower, j+1)
			} else if rank(prior) > rank(r) {
				upper = min(upper, j)
			} else {
				lower = max(lower, j+1)
			}
		}
		if lower > upper {
			return nil, fmt.Errorf("cannot add route for %s without changing the priority of overlapping tunnel rules", r.Hostname)
		}
		body = slices.Insert(body, upper, r)
	}
	catchAll := desired[n]
	if len(current) > 0 {
		if last := current[len(current)-1]; last.Hostname == "" && last.Path == "" && last.Service != "" {
			catchAll = last
		}
	}
	return append(body, catchAll), nil
}

// rank orders ingress rules from the most specific to the least.
func rank(r cloudflare.IngressRule) int {
	pathless := 0
	if r.Path == "" {
		pathless = 1
	}
	switch {
	case r.Hostname == "":
		return 1_000_000 + pathless // a path on any hostname
	case strings.HasPrefix(r.Hostname, "*."):
		// More labels is narrower: *.a.b.example.com before *.example.com.
		labels := strings.Count(r.Hostname, ".")
		return 1000 + 2*(255-labels) + pathless
	}
	return pathless
}

// DiffIngress reports whether current differs from desired, with the
// hostnames added and removed.
func DiffIngress(current, desired []cloudflare.IngressRule) (bool, []string, []string) {
	names := func(rules []cloudflare.IngressRule) map[string]bool {
		m := map[string]bool{}
		for _, r := range rules {
			if r.Hostname != "" {
				m[config.NormalizeHost(r.Hostname)] = true
			}
		}
		return m
	}
	cur, want := names(current), names(desired)
	var added, removed []string
	for n := range want {
		if !cur[n] {
			added = append(added, n)
		}
	}
	for n := range cur {
		if !want[n] {
			removed = append(removed, n)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return canonical(current) != canonical(desired), added, removed
}

func canonical(rules []cloudflare.IngressRule) string {
	norm := make([]cloudflare.IngressRule, len(rules))
	for i, r := range rules {
		r.Hostname = config.NormalizeHost(r.Hostname)
		if r.OriginRequest != nil && r.OriginRequest.IsZero() {
			r.OriginRequest = nil
		}
		norm[i] = r
	}
	b, err := cloudflare.CanonicalIngress(norm)
	if err != nil {
		return ""
	}
	return string(b)
}
