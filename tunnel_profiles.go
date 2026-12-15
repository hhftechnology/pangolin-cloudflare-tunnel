package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/profiles"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/server"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

type tunnelRuntime struct {
	cfg    *config.Config
	state  *store.Store
	engine *reconcile.Engine
	cloud  *cloudflare.Client
	cancel context.CancelFunc
	done   chan struct{}
}
type tunnelDirectory struct {
	mu             sync.RWMutex
	registry       *profiles.Store
	base           *config.Config
	source         reconcile.RouterSource
	log            *slog.Logger
	legacy         *profiles.Profile
	runtimes       map[string]*tunnelRuntime
	ctx            context.Context
	wg             sync.WaitGroup
	stopping       bool
	trafficChanged func()
}

func makeTunnelEngine(cfg *config.Config, src reconcile.RouterSource, st *store.Store, log *slog.Logger) (*reconcile.Engine, *cloudflare.Client) {
	cf := cloudflare.New(cfg.CloudflareAPIBase, cfg.CloudflareToken, cfg.CloudflareAccountID, cfg.CloudflareTunnelID)
	e := reconcile.New(cfg, src, cf, st, log)
	if cfg.AccessEnabled() {
		e.UseAccess(cloudflare.New(config.DefaultCloudflareAPI, cfg.AccessToken, cfg.CloudflareAccountID, cfg.CloudflareTunnelID))
	}
	return e, cf
}

func newTunnelDirectory(ctx context.Context, base *config.Config, source reconcile.RouterSource, log *slog.Logger) (*tunnelDirectory, error) {
	if len(base.TunnelProfilesKey) == 0 {
		return nil, nil
	}
	reg, err := profiles.Open(filepath.Join(base.DataDir, "tunnel-profiles.json"), base.TunnelProfilesKey)
	if err != nil {
		return nil, fmt.Errorf("open encrypted tunnel profiles: %w", err)
	}
	d := &tunnelDirectory{registry: reg, base: base, source: source, log: log, ctx: ctx, runtimes: make(map[string]*tunnelRuntime)}
	if base.HasLegacyTunnel() {
		p := profiles.Profile{ID: "default", Label: "Environment tunnel", AccountID: base.CloudflareAccountID,
			TunnelID: base.CloudflareTunnelID, Token: base.CloudflareToken, AccessTeam: base.AccessTeam,
			AccessToken: base.AccessToken, AnalyticsToken: base.AnalyticsToken, Active: true}
		for _, z := range base.Zones {
			p.Zones = append(p.Zones, profiles.Zone{ID: z.ID, Domain: z.Domain})
		}
		d.legacy = &p
	}
	if err := reg.CheckLegacy(d.legacy); err != nil {
		return nil, err
	}
	saved := reg.List()
	for _, p := range saved {
		rt, err := d.build(p, nil)
		if err != nil {
			return nil, fmt.Errorf("open a tunnel profile: %w", err)
		}
		d.runtimes[p.ID] = rt
	}
	return d, nil
}

func (d *tunnelDirectory) build(p profiles.Profile, st *store.Store) (*tunnelRuntime, error) {
	cfg := *d.base
	cfg.CloudflareToken, cfg.CloudflareAccountID, cfg.CloudflareTunnelID = p.Token, p.AccountID, p.TunnelID
	cfg.AccessToken, cfg.AccessTeam = p.AccessToken, p.AccessTeam
	cfg.AnalyticsToken = p.AnalyticsToken
	cfg.CloudflareAPIBase = config.DefaultCloudflareAPI
	cfg.TunnelProfilesKey = nil
	cfg.Zones = make([]config.Zone, 0, len(p.Zones))
	for _, z := range p.Zones {
		cfg.Zones = append(cfg.Zones, config.Zone{ID: z.ID, Domain: z.Domain})
	}
	cfg.DNSOverwrite, cfg.EnableDNSCleanup, cfg.OriginNoTLSVerify = false, false, false
	cfg.IsolatedTunnelProfile = true
	root, err := filepath.EvalSymlinks(d.base.DataDir)
	if err != nil {
		return nil, errors.New("the profile data directory is unavailable")
	}
	parent := filepath.Join(root, "tunnel-profile-state")
	cfg.DataDir = filepath.Join(parent, p.ID)
	for _, dir := range []string{parent, cfg.DataDir} {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, errors.New("could not create a private profile state directory")
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
			return nil, errors.New("profile state must use private directories, not symbolic links")
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if st == nil {
		var err error
		st, _, err = store.Open(cfg.DataDir)
		if err != nil || !st.Persistent() {
			return nil, errors.New("the tunnel profile needs writable persistent state")
		}
	}
	st.SetManagedChangeHook(d.trafficChanged)
	e, cf := makeTunnelEngine(&cfg, d.source, st, d.log.With("profile", p.ID))
	return &tunnelRuntime{cfg: &cfg, state: st, engine: e, cloud: cf}, nil
}

func (d *tunnelDirectory) startSaved() {
	for _, p := range d.registry.List() {
		if p.Active {
			d.start(d.runtimes[p.ID])
		}
	}
}

func (d *tunnelDirectory) waitForShutdown() {
	d.mu.Lock()
	d.stopping = true
	d.mu.Unlock()
	d.wg.Wait()
}

func (d *tunnelDirectory) start(rt *tunnelRuntime) {
	ctx, cancel := context.WithCancel(d.ctx)
	rt.cancel = cancel
	rt.done = make(chan struct{})
	d.wg.Go(func() { defer close(rt.done); rt.engine.Run(ctx) })
}

func (d *tunnelDirectory) List() []server.ProfileView {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := []server.ProfileView{}
	if d.legacy != nil {
		v := server.ProfileInfo(*d.legacy)
		v.Legacy = true
		out = append(out, v)
	}
	for _, p := range d.registry.List() {
		out = append(out, server.ProfileInfo(p))
	}
	return out
}
func (d *tunnelDirectory) With(id string, fn func(server.ProfileScope)) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	p, ok := d.registry.Get(id)
	if rt := d.runtimes[id]; ok && rt != nil {
		fn(server.ProfileScope{Config: rt.cfg, Store: rt.state, Engine: rt.engine, Active: p.Active})
		return true
	}
	return false
}
func (d *tunnelDirectory) Create(input profiles.Profile) (server.ProfileView, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p, err := d.registry.Create(input, d.legacy)
	if err != nil {
		return server.ProfileView{}, err
	}
	d.invalidateTraffic()
	rt, err := d.build(p, nil)
	if err != nil {
		return server.ProfileView{}, errors.New("profile is saved inactive; writable profile state must be restored before activation")
	}
	d.runtimes[p.ID] = rt
	return server.ProfileInfo(p), nil
}
func (d *tunnelDirectory) Update(id string, edit server.ProfileEdit) (server.ProfileView, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	cur, ok := d.registry.Get(id)
	if !ok {
		return server.ProfileView{}, errors.New("tunnel profile not found or managed by environment")
	}
	changing := edit.Token != "" || edit.AccessToken != "" || edit.AccessTeam != ""
	if cur.Active && changing {
		return server.ProfileView{}, errors.New("deactivate this tunnel before replacing credentials")
	}
	if (edit.AccessTeam == "") != (edit.AccessToken == "") {
		return server.ProfileView{}, errors.New("supply both the team and token when changing Access settings")
	}
	saved, err := d.registry.Update(id, func(p *profiles.Profile) error {
		if edit.Label != "" {
			p.Label = edit.Label
		}
		if edit.Token != "" {
			p.Token = edit.Token
		}
		if edit.AnalyticsToken != "" {
			p.AnalyticsToken = edit.AnalyticsToken
		}
		if edit.AccessToken != "" {
			p.AccessToken, p.AccessTeam = edit.AccessToken, edit.AccessTeam
		}
		return nil
	})
	if err != nil {
		return server.ProfileView{}, err
	}
	d.invalidateTraffic()
	if changing || d.runtimes[id] == nil {
		var st *store.Store
		if rt := d.runtimes[id]; rt != nil {
			st = rt.state
		}
		delete(d.runtimes, id)
		rt, err := d.build(saved, st)
		if err != nil {
			return server.ProfileView{}, errors.New("profile updated but could not be loaded; leave inactive")
		}
		d.runtimes[id] = rt
	}
	return server.ProfileInfo(saved), nil
}
func (d *tunnelDirectory) SetActive(ctx context.Context, id string, active bool) (server.ProfileView, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	cur, ok := d.registry.Get(id)
	if !ok {
		return server.ProfileView{}, errors.New("tunnel profile not found or managed by environment")
	}
	if cur.Active == active {
		return server.ProfileInfo(cur), nil
	}
	rt := d.runtimes[id]
	if rt == nil {
		var err error
		rt, err = d.build(cur, nil)
		if err != nil {
			return server.ProfileView{}, err
		}
		d.runtimes[id] = rt
	}
	if active {
		// Provider checks are read-only and must not block other profiles.
		d.mu.Unlock()
		err := verifyActivation(ctx, rt)
		d.mu.Lock()
		if err != nil {
			return server.ProfileView{}, err
		}
		if d.stopping || d.ctx.Err() != nil {
			return server.ProfileView{}, errors.New("the dashboard is shutting down")
		}
		if d.runtimes[id] != rt {
			return server.ProfileView{}, errors.New("profile changed during preview; retry activation")
		}
		if latest, ok := d.registry.Get(id); ok && latest.Active {
			return server.ProfileInfo(latest), nil
		}
	}
	next, err := d.registry.Update(id, func(p *profiles.Profile) error { p.Active = active; return nil })
	if err != nil {
		return server.ProfileView{}, err
	}
	d.invalidateTraffic()
	if active {
		d.start(rt)
	} else if rt.cancel != nil {
		rt.cancel()
		<-rt.done
		rt.cancel = nil
	}
	return server.ProfileInfo(next), nil
}

func (d *tunnelDirectory) invalidateTraffic() {
	if d.trafficChanged != nil {
		d.trafficChanged()
	}
}

func verifyActivation(ctx context.Context, rt *tunnelRuntime) error {
	if err := rt.cloud.VerifyZoneBindings(ctx, rt.cfg.Zones); err != nil {
		return errors.New("zone verification failed; check the selected domain, account, and the token's Zone Read permission")
	}
	plan, err := rt.engine.Preview(ctx)
	if err != nil {
		return fmt.Errorf("activation preview failed: %w", err)
	}
	if len(plan.Unreadable) > 0 {
		return errors.New("cannot activate while Cloudflare DNS cannot be read")
	}
	return nil
}

// dashboardOnlyEngine lets administrators reach settings before the first
// profile is added; it cannot run or mutate Cloudflare.
type dashboardOnlyEngine struct{}

func (dashboardOnlyEngine) Status() reconcile.Status {
	return reconcile.Status{Hosts: []reconcile.Host{}, Warnings: []string{}}
}
func (dashboardOnlyEngine) Healthy() bool      { return true }
func (dashboardOnlyEngine) Trigger(string)     {}
func (dashboardOnlyEngine) Exclusive(f func()) { f() }
func (dashboardOnlyEngine) SyncNow(context.Context, string) (store.Run, error) {
	return store.Run{}, errors.New("select an active tunnel profile")
}
func (dashboardOnlyEngine) Preview(context.Context) (reconcile.Plan, error) {
	return reconcile.Plan{}, errors.New("select a tunnel profile")
}
