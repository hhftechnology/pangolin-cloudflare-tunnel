// Package reconcile turns Traefik routers and dashboard settings into a
// Cloudflare tunnel ingress list and DNS records, and applies the difference.
package reconcile

import (
	"cmp"
	"context"
	"encoding/json"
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
	Protected   bool     `json:"protected"`
	// PangolinUI marks Pangolin's own dashboard and API.
	PangolinUI bool                `json:"pangolinUI"`
	Override   *store.HostOverride `json:"override,omitempty"`
	DNS        string              `json:"dns,omitempty"`
}

// DNSChange is one planned DNS change.
type DNSChange struct {
	Action   string `json:"action"` // create, update, delete, conflict
	ZoneID   string `json:"zoneId"`
	Zone     string `json:"zone,omitempty"`
	Name     string `json:"name"`
	RecordID string `json:"recordId,omitempty"`
	Type     string `json:"type,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Plan is the difference between the desired and the current state.
type Plan struct {
	Hosts          []Host                   `json:"hosts"`
	Ingress        []cloudflare.IngressRule `json:"ingress"`
	IngressChanged bool                     `json:"ingressChanged"`
	IngressAdded   []string                 `json:"ingressAdded"`
	IngressRemoved []string                 `json:"ingressRemoved"`
	// IngressKept names routes added outside this service. They stay.
	IngressKept []string    `json:"ingressKept"`
	DNS         []DNSChange `json:"dns"`
	Warnings    []string    `json:"warnings"`

	// desired is the fingerprint of the routes this service manages.
	desired string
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

	// Rules added in the dashboard take precedence over Traefik.
	for _, r := range st.Rules {
		host := config.NormalizeHost(r.Hostname)
		h := add(Host{
			Hostname: host, Source: "manual", RuleID: r.ID, Service: r.Service,
			NoTLSVerify: r.NoTLSVerify, HTTP2Origin: r.HTTP2Origin,
		})
		if h.RuleID != r.ID {
			continue // a duplicate rule for the same hostname
		}
		classify(cfg, h, r.Disabled)
	}

	offEntry, offStatus := map[string][]string{}, map[string]bool{}
	for _, router := range routers {
		parsed, err := traefik.ParseRule(router.Rule)
		protected := hasSSO(router.Middlewares)
		if err != nil || (len(parsed.Hosts) == 0 && parsed.Pattern) {
			continue
		}
		for _, name := range parsed.Hosts {
			h, isNew := byName[name], false
			if h == nil {
				h, isNew = add(Host{Hostname: name, Source: source, Service: cfg.TraefikServiceEndpoint}), true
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
				h.Protected = h.Protected || protected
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
			status, reason := routerStatus(cfg, router)
			if status == StatusPublished || isNew {
				h.Status, h.Reason = status, reason
			}
		}
	}

	hosts := make([]Host, 0, len(order))
	for _, name := range order {
		h := byName[name]
		if h.Source != "manual" && len(h.Routers) == 0 {
			h.Routers = offEntry[name]
		}
		if h.Source != "manual" {
			if h.Status == StatusPublished {
				classify(cfg, h, false)
			}
			applyOverride(cfg, h, st.Overrides[h.Hostname])
		}
		hosts = append(hosts, *h)
	}
	slices.SortFunc(hosts, func(a, b Host) int { return cmp.Compare(a.Hostname, b.Hostname) })

	var ingress []cloudflare.IngressRule
	for _, h := range hosts {
		if h.Status != StatusPublished {
			continue
		}
		rule := cloudflare.IngressRule{Hostname: h.Hostname, Service: h.Service}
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
		if *or != (cloudflare.OriginRequest{}) {
			rule.OriginRequest = or
		}
		ingress = append(ingress, rule)
	}
	ingress = append(ingress, cloudflare.IngressRule{Service: "http_status:404"})
	return hosts, ingress
}

func boolPtr(b bool) *bool { return &b }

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
func PlanDNS(ctx context.Context, cfg *config.Config, dns DNSReader, hosts []Host, kept []string) ([]DNSChange, []string) {
	target := cfg.TunnelTarget()
	wanted := map[string]bool{}
	for _, name := range kept {
		wanted[name] = true
	}
	for _, h := range hosts {
		if h.Status == StatusPublished {
			wanted[h.Hostname] = true
		}
	}
	var changes []DNSChange
	var warnings []string
	for _, zone := range cfg.Zones {
		records, err := dns.DNSRecords(ctx, zone.ID)
		if err != nil {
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
			hostChanges := planHost(cfg, zone, h.Hostname, target, byName[h.Hostname])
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
			if r.Type == "CNAME" && strings.EqualFold(r.Content, target) && !wanted[name] {
				changes = append(changes, DNSChange{
					Action: "delete", ZoneID: zone.ID, Zone: zone.Domain, Name: name, RecordID: r.ID,
					Type: r.Type, From: r.Content, Reason: "no longer published",
				})
			}
		}
	}
	return changes, warnings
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
		// A CNAME to another tunnel is moved to this one, as before.
		tunnel := r.Type == "CNAME" && strings.HasSuffix(strings.ToLower(r.Content), ".cfargotunnel.com")
		if ours || tunnel || cfg.DNSOverwrite {
			c := base
			c.Action, c.RecordID, c.From = "update", r.ID, r.Type+" "+r.Content
			c.Reason = map[bool]string{true: "turn on the Cloudflare proxy", false: "point the record at this tunnel"}[ours]
			return []DNSChange{c}
		}
	}
	if !cfg.DNSOverwrite {
		c := base
		c.Action, c.From = "conflict", describe(existing)
		c.Reason = "an existing record does not point at a tunnel; set DNS_OVERWRITE=true to replace it"
		return []DNSChange{c}
	}
	// Overwrite: remove the extra records, then repoint the first one.
	var out []DNSChange
	for _, r := range existing[1:] {
		out = append(out, DNSChange{
			Action: "delete", ZoneID: zone.ID, Zone: zone.Domain, Name: host, RecordID: r.ID,
			Type: r.Type, From: r.Content, Reason: "replaced by the tunnel record",
		})
	}
	c := base
	c.Action, c.RecordID, c.From = "update", existing[0].ID, describe(existing)
	c.Reason = "replace existing records with the tunnel record"
	return append(out, c)
}

func describe(records []cloudflare.DNSRecord) string {
	parts := make([]string, len(records))
	for i, r := range records {
		parts[i] = r.Type + " " + r.Content
	}
	return strings.Join(parts, ", ")
}

// OtherRules returns the routes in current that this service did not add,
// such as ones made by hand in Cloudflare, in their order. A sync keeps them.
// A route is this service's when its hostname is published now, was put on
// the tunnel by an earlier sync (managed), has a dashboard rule, or when it
// points at Traefik, which covers routes made by version 1.x.
func OtherRules(cfg *config.Config, current []cloudflare.IngressRule, hosts []Host, managed []string, rules []store.Rule) []cloudflare.IngressRule {
	ours := map[string]bool{}
	for _, h := range hosts {
		if h.Status == StatusPublished {
			ours[h.Hostname] = true
		}
	}
	for _, name := range managed {
		ours[config.NormalizeHost(name)] = true
	}
	for _, r := range rules {
		ours[config.NormalizeHost(r.Hostname)] = true
	}
	traefikService := sameService(cfg.TraefikServiceEndpoint)
	var out []cloudflare.IngressRule
	for _, r := range current {
		name := config.NormalizeHost(r.Hostname)
		if name == "" || ours[name] || sameService(r.Service) == traefikService {
			continue
		}
		r.Hostname = name
		out = append(out, r)
	}
	return out
}

func sameService(s string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(s)), "/")
}

// WithOtherRules puts others after the managed routes, before the final
// catch-all rule.
func WithOtherRules(desired, others []cloudflare.IngressRule) []cloudflare.IngressRule {
	if len(others) == 0 {
		return desired
	}
	n := len(desired) - 1
	out := make([]cloudflare.IngressRule, 0, len(desired)+len(others))
	out = append(out, desired[:n]...)
	out = append(out, others...)
	return append(out, desired[n])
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
		if r.OriginRequest != nil && *r.OriginRequest == (cloudflare.OriginRequest{}) {
			r.OriginRequest = nil
		}
		norm[i] = r
	}
	b, _ := json.Marshal(norm)
	return string(b)
}
