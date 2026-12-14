package reconcile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	SetIngress(ctx context.Context, rules []cloudflare.IngressRule) error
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
	cfg   *config.Config
	src   RouterSource
	cf    Provider
	store *store.Store
	log   *slog.Logger
	now   func() time.Time

	trigger chan string
	syncMu  sync.Mutex // one reconcile at a time

	mu          sync.RWMutex
	status      Status
	fingerprint string
	tunnelRead  time.Time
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
		synced := e.Poll(ctx, reason, force)
		if synced && e.cfg.ResyncInterval > 0 {
			nextResync = e.now().Add(e.cfg.ResyncInterval)
			e.mu.Lock()
			e.status.NextResync = nextResync
			e.mu.Unlock()
		}
		reason = ""
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case reason = <-e.trigger:
		}
	}
}

// Poll reads routers and syncs when they changed or force is set. It
// returns whether a full sync ran successfully.
func (e *Engine) Poll(ctx context.Context, trigger string, force bool) bool {
	e.refreshTunnel(ctx, force)
	routers, err := e.src.Routers(ctx)
	now := e.now()
	if err != nil {
		// Never touch Cloudflare when the router list is unknown: an
		// empty list would remove every published hostname.
		e.mu.Lock()
		e.status.LastPoll, e.status.LastPollError = now, err.Error()
		e.mu.Unlock()
		e.log.Warn("could not read routers; Cloudflare left unchanged", "source", e.cfg.RouterSource(), "error", err)
		return false
	}
	st := e.store.Snapshot()
	hosts, ingress := Desired(e.cfg, e.cfg.RouterSource(), routers, st)
	fp := canonical(ingress)

	e.mu.Lock()
	e.status.LastPoll, e.status.LastPollError, e.status.Routers = now, "", len(routers)
	changed := fp != e.fingerprint
	// Keep the DNS state found by the last sync; only a sync reads DNS.
	prev := map[string]string{}
	for _, h := range e.status.Hosts {
		prev[h.Hostname] = h.DNS
	}
	for i := range hosts {
		if hosts[i].Status == StatusPublished {
			hosts[i].DNS = prev[hosts[i].Hostname]
		}
	}
	e.status.Hosts = hosts
	e.mu.Unlock()

	if st.Paused || (!changed && !force) {
		return false
	}
	_, err = e.Sync(ctx, trigger, routers)
	return err == nil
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

// ErrPaused is returned by Sync while syncing is paused.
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
	current, err := e.cf.Ingress(ctx)
	if err != nil {
		return Plan{}, fmt.Errorf("read tunnel ingress: %w", err)
	}
	others := OtherRules(e.cfg, current, hosts, st.Managed, st.Rules)
	p := Plan{Hosts: hosts, Ingress: WithOtherRules(ingress, others), DNS: []DNSChange{}, Warnings: []string{},
		desired: canonical(ingress)}
	for _, r := range others {
		if !slices.Contains(p.IngressKept, r.Hostname) {
			p.IngressKept = append(p.IngressKept, r.Hostname)
		}
	}
	p.IngressChanged, p.IngressAdded, p.IngressRemoved = DiffIngress(current, p.Ingress)
	dns, warnings := PlanDNS(ctx, e.cfg, e.cf, p.Hosts, p.IngressKept)
	if dns != nil {
		p.DNS = dns
	}
	p.Warnings = append(p.Warnings, warnings...)
	p.fill()
	return p, nil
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
}

// SyncNow reads routers and syncs, even when nothing changed.
func (e *Engine) SyncNow(ctx context.Context, trigger string) (store.Run, error) {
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
	return e.Sync(ctx, trigger, routers)
}

// Sync applies the plan for routers and records the run.
func (e *Engine) Sync(ctx context.Context, trigger string, routers []traefik.Router) (store.Run, error) {
	e.syncMu.Lock()
	defer e.syncMu.Unlock()
	e.setSyncing(true)
	defer e.setSyncing(false)

	run := store.Run{ID: store.NewID(), Trigger: trigger, StartedAt: e.now().UTC(), Operations: []store.Operation{}}
	p, err := e.plan(ctx, routers)
	if err != nil {
		run.Result, run.Error, run.FinishedAt = "failed", err.Error(), e.now().UTC()
		e.record(run)
		e.log.Error("sync failed", "trigger", trigger, "error", err)
		return run, err
	}
	run.Operations = Apply(ctx, e.cf, e.cfg, p, e.log)
	run.FinishedAt = e.now().UTC()
	settleDNS(p.Hosts, run.Operations)
	for _, h := range p.Hosts {
		if h.Status == StatusPublished {
			run.Published++
		}
	}
	run.Result = result(run.Operations)
	if ingressApplied(run.Operations) {
		e.remember(p.Ingress, p.IngressKept)
	}

	e.mu.Lock()
	e.status.Hosts = p.Hosts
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
func (e *Engine) remember(ingress []cloudflare.IngressRule, kept []string) {
	managed := []string{}
	for _, r := range ingress {
		if r.Hostname != "" && !slices.Contains(kept, r.Hostname) && !slices.Contains(managed, r.Hostname) {
			managed = append(managed, r.Hostname)
		}
	}
	slices.Sort(managed)
	if slices.Equal(e.store.Snapshot().Managed, managed) {
		return
	}
	if err := e.store.Update(func(s *store.State) error { s.Managed = managed; return nil }); err != nil {
		e.log.Error("could not save the managed hostnames", "error", err)
	}
}

// settleDNS moves each host's planned DNS state to what the sync did, so
// the dashboard shows a record as ready once it was created or updated.
func settleDNS(hosts []Host, ops []store.Operation) {
	done := map[string]string{}
	for _, op := range ops {
		if op.Kind != "dns" || (op.Action != "create" && op.Action != "update") {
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

// Apply makes the planned changes: ingress first, so a new hostname has a
// route before its DNS record exists, then DNS creates and updates, then
// deletes. It never stops early; each failure is recorded.
func Apply(ctx context.Context, cf Provider, cfg *config.Config, p Plan, log *slog.Logger) []store.Operation {
	ops := []store.Operation{}
	ingressOK := true
	if p.IngressChanged {
		op := store.Operation{Kind: "ingress", Action: "update", Target: "tunnel ingress",
			Detail: ingressDetail(p)}
		if err := cf.SetIngress(ctx, p.Ingress); err != nil {
			op.Result, op.Error, ingressOK = "failed", err.Error(), false
		} else {
			op.Result = "success"
		}
		ops = append(ops, op)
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
		switch c.Action {
		case "conflict":
			op.Result, op.Action = "skipped", "skip"
			op.Error = c.Reason
		case "create":
			_, err = cf.CreateDNS(ctx, c.ZoneID, rec)
		case "update":
			err = cf.UpdateDNS(ctx, c.ZoneID, c.RecordID, rec)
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
		// A stale record still routes through the tunnel; if the ingress
		// update failed, the old route may still need it.
		if !ingressOK && c.Reason == "no longer published" {
			op.Result, op.Error = "skipped", "kept because the ingress update failed"
		} else if err := cf.DeleteDNS(ctx, c.ZoneID, c.RecordID); err != nil {
			op.Result, op.Error = "failed", err.Error()
		} else {
			op.Result = "success"
		}
		ops = append(ops, op)
	}
	for _, op := range ops {
		if op.Result == "failed" {
			log.Warn("change failed", "kind", op.Kind, "action", op.Action, "target", op.Target, "error", op.Error)
		} else if op.Result == "success" {
			log.Info("changed", "kind", op.Kind, "action", op.Action, "target", op.Target)
		}
	}
	return ops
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
