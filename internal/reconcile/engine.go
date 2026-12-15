package reconcile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

// RouterSource lists routers, from Traefik or Pangolin.
type RouterSource interface {
	Routers(ctx context.Context) ([]traefik.Router, error)
}

// Provider is the part of the Cloudflare API the engine uses.
type Provider interface {
	DNSReader
	Tunnel(ctx context.Context) (cloudflare.Tunnel, error)
	Ingress(ctx context.Context) ([]cloudflare.IngressRule, error)
	// SetIngress writes rules unless the tunnel's routes no longer match
	// base, the list they were planned from.
	SetIngress(ctx context.Context, base, rules []cloudflare.IngressRule) error
	CreateDNS(ctx context.Context, zoneID string, rec cloudflare.DNSRecord) (cloudflare.DNSRecord, error)
	UpdateDNS(ctx context.Context, zoneID, id string, rec cloudflare.DNSRecord) error
	DeleteDNS(ctx context.Context, zoneID, id string) error
}

// Triggers.
const (
	TriggerStartup  = "startup"
	TriggerChange   = "change"
	TriggerSchedule = "schedule"
	TriggerManual   = "manual"
	TriggerSettings = "settings"
)

// tunnelRefresh is how often the tunnel's connection status is read.
const tunnelRefresh = 30 * time.Second

// A read-only Access check also runs on unchanged or paused polls.
const accessRefresh = 30 * time.Second

// Status is what the dashboard shows about the engine.
type Status struct {
	Source        string             `json:"source"`
	Paused        bool               `json:"paused"`
	Syncing       bool               `json:"syncing"`
	LastPoll      time.Time          `json:"lastPoll"`
	LastPollError string             `json:"lastPollError,omitempty"`
	LastSync      time.Time          `json:"lastSync"`
	NextResync    time.Time          `json:"nextResync"`
	Routers       int                `json:"routers"`
	Hosts         []Host             `json:"hosts"`
	Warnings      []string           `json:"warnings"`
	Tunnel        *cloudflare.Tunnel `json:"tunnel,omitempty"`
	TunnelError   string             `json:"tunnelError,omitempty"`
}

// Engine polls the router source and keeps Cloudflare in step.
type Engine struct {
	cfg    *config.Config
	src    RouterSource
	cf     Provider
	access AccessProvider
	store  *store.Store
	log    *slog.Logger
	now    func() time.Time

	trigger chan string
	syncMu  sync.Mutex // one reconcile at a time

	mu          sync.RWMutex
	status      Status
	fingerprint string
	tunnelRead  time.Time
	accessRead  time.Time
	// Automatic enrollment scheduling is guarded by syncMu (including settings).
	accessAutoNext  time.Time
	accessAutoAfter string
	// live holds the hostnames the tunnel is known to route, once a sync
	// has read them (liveKnown). ingressFailed is set when the last sync
	// could not write the tunnel's routes, and held names routes kept for a
	// router with an unreadable rule.
	live          map[string]bool
	ours          []string // the hostnames on the tunnel that this service manages
	liveKnown     bool
	ingressFailed bool
	held          map[string]bool
	// managedPending preserves exact whole-host ownership when the live write
	// succeeded but the state save failed. Nil means the store is current.
	managedPending *[]string
	// Back-off for automatic syncs that keep failing on the same input,
	// guarded by syncMu: retryFP is the router fingerprint that last
	// failed, and it is not tried again by a change poll before retryAt.
	retryFP    string
	retryAt    time.Time
	retryDelay time.Duration
}

// New returns an engine. It does nothing until Run is called.
func New(cfg *config.Config, src RouterSource, cf Provider, st *store.Store, log *slog.Logger) *Engine {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Engine{
		cfg: cfg, src: src, cf: cf, store: st, log: log, now: time.Now,
		trigger: make(chan string, 1),
		status:  Status{Source: cfg.RouterSource(), Hosts: []Host{}, Warnings: []string{}},
	}
}

// Status returns a copy of the current status.
func (e *Engine) Status() Status {
	e.mu.RLock()
	defer e.mu.RUnlock()
	s := e.status
	// Never nil, so the dashboard gets [] rather than null.
	s.Hosts = append([]Host{}, s.Hosts...)
	s.Warnings = append([]string{}, s.Warnings...)
	if s.Tunnel != nil {
		t := *s.Tunnel
		s.Tunnel = &t
	}
	s.Paused = e.store.Snapshot().Paused
	return s
}

// Healthy reports whether the last poll succeeded recently.
func (e *Engine) Healthy() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	limit := 3*e.cfg.PollInterval + 30*time.Second
	return e.status.LastPollError == "" && !e.status.LastPoll.IsZero() && e.now().Sub(e.status.LastPoll) < limit
}

// Trigger asks the engine to sync soon. It never blocks.
func (e *Engine) Trigger(reason string) {
	select {
	case e.trigger <- reason:
	default:
	}
}

// Run polls until ctx is cancelled. The first poll happens at once.
func (e *Engine) Run(ctx context.Context) {
	ticker := time.NewTicker(e.cfg.PollInterval)
	defer ticker.Stop()
	e.run(ctx, ticker.C)
}

func (e *Engine) run(ctx context.Context, ticks <-chan time.Time) {
	nextResync := time.Time{}
	reason := TriggerStartup
	for {
		force := reason != ""
		if reason == "" && e.cfg.ResyncInterval > 0 && !e.now().Before(nextResync) {
			reason, force = TriggerSchedule, true
		}
		if reason == "" {
			reason = TriggerChange
		}
		synced, held := e.poll(ctx, reason, force)
		if (synced || held) && e.cfg.ResyncInterval > 0 {
			nextResync = e.now().Add(e.cfg.ResyncInterval)
			e.mu.Lock()
			e.status.NextResync = nextResync
			e.mu.Unlock()
		}
		reason = ""
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		case reason = <-e.trigger:
		}
	}
}

// Poll reads routers and syncs when they changed or force is set. It
// returns whether a full sync ran successfully.
//
// Reading routers and changing Cloudflare happen under one lock, the same
// one Exclusive takes, so a sync never works from an older router list than
// one already applied, and none starts once a pause has been saved.
func (e *Engine) Poll(ctx context.Context, trigger string, force bool) bool {
	synced, _ := e.poll(ctx, trigger, force)
	return synced
}

func (e *Engine) poll(ctx context.Context, trigger string, force bool) (synced, held bool) {
	e.syncMu.Lock()
	defer e.syncMu.Unlock()
	e.refreshTunnel(ctx, force)
	routers, err := e.src.Routers(ctx)
	now := e.now()
	if err != nil {
		// Never touch Cloudflare when the router list is unknown: an
		// empty list would remove every published hostname.
		e.mu.Lock()
		e.status.LastPoll, e.status.LastPollError = now, err.Error()
		st := e.store.Snapshot()
		setAccessObservation(e.status.Hosts, st, false, "Cloudflare Access enforcement was not checked because the router source is unavailable")
		e.status.Hosts = e.withRoutes(e.status.Hosts, st)
		e.mu.Unlock()
		e.log.Warn("could not read routers; Cloudflare left unchanged", "source", e.cfg.RouterSource(), "error", err)
		return false, false
	}
	e.automaticAccess(ctx, routers)
	st := e.store.Snapshot()
	hosts, ingress := Desired(e.cfg, e.cfg.RouterSource(), routers, st)
	fp := fingerprint(ingress, UnreadableRouters(e.cfg, routers))

	e.mu.Lock()
	e.status.LastPoll, e.status.LastPollError, e.status.Routers = now, "", len(routers)
	changed := fp != e.fingerprint
	// Preserve observed state only for the same reservation; persistence
	// records completion, not current protection.
	prev := map[string]Host{}
	for _, h := range e.status.Hosts {
		prev[h.Hostname] = h
	}
	for i := range hosts {
		h := &hosts[i]
		p := prev[h.Hostname]
		if h.Status == StatusPublished {
			h.DNS = p.DNS
		}
		if h.AccessManaged && p.AccessManaged && h.RuleID == p.RuleID && h.AccessIssue != "" &&
			(p.AccessVerified || p.AccessIssue != "") {
			h.AccessVerified, h.AccessIssue = p.AccessVerified, p.AccessIssue
		}
	}
	accessDue := now.Sub(e.accessRead) >= accessRefresh
	e.mu.Unlock()

	// Discovery can change without changing the desired ingress fingerprint:
	// a conflicting router is suppressed before building its ingress rule.
	accessErr := checkAccessDiscovery(hosts)
	if accessErr == nil {
		accessErr = e.checkSourceAccessDiscovery(st, routers)
	}
	if accessErr == nil {
		accessErr = e.checkAccessBindings(st)
	}
	// A sync that failed on this same input waits out its back-off before
	// a change poll tries it again; a new router list is tried at once.
	backingOff := !force && fp == e.retryFP && now.Before(e.retryAt)
	readOnly := st.Paused || (!changed && !force) || backingOff
	if accessErr == nil && readOnly && accessDue && len(st.Access) > 0 {
		accessErr = e.refreshAccessObservation(ctx, st)
		setAccessObservation(hosts, st, accessErr == nil, accessIssue(accessErr))
		e.mu.Lock()
		e.accessRead = e.now()
		e.mu.Unlock()
	} else if accessErr != nil {
		setAccessObservation(hosts, st, false, accessIssue(accessErr))
	}
	e.mu.Lock()
	e.status.Hosts = e.withRoutes(hosts, st)
	e.mu.Unlock()

	if readOnly {
		return false, false
	}
	run, err := e.sync(ctx, trigger, routers)
	e.backOff(fp, run.Result)
	return err == nil, run.Result == "held"
}

// maxRetryDelay caps the back-off when no resync interval is set.
const maxRetryDelay = 5 * time.Minute

// backOff spaces out retries of a sync that failed: the first retry comes
// after one poll interval, and each further failure on the same input
// doubles the gap, up to the resync interval. Any other outcome resets it.
func (e *Engine) backOff(fp, result string) {
	if result != "failed" && result != "partial" {
		e.retryFP, e.retryAt, e.retryDelay = "", time.Time{}, 0
		return
	}
	limit := e.cfg.ResyncInterval
	if limit <= 0 {
		limit = maxRetryDelay
	}
	switch {
	case fp != e.retryFP || e.retryDelay == 0:
		e.retryDelay = e.cfg.PollInterval
	default:
		e.retryDelay *= 2
	}
	e.retryDelay = min(max(e.retryDelay, time.Second), limit)
	e.retryFP, e.retryAt = fp, e.now().Add(e.retryDelay)
}

// fingerprint includes unreadable router identities: removing one must
// reconsider its previously held routes even when the parsed set is unchanged.
func fingerprint(ingress []cloudflare.IngressRule, unreadable []string) string {
	slices.Sort(unreadable)
	var bad []byte
	for _, name := range unreadable {
		bad = strconv.AppendQuote(bad, name)
	}
	return canonical(ingress) + "\n" + string(bad)
}

// Exclusive runs fn while no sync runs, and before any later one starts. The
// dashboard saves a pause through it, so once the pause is acknowledged no
// sync is left to change Cloudflare.
func (e *Engine) Exclusive(fn func()) {
	e.syncMu.Lock()
	defer e.syncMu.Unlock()
	fn()
}

// withRoutes sets each published host's route state from what the tunnel is
// known to have, and lists the hostnames this service put on the tunnel that
// no router publishes any more, which stay until a sync removes them. It is
// called with e.mu held.
func (e *Engine) withRoutes(hosts []Host, st store.State) []Host {
	for i := range hosts {
		h := &hosts[i]
		if !h.AccessManaged || !st.Access[h.Hostname].Published {
			continue
		}
		if h.AccessVerified {
			h.Route = RouteLive
		} else if h.AccessIssue != "" {
			h.Route = RouteFailed
		}
	}
	if !e.liveKnown {
		return hosts
	}
	present := map[string]int{}
	for i := range hosts {
		h := &hosts[i]
		present[h.Hostname] = i
		if h.AccessManaged || h.Status != StatusPublished {
			continue
		}
		switch {
		case e.live[h.Hostname]:
			h.Route = RouteLive
		case e.ingressFailed:
			h.Route = RouteFailed
		default:
			h.Route = RoutePending
		}
	}
	for _, name := range e.ours {
		if !e.live[name] {
			continue
		}
		index, exists := present[name]
		if exists && (hosts[index].AccessManaged || hosts[index].Status == StatusPublished) {
			continue
		}
		reason := "not selected for publication; the next sync removes it from the tunnel"
		switch {
		case e.held[name]:
			reason = "kept on the tunnel because a router has a rule this service cannot read"
		case st.Paused:
			reason = "not selected for publication; it stays on the tunnel while syncing is paused"
		case e.ingressFailed:
			reason = "not selected for publication; removing it from the tunnel failed and is retried"
		}
		if exists {
			h := &hosts[index]
			h.Status, h.Route, h.Reason = StatusRemoving, RouteRemoving, reason
		} else {
			hosts = append(hosts, Host{Hostname: name, Source: e.cfg.RouterSource(), Status: StatusRemoving,
				Reason: reason, Route: RouteRemoving, Service: e.cfg.TraefikServiceEndpoint})
		}
	}
	slices.SortFunc(hosts, func(a, b Host) int { return strings.Compare(a.Hostname, b.Hostname) })
	return hosts
}

func (e *Engine) refreshTunnel(ctx context.Context, force bool) {
	e.mu.RLock()
	due := force || e.now().Sub(e.tunnelRead) >= tunnelRefresh
	e.mu.RUnlock()
	if !due {
		return
	}
	t, err := e.cf.Tunnel(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.tunnelRead = e.now()
	if err != nil {
		e.status.TunnelError = err.Error()
		return
	}
	e.status.Tunnel, e.status.TunnelError = &t, ""
}

// ErrPaused is returned by SyncNow while syncing is paused.
var ErrPaused = errors.New("syncing is paused")

// Preview computes the plan without changing anything.
func (e *Engine) Preview(ctx context.Context) (Plan, error) {
	routers, err := e.src.Routers(ctx)
	if err != nil {
		return Plan{}, fmt.Errorf("read routers: %w", err)
	}
	return e.plan(ctx, routers)
}

func (e *Engine) plan(ctx context.Context, routers []traefik.Router) (Plan, error) {
	st := e.store.Snapshot()
	hosts, ingress := Desired(e.cfg, e.cfg.RouterSource(), routers, st)
	if err := checkAccessDiscovery(hosts); err != nil {
		return Plan{}, err
	}
	if err := e.checkSourceAccessDiscovery(st, routers); err != nil {
		return Plan{}, err
	}
	if err := e.checkAccessBindings(st); err != nil {
		return Plan{}, err
	}
	bad := UnreadableRouters(e.cfg, routers)
	e.mu.RLock()
	if e.managedPending != nil {
		st.Managed = *e.managedPending
	}
	e.mu.RUnlock()
	current, err := e.cf.Ingress(ctx)
	if err != nil {
		return Plan{}, fmt.Errorf("read tunnel ingress: %w", err)
	}
	if err := checkIngress(current); err != nil {
		return Plan{}, err
	}
	if err := e.verifyAccessPlan(ctx, st, current); err != nil {
		return Plan{}, err
	}
	snapshots, err := prepareOriginSnapshots(&st, hosts, current)
	if err != nil {
		return Plan{}, err
	}
	if len(snapshots) != 0 {
		hosts, ingress = Desired(e.cfg, e.cfg.RouterSource(), routers, st)
	}
	fp := fingerprint(ingress, bad)
	if err := checkPublicAccessHold(ctx, e, st, hosts, routers, ingress, current); err != nil {
		return Plan{}, err
	}
	ingress, err = mergeIngressOwned(e.cfg, ingress, current, st, hosts)
	if err != nil {
		return Plan{}, err
	}
	others := otherRulesOwned(e.cfg, current, st)
	if st.AccessDefault.PolicyID != "" {
		mine := managedHostSet(st.Managed)
		wanted := make(map[string]bool, len(ingress))
		for _, route := range ingress {
			wanted[config.NormalizeHost(route.Hostname)] = true
		}
		for _, r := range current {
			name := config.NormalizeHost(r.Hostname)
			// The legacy service-endpoint heuristic is not authority to
			// retire existing routes merely because auto-protect is enabled.
			if name != "" && !mine[name] && !wanted[name] && ownedWholeHost(e.cfg, r, mine) {
				others = append(others, r)
			}
		}
	}
	for _, r := range current {
		a, ok := st.Access[r.Hostname]
		if ok && a.Ready() && !a.Published && matchesAccessOrigin(r, a) {
			if !slices.ContainsFunc(others, func(x cloudflare.IngressRule) bool { return x.Hostname == r.Hostname && x.Path == "" }) {
				others = append(others, r)
			}
		}
	}
	var held []cloudflare.IngressRule
	var warnings []string
	if len(bad) > 0 {
		held = heldRulesOwned(e.cfg, current, hosts, st)
		warnings = append(warnings, fmt.Sprintf("router %s has a rule this service cannot read, so the routes it published before are kept until the rule is fixed",
			strings.Join(bad, ", ")))
	}
	arranged, err := Arrange(ingress, slices.Concat(others, held), current)
	if err != nil {
		return Plan{}, err
	}
	receipts := makeRouteReceipts(st, hosts, ingress, held)
	p := Plan{Hosts: hosts, Ingress: arranged, DNS: []DNSChange{},
		Warnings: warnings, desired: fp, current: current,
		managed:        slices.Sorted(maps.Keys(liveHostnames(slices.Concat(ingress, held), receipts))),
		priorManaged:   existingManaged(e.cfg, current, st),
		originReceipts: receipts, originSnapshots: snapshots,
		advancedEdit: len(receipts) != 0 || len(st.ManagedRouteReceipts) != 0 || len(st.PendingRouteReceipts) != 0,
	}
	for _, r := range others {
		if r.Hostname != "" && !slices.Contains(p.IngressKept, r.Hostname) {
			p.IngressKept = append(p.IngressKept, r.Hostname)
		}
	}
	for _, r := range held {
		p.IngressHeld = append(p.IngressHeld, r.Hostname)
	}
	if err := checkAccessIngress(st, p.Ingress); err != nil {
		return Plan{}, err
	}
	setAccessObservation(p.Hosts, st, true, "")
	p.IngressChanged, _, _ = DiffIngress(current, p.Ingress)
	before, after := managedHostSet(p.priorManaged), managedHostSet(p.managed)
	for _, name := range p.priorManaged {
		if !after[name] {
			p.IngressRemoved = append(p.IngressRemoved, name)
		}
	}
	for _, name := range p.managed {
		if !before[name] {
			p.IngressAdded = append(p.IngressAdded, name)
		}
	}
	dnsKept := slices.Concat(p.IngressKept, p.IngressHeld)
	for name := range st.Access {
		dnsKept = append(dnsKept, name) // do not delete DNS for a held Access enrollment
	}
	for name, mode := range st.AccessModes {
		if mode == "public" || mode == "unpublished" {
			dnsKept = append(dnsKept, name)
		}
	}
	if customCatchAll(current) {
		dnsKept = append(dnsKept, "")
	}
	dns, dnsWarnings, unreadable := PlanDNS(ctx, e.cfg, e.cf, p.Hosts, dnsKept)
	if st.AccessDefault.PolicyID != "" {
		dns = withholdUnprotectedDNS(st, p.Hosts, dns)
	}
	if dns != nil {
		p.DNS = dns
	}
	p.Warnings = append(p.Warnings, dnsWarnings...)
	p.Unreadable = unreadable
	p.fill()
	return p, nil
}

// checkIngress refuses an ingress list that cloudflared would refuse too, so
// a sync never builds on a list it does not understand.
func checkIngress(rules []cloudflare.IngressRule) error {
	for i, r := range rules {
		if r.Service == "" {
			return fmt.Errorf("read tunnel ingress: rule %d has no service", i+1)
		}
		if r.Hostname == "" && r.Path == "" && i != len(rules)-1 {
			return fmt.Errorf("read tunnel ingress: rule %d matches every request but is not the last rule", i+1)
		}
	}
	return nil
}

// fill replaces nil lists so the plan encodes them as [] rather than null.
func (p *Plan) fill() {
	if p.Hosts == nil {
		p.Hosts = []Host{}
	}
	if p.Ingress == nil {
		p.Ingress = []cloudflare.IngressRule{}
	}
	if p.IngressAdded == nil {
		p.IngressAdded = []string{}
	}
	if p.IngressRemoved == nil {
		p.IngressRemoved = []string{}
	}
	if p.DNS == nil {
		p.DNS = []DNSChange{}
	}
	if p.Warnings == nil {
		p.Warnings = []string{}
	}
	if p.IngressKept == nil {
		p.IngressKept = []string{}
	}
	if p.IngressHeld == nil {
		p.IngressHeld = []string{}
	}
	if p.Unreadable == nil {
		p.Unreadable = []string{}
	}
}

// removals returns the distinct names to remove and the denominator before
// rounding. The decision must not truncate a fractional percentage.
func (p Plan) removals() ([]string, int) {
	removed, all := map[string]bool{}, map[string]bool{}
	for _, r := range p.current {
		if r.Hostname != "" {
			all[config.NormalizeHost(r.Hostname)] = true
		}
	}
	for _, n := range p.IngressRemoved {
		removed[n] = true
	}
	for _, c := range p.DNS {
		if c.Action == "delete" {
			removed[c.Name], all[c.Name] = true, true
		}
	}
	if len(removed) == 0 {
		return nil, 0
	}
	names := slices.Sorted(maps.Keys(removed))
	return names, max(1, len(all))
}

// minHeldRemovals is the fewest removals the removal limit applies to, so
// taking down one or two services never needs a manual sync.
const minHeldRemovals = 3

// SyncNow reads routers and syncs, even when nothing changed. It is the
// dashboard's sync, so the removal limit does not hold it back.
func (e *Engine) SyncNow(ctx context.Context, trigger string) (store.Run, error) {
	e.syncMu.Lock()
	defer e.syncMu.Unlock()
	if e.store.Snapshot().Paused {
		return store.Run{}, ErrPaused
	}
	routers, err := e.src.Routers(ctx)
	if err != nil {
		e.mu.Lock()
		e.status.LastPoll, e.status.LastPollError = e.now(), err.Error()
		e.mu.Unlock()
		return store.Run{}, fmt.Errorf("read routers: %w", err)
	}
	e.automaticAccess(ctx, routers)
	return e.sync(ctx, trigger, routers)
}

// sync applies the plan for routers and records the run. e.syncMu is held.
func (e *Engine) sync(ctx context.Context, trigger string, routers []traefik.Router) (store.Run, error) {
	e.setSyncing(true)
	defer e.setSyncing(false)

	run := store.Run{ID: store.NewID(), Trigger: trigger, StartedAt: e.now().UTC(), Operations: []store.Operation{}}
	var p Plan
	var err, ingressErr error
	// A route edited in Cloudflare between reading and writing makes the
	// write stop with nothing changed; plan once more from the new list.
	for attempt := 0; ; attempt++ {
		p, err = e.plan(ctx, routers)
		if err != nil {
			run.Result, run.Error, run.FinishedAt = "failed", err.Error(), e.now().UTC()
			st := e.store.Snapshot()
			hosts, _ := Desired(e.cfg, e.cfg.RouterSource(), routers, st)
			setAccessObservation(hosts, st, false, accessIssue(err))
			e.mu.Lock()
			e.fingerprint = ""
			e.accessRead = e.now()
			if len(st.Access) > 0 {
				e.status.Hosts = e.withRoutes(hosts, st)
			}
			e.mu.Unlock()
			e.record(run)
			e.log.Error("sync failed", "trigger", trigger, "error", err)
			return run, err
		}
		if names, total := p.removals(); trigger != TriggerManual && e.cfg.MaxRemovePercent > 0 &&
			len(names) >= minHeldRemovals && len(names)*100 > e.cfg.MaxRemovePercent*total {
			return e.hold(run, p, names, 100*float64(len(names))/float64(total))
		}
		if e.cfg.DryRun {
			return e.dryRun(run, p)
		}
		if err := e.stageHostnameOptions(p); err != nil {
			run.Result, run.Error, run.FinishedAt = "failed", "Could not save hostname settings before changing the tunnel", e.now().UTC()
			e.record(run)
			return run, fmt.Errorf("stage hostname options: %w", err)
		}
		run.Operations, ingressErr = Apply(ctx, e.cf, e.cfg, p, e.log)
		if errors.Is(ingressErr, cloudflare.ErrIngressChanged) && attempt == 0 {
			e.log.Info("the tunnel's routes changed during the sync; planning again")
			continue
		}
		break
	}
	for _, zone := range p.Unreadable {
		run.Operations = append(run.Operations, store.Operation{Kind: "dns", Action: "read", Target: zone,
			Result: "failed", Error: "could not read this zone's DNS records, so its hostnames got no DNS changes"})
	}
	run.FinishedAt = e.now().UTC()
	settleDNS(p.Hosts, run.Operations)
	applied := ingressApplied(run.Operations)
	knowCurrent := !errors.Is(ingressErr, cloudflare.ErrIngressChanged)
	for _, op := range run.Operations {
		if op.Kind == "ingress" && op.Result == "failed" && op.Action == "verify" {
			knowCurrent = false
			break
		}
	}
	var ownershipErr error
	if applied {
		// Do not discard the reviewed public-route gate if only the ingress
		// write landed. A later plan must not publish DNS for a different route.
		snapshot := e.store.Snapshot()
		confirmed := slices.DeleteFunc(slices.Clone(p.managed), func(name string) bool {
			if snapshot.AccessModes[name] != "public" || slices.Contains(snapshot.Managed, name) {
				return false
			}
			return !slices.ContainsFunc(p.Hosts, func(h Host) bool {
				return h.Hostname == name && h.DNS == DNSOK
			})
		})
		ownershipErr = e.remember(confirmed, p.originReceipts)
		if err := ownershipErr; err != nil {
			run.Operations = append(run.Operations, store.Operation{Kind: "state", Action: "save",
				Target: "managed hostnames", Result: "failed", Error: "could not persist managed hostname ownership"})
			run.Error = "Could not persist managed hostname ownership; will retry"
			e.log.Error("could not save the managed hostnames", "error", err)
		}
	}
	run.Result = result(run.Operations)
	if ownershipErr != nil {
		run.Result = "partial"
	}

	st := e.store.Snapshot()
	e.mu.Lock()
	e.accessRead = e.now()
	e.observe(p, st, knowCurrent, applied, !applied)
	run.Published = publishedCount(e.status.Hosts)
	e.status.Warnings = p.Warnings
	e.status.LastSync = run.FinishedAt
	if run.Result != "failed" && run.Result != "partial" {
		e.fingerprint = p.desired
	} else {
		e.fingerprint = "" // try again on the next poll
	}
	e.mu.Unlock()

	if run.Result != "unchanged" || trigger == TriggerManual || trigger == TriggerStartup {
		e.record(run)
	}
	attrs := []any{"trigger", trigger, "result", run.Result, "published", run.Published, "changes", len(run.Operations)}
	if run.Result == "failed" || run.Result == "partial" {
		e.log.Warn("sync finished with errors", attrs...)
		return run, errors.New("some changes failed")
	}
	e.log.Info("sync finished", attrs...)
	return run, nil
}

// hold records a sync that the removal limit stopped. Nothing is changed.
// The fingerprint is kept, so the same router list is not tried again until
// it changes or the dashboard syncs.
func (e *Engine) hold(run store.Run, p Plan, names []string, share float64) (store.Run, error) {
	shown := names
	if len(shown) > 5 {
		shown = append(slices.Clone(shown[:5]), fmt.Sprintf("and %d more", len(names)-5))
	}
	msg := fmt.Sprintf("held back: this sync would remove %d hostnames (%.2f%% of the tunnel's), more than SYNC_MAX_REMOVE_PERCENT=%d allows: %s. Check the router source, then sync from the dashboard to apply it",
		len(names), share, e.cfg.MaxRemovePercent, strings.Join(shown, ", "))
	run.Result, run.Error, run.FinishedAt = "held", msg, e.now().UTC()
	e.mu.Lock()
	e.fingerprint = p.desired
	e.accessRead = e.now()
	e.observe(p, e.store.Snapshot(), true, false, false)
	run.Published = publishedCount(e.status.Hosts)
	e.status.Warnings = append(slices.Clone(p.Warnings), msg)
	e.mu.Unlock()
	e.record(run)
	e.log.Warn("sync held back by the removal limit", "removals", len(names), "percent", share, "limit", e.cfg.MaxRemovePercent)
	return run, errors.New(msg)
}

// dryRun records the changes a sync would make without making them.
func (e *Engine) dryRun(run store.Run, p Plan) (store.Run, error) {
	run.Operations = planned(p)
	run.Result, run.FinishedAt = "unchanged", e.now().UTC()
	if len(run.Operations) > 0 {
		run.Result = "dry-run"
	}
	e.mu.Lock()
	e.fingerprint = p.desired
	e.accessRead = e.now()
	e.observe(p, e.store.Snapshot(), true, false, false)
	run.Published = publishedCount(e.status.Hosts)
	e.status.Warnings = append(slices.Clone(p.Warnings), "DRY_RUN is on: syncs are planned and recorded, and Cloudflare is not changed")
	e.mu.Unlock()
	if run.Result != "unchanged" {
		e.record(run)
	}
	return run, nil
}

// observe updates route status from provider state, not desired state unless
// the ingress apply succeeded. It is called only with e.mu held.
func (e *Engine) observe(p Plan, st store.State, known, applied, failed bool) {
	e.liveKnown, e.ingressFailed = known, failed
	if !known || failed {
		setAccessObservation(p.Hosts, st, false, "Cloudflare Access enforcement could not be verified after the ingress change")
	}
	e.live, e.ours = liveHostnames(p.current, st.ManagedRouteReceipts, st.PendingRouteReceipts), p.priorManaged
	if applied {
		e.live, e.ours = liveHostnames(p.Ingress, p.originReceipts), p.managed
	}
	e.held = map[string]bool{}
	for _, n := range p.IngressHeld {
		e.held[n] = true
	}
	e.status.Hosts = e.withRoutes(p.Hosts, st)
}

func publishedCount(hosts []Host) int {
	n := 0
	for _, h := range hosts {
		if h.Status == StatusPublished && h.Route == RouteLive && (!h.AccessManaged || h.AccessVerified) {
			n++
		}
	}
	return n
}

// planned lists a plan's changes as operations that were not made.
func planned(p Plan) []store.Operation {
	ops := []store.Operation{}
	if p.IngressChanged {
		ops = append(ops, store.Operation{Kind: "ingress", Action: "update", Target: "tunnel ingress",
			Detail: ingressDetail(p), Result: "skipped", Error: "dry run"})
	}
	for _, c := range p.DNS {
		if c.Action == "conflict" {
			continue
		}
		ops = append(ops, store.Operation{Kind: "dns", Action: c.Action, Target: c.Name, Detail: dnsDetail(c),
			Result: "skipped", Error: "dry run"})
	}
	return ops
}

func liveHostnames(rules []cloudflare.IngressRule, receipts ...map[string]store.RouteReceipt) map[string]bool {
	m := map[string]bool{}
	for _, r := range rules {
		host := config.NormalizeHost(r.Hostname)
		if host == "" {
			continue
		}
		if r.Path == "" || slices.ContainsFunc(receipts, func(byHost map[string]store.RouteReceipt) bool {
			rec, ok := byHost[host]
			return ok && rec.Path == r.Path && rec.Digest == ingressDigest(r)
		}) {
			m[host] = true
		}
	}
	return m
}

// ingressApplied reports whether the tunnel now has the planned routes.
func ingressApplied(ops []store.Operation) bool {
	for _, op := range ops {
		if op.Kind == "ingress" && op.Result == "failed" {
			return false
		}
	}
	return true
}

// remember saves the hostnames this service put on the tunnel, so a later
// sync can tell them from routes added outside it.
func (e *Engine) remember(managed []string, receipts map[string]store.RouteReceipt) error {
	st := e.store.Snapshot()
	untracked := slices.ContainsFunc(managed, func(host string) bool { return st.ManagedSince[host].IsZero() })
	if !slices.Equal(st.Managed, managed) || untracked || !sameRouteReceipts(st.ManagedRouteReceipts, receipts) ||
		len(st.PendingRouteReceipts) != 0 {
		if err := e.store.Update(func(s *store.State) error {
			s.TrackManaged(managed, e.now())
			s.ManagedRouteReceipts, s.PendingRouteReceipts = receipts, nil
			return nil
		}); err != nil {
			e.mu.Lock()
			e.managedPending = &managed
			e.mu.Unlock()
			return err
		}
	}
	e.mu.Lock()
	e.managedPending = nil
	e.mu.Unlock()
	return nil
}

// settleDNS moves each host's planned DNS state to what the sync did, so
// the dashboard shows a record as ready once it was created or updated.
func settleDNS(hosts []Host, ops []store.Operation) {
	done := map[string]string{}
	for _, op := range ops {
		if op.Kind != "dns" || (op.Action != "create" && op.Action != "update" && op.Action != "replace") {
			continue
		}
		switch op.Result {
		case "success":
			done[op.Target] = DNSOK
		case "failed":
			done[op.Target] = DNSError
		}
	}
	for i := range hosts {
		if state, ok := done[hosts[i].Hostname]; ok && (hosts[i].DNS == DNSCreate || hosts[i].DNS == DNSUpdate) {
			hosts[i].DNS = state
		}
	}
}

func (e *Engine) setSyncing(v bool) {
	e.mu.Lock()
	e.status.Syncing = v
	e.mu.Unlock()
}

func (e *Engine) record(run store.Run) {
	if err := e.store.AddRun(run); err != nil {
		e.log.Error("could not save sync history", "error", err)
	}
}

func result(ops []store.Operation) string {
	failed, done := 0, 0
	for _, op := range ops {
		switch op.Result {
		case "failed":
			failed++
		case "success":
			done++
		}
	}
	switch {
	case failed > 0 && done == 0:
		return "failed"
	case failed > 0:
		return "partial"
	case done == 0:
		return "unchanged"
	}
	return "success"
}

// undoTimeout bounds putting records back after a failed replace. It runs
// even when the sync's own context has ended.
const undoTimeout = 30 * time.Second

// Apply makes the planned changes: ingress first, so a new hostname has a
// route before its DNS record exists, then DNS creates, updates and
// replaces, then the removal of records no longer published. Each failure
// is recorded. When the ingress update fails, no DNS record is changed,
// because a record pointed at the tunnel would reach a tunnel without the
// route, and a removed one may still be in use. It returns the operations
// and the ingress update's error, if any.
func Apply(ctx context.Context, cf Provider, cfg *config.Config, p Plan, log *slog.Logger) ([]store.Operation, error) {
	ops := []store.Operation{}
	var ingressErr error
	if p.IngressChanged {
		op := store.Operation{Kind: "ingress", Action: "update", Target: "tunnel ingress",
			Detail: ingressDetail(p)}
		if ingressErr = cf.SetIngress(ctx, p.current, p.Ingress); ingressErr != nil {
			op.Result, op.Error = "failed", ingressErr.Error()
		} else {
			op.Result = "success"
		}
		ops = append(ops, op)
	} else if slices.ContainsFunc(p.DNS, func(c DNSChange) bool { return c.Action != "conflict" }) {
		// DNS-only syncs must validate the same planning snapshot as a PUT.
		// If it no longer matches, the caller replans before any write.
		var latest []cloudflare.IngressRule
		latest, ingressErr = cf.Ingress(ctx)
		if ingressErr == nil && !cloudflare.SameIngress(p.current, latest) {
			ingressErr = cloudflare.ErrIngressChanged
		}
		if ingressErr != nil {
			ops = append(ops, store.Operation{Kind: "ingress", Action: "verify", Target: "tunnel ingress",
				Result: "failed", Error: ingressErr.Error()})
		}
	}
	// A successful PUT is not proof Cloudflare kept what was written: it
	// has no version check on this endpoint, so a change made in the
	// Cloudflare dashboard just after the write replaces it, and the JWT gate
	// of a protected host may not be retained. Read the routes back.
	if ingressErr == nil && p.IngressChanged {
		latest, err := cf.Ingress(ctx)
		if err != nil || !cloudflare.SameIngress(latest, p.Ingress) {
			switch {
			case p.advancedEdit:
				ingressErr = errors.New("the updated tunnel route or origin settings could not be verified; DNS was not changed")
			case slices.ContainsFunc(p.Hosts, func(h Host) bool { return h.AccessManaged && h.Status == StatusPublished }):
				ingressErr = errors.New("protected ingress could not be verified after applying; DNS was not changed")
			default:
				ingressErr = errors.New("the tunnel routes read back after the update differ from what was written, perhaps changed in Cloudflare at the same moment; DNS was not changed and the next sync tries again")
			}
			ops[0].Result, ops[0].Error = "failed", ingressErr.Error()
			ops = append(ops, store.Operation{Kind: "ingress", Action: "verify", Target: "tunnel ingress", Result: "failed", Error: ingressErr.Error()})
		}
	}
	proxied := true
	var deletes []DNSChange
	for _, c := range p.DNS {
		if c.Action == "delete" {
			deletes = append(deletes, c)
			continue
		}
		op := store.Operation{Kind: "dns", Action: c.Action, Target: c.Name, Detail: dnsDetail(c)}
		rec := cloudflare.DNSRecord{Type: "CNAME", Name: c.Name, Content: c.To, Proxied: &proxied, TTL: 1,
			Comment: "Managed by pangolin-cloudflare-tunnel"}
		var err error
		switch {
		case c.Action == "conflict":
			op.Result, op.Action = "skipped", "skip"
			op.Error = c.Reason
		case ingressErr != nil:
			op.Result, op.Error = "skipped", "not changed because the tunnel route update failed"
		case c.Action == "create":
			_, err = cf.CreateDNS(ctx, c.ZoneID, rec)
		case c.Action == "update":
			// An update overwrites the whole record, so carry over the tags
			// and, for a record that stays a CNAME, the settings that were
			// set on it in Cloudflare.
			rec.Tags = slices.Clone(c.base.Tags)
			if c.base.Type == "CNAME" {
				rec.Settings = slices.Clone(c.base.Settings)
			}
			if err = verifyDNSMutation(ctx, cf, c); err == nil {
				err = cf.UpdateDNS(ctx, c.ZoneID, c.RecordID, rec)
			}
		case c.Action == "replace":
			err = replace(ctx, cf, c, rec)
		}
		if op.Result == "" {
			op.Result = "success"
			if err != nil {
				op.Result, op.Error = "failed", err.Error()
			}
		}
		ops = append(ops, op)
	}
	for _, c := range deletes {
		op := store.Operation{Kind: "dns", Action: "delete", Target: c.Name, Detail: dnsDetail(c)}
		if ingressErr != nil {
			op.Result, op.Error = "skipped", "kept because the tunnel route update failed"
		} else {
			err := verifyDNSMutation(ctx, cf, c)
			if err == nil {
				err = cf.DeleteDNS(ctx, c.ZoneID, c.RecordID)
			}
			if err != nil {
				op.Result, op.Error = "failed", err.Error()
			} else {
				op.Result = "success"
			}
		}
		ops = append(ops, op)
	}
	for _, op := range ops {
		switch op.Result {
		case "failed":
			log.Warn("change failed", "kind", op.Kind, "action", op.Action, "target", op.Target, "error", op.Error)
		case "success":
			log.Info("changed", "kind", op.Kind, "action", op.Action, "target", op.Target)
		}
	}
	return ops, ingressErr
}

func ingressDetail(p Plan) string {
	s := fmt.Sprintf("%d hostnames", len(p.Ingress)-1)
	if len(p.IngressAdded) > 0 {
		s += fmt.Sprintf(", added %d", len(p.IngressAdded))
	}
	if len(p.IngressRemoved) > 0 {
		s += fmt.Sprintf(", removed %d", len(p.IngressRemoved))
	}
	return s
}

func dnsDetail(c DNSChange) string {
	switch c.Action {
	case "create":
		return "CNAME to " + c.To
	case "update":
		return c.From + " to CNAME " + c.To
	case "delete":
		return c.Type + " " + c.From
	}
	return c.From
}
