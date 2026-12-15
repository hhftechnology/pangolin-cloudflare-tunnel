// Package server serves the dashboard and its JSON API.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/updates"
)

// Engine is the part of the sync engine the API uses.
type Engine interface {
	Status() reconcile.Status
	Healthy() bool
	Trigger(reason string)
	SyncNow(ctx context.Context, trigger string) (store.Run, error)
	Preview(ctx context.Context) (reconcile.Plan, error)
	// Exclusive runs fn while no sync runs, and before any later one.
	Exclusive(fn func())
}

// Options configures the server.
type Options struct {
	Config   *config.Config
	Engine   Engine
	Store    *store.Store
	Log      *slog.Logger
	UI       fs.FS
	Version  string
	Profiles ProfileDirectory
	Updates  func() updates.Status
	Traffic  TrafficSnapshots
	Now      func() time.Time
}

const (
	maxBody     = 64 << 10
	syncTimeout = 2 * time.Minute
)

// Server is an http.Handler.
type Server struct {
	opt             Options
	auth            *auth
	mux             *http.ServeMux
	accessReviews   accessReviews
	accessChanges   accessChangeReviews
	profileMu       sync.Mutex
	profileHandlers map[string]*Server
	proxyHint       sync.Once
}

// New builds the handler. When the dashboard is disabled only /healthz is served.
func New(opt Options) *Server {
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	d := opt.Config.Dashboard
	s := &Server{opt: opt, auth: newAuth(d, opt.Now), mux: http.NewServeMux(), profileHandlers: make(map[string]*Server)}
	s.mux.HandleFunc("GET /healthz", s.healthz)
	if !d.Enabled() {
		return s
	}
	s.mux.HandleFunc("GET /api/session", s.session)
	s.mux.HandleFunc("POST /api/login", s.login)
	s.mux.HandleFunc("POST /api/logout", s.logout)
	s.mux.Handle("GET /api/profiles", s.private(s.listProfiles))
	s.mux.Handle("POST /api/profiles", s.private(s.createProfile))
	s.mux.Handle("PUT /api/profiles/{id}", s.private(s.updateProfile))
	s.mux.Handle("POST /api/profiles/{id}/activate", s.private(s.activateProfile))
	s.mux.Handle("POST /api/profiles/{id}/deactivate", s.private(s.deactivateProfile))
	s.mux.Handle("GET /api/updates", s.private(s.updates))
	s.mux.Handle("GET /api/traffic", s.private(s.trafficTree))
	s.mux.Handle("GET /api/traffic/series", s.private(s.trafficSeries))
	s.mux.Handle("GET /api/state", s.private(s.state))
	s.mux.Handle("GET /api/plan", s.private(s.plan))
	s.mux.Handle("POST /api/sync", s.private(s.sync))
	s.mux.Handle("PUT /api/pause", s.private(s.pause))
	s.mux.Handle("PUT /api/hosts/{hostname}", s.private(s.putHost))
	s.mux.Handle("DELETE /api/hosts/{hostname}", s.private(s.deleteHost))
	s.mux.Handle("POST /api/rules", s.private(s.createRule))
	s.mux.Handle("GET /api/access/policies", s.private(s.accessPolicies))
	s.mux.Handle("GET /api/hostname-defaults", s.private(s.hostnameDefaults))
	s.mux.Handle("PUT /api/hostname-defaults", s.private(s.setHostnameDefaults))
	s.mux.Handle("POST /api/access/preview", s.private(s.accessPreview))
	s.mux.Handle("POST /api/access/apply", s.private(s.accessApply))
	s.mux.Handle("GET /api/access/controls", s.private(s.accessControls))
	s.mux.Handle("PUT /api/access/default", s.private(s.accessDefault))
	s.mux.Handle("PUT /api/access/exclusion", s.private(s.accessExclusion))
	s.mux.Handle("POST /api/access/change-preview", s.private(s.accessChangePreview))
	s.mux.Handle("POST /api/access/change-apply", s.private(s.accessChangeApply))
	s.mux.Handle("PUT /api/rules/{id}", s.private(s.updateRule))
	s.mux.Handle("DELETE /api/rules/{id}", s.private(s.deleteRule))
	s.mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	s.mux.HandleFunc("/", s.static)
	return s
}

// ServeHTTP adds security headers to every response.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
		"img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; "+
		"frame-ancestors 'none'; form-action 'self'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
	if strings.HasPrefix(r.URL.Path, "/api/") {
		h.Set("Cache-Control", "no-store")
	}
	if r.URL.Path != "/healthz" && !s.hostAllowed(r.Host) {
		writeError(w, http.StatusMisdirectedRequest, "this dashboard does not answer to that host name; add it to DASHBOARD_HOSTS")
		return
	}
	if !s.serveProfile(w, r) {
		s.mux.ServeHTTP(w, r)
	}
}

func (s *Server) updates(w http.ResponseWriter, _ *http.Request) {
	if s.opt.Updates == nil {
		writeJSON(w, http.StatusOK, updates.Status{})
		return
	}
	writeJSON(w, http.StatusOK, s.opt.Updates())
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	if s.opt.Engine.Healthy() {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unhealthy"})
}

// hostAllowed blocks DNS rebinding. A page on another site can point its own
// name at the dashboard's address, but the browser still sends that name as
// Host. IP addresses and localhost cannot be rebound, so they always pass.
// Other names must be listed in DASHBOARD_HOSTS when sign-in is off, or
// when the operator lists any names at all.
func (s *Server) hostAllowed(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = config.NormalizeHost(strings.Trim(host, "[]"))
	if _, err := netip.ParseAddr(host); err == nil || host == "localhost" {
		return true
	}
	d := s.opt.Config.Dashboard
	if slices.Contains(d.Hosts, host) {
		return true
	}
	return d.Auth != config.AuthNone && len(d.Hosts) == 0
}

// providerError logs the detail of an upstream failure and returns a short
// message with a reference the operator can find in the service log.
func (s *Server) providerError(w http.ResponseWriter, what string, err error) {
	ref := randomToken()[:10]
	s.opt.Log.Error(what+" failed", "reference", ref, "error", err)
	writeError(w, http.StatusBadGateway, fmt.Sprintf("%s failed; the service log has the detail under reference %s", what, ref))
}

// private requires a session, and for writes a matching CSRF token and a
// same-origin request.
func (s *Server) private(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		csrf, ok := s.auth.csrfFor(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "sign in to continue")
			return
		}
		if r.Method != http.MethodGet {
			if !sameOrigin(r) || !tokensEqual(r.Header.Get(csrfHeader), csrf) {
				writeError(w, http.StatusForbidden, "the request was refused; reload the page and try again")
				return
			}
		}
		next(w, r)
	})
}

// sameOrigin rejects writes whose Origin header names another site.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return r.Header.Get("Sec-Fetch-Site") == "" || r.Header.Get("Sec-Fetch-Site") == "same-origin"
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

type sessionResponse struct {
	Authenticated bool   `json:"authenticated"`
	AuthMode      string `json:"authMode"`
	CSRFToken     string `json:"csrfToken,omitempty"`
	Version       string `json:"version"`
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	csrf, ok := s.auth.csrfFor(r)
	resp := sessionResponse{Authenticated: ok, AuthMode: s.opt.Config.Dashboard.Auth, Version: s.opt.Version}
	if ok {
		resp.CSRFToken = csrf
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.auth.none {
		writeError(w, http.StatusBadRequest, "sign-in is turned off")
		return
	}
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "the request was refused")
		return
	}
	ip := s.auth.clientIP(r)
	if r.Header.Get("X-Forwarded-For") != "" && len(s.auth.trusted) == 0 {
		s.proxyHint.Do(func() {
			s.opt.Log.Warn("dashboard sign-ins arrive through a proxy; set DASHBOARD_TRUSTED_PROXIES so a lockout counts each visitor, not the proxy")
		})
	}
	if wait := s.auth.lockedOut(ip); wait > 0 {
		w.Header().Set("Retry-After", fmt.Sprint(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "too many failed sign-ins; try again in a few minutes")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !s.auth.checkPassword(body.Password) {
		s.auth.recordFailure(ip)
		s.opt.Log.Warn("failed dashboard sign-in", "ip", ip)
		time.Sleep(loginSlowdown)
		writeError(w, http.StatusUnauthorized, "wrong password")
		return
	}
	token, sess := s.auth.newSession(ip)
	http.SetCookie(w, s.auth.cookie(r, token, int(sessionTTL.Seconds())))
	writeJSON(w, http.StatusOK, sessionResponse{Authenticated: true, AuthMode: s.opt.Config.Dashboard.Auth,
		CSRFToken: sess.csrf, Version: s.opt.Version})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if token, sess, ok := s.auth.lookup(r); ok {
		if !tokensEqual(r.Header.Get(csrfHeader), sess.csrf) {
			writeError(w, http.StatusForbidden, "the request was refused")
			return
		}
		s.auth.drop(token)
	}
	http.SetCookie(w, s.auth.cookie(r, "", -1))
	w.WriteHeader(http.StatusNoContent)
}

// Settings is the configuration shown in the dashboard. It never holds
// the API token or the dashboard password.
type Settings struct {
	AccountID         string        `json:"accountId"`
	TunnelID          string        `json:"tunnelId"`
	TunnelTarget      string        `json:"tunnelTarget"`
	Zones             []config.Zone `json:"zones"`
	RouterSource      string        `json:"routerSource"`
	RouterEndpoint    string        `json:"routerEndpoint"`
	Entrypoints       []string      `json:"entrypoints"`
	ServiceEndpoint   string        `json:"serviceEndpoint"`
	SkipTLSRoutes     bool          `json:"skipTLSRoutes"`
	OriginNoTLSVerify bool          `json:"originNoTLSVerify"`
	PollSeconds       float64       `json:"pollSeconds"`
	ResyncSeconds     float64       `json:"resyncSeconds"`
	IgnorePatterns    []string      `json:"ignorePatterns"`
	DNSCleanup        bool          `json:"dnsCleanup"`
	DNSOverwrite      bool          `json:"dnsOverwrite"`
	DryRun            bool          `json:"dryRun"`
	MaxRemovePercent  int           `json:"maxRemovePercent"`
	Persistent        bool          `json:"persistent"`
	AuthMode          string        `json:"authMode"`
	AccessSetup       bool          `json:"accessSetup"`
	Version           string        `json:"version"`
	Warnings          []string      `json:"warnings"`
}

func (s *Server) settings() Settings {
	c := s.opt.Config
	endpoint := c.TraefikAPIEndpoint
	if c.RouterSource() == "pangolin" {
		endpoint = c.PangolinAPIEndpoint
	}
	patterns := []string{}
	for _, p := range c.IgnorePatterns {
		patterns = append(patterns, p.String())
	}
	return Settings{
		AccountID: c.CloudflareAccountID, TunnelID: c.CloudflareTunnelID, TunnelTarget: c.TunnelTarget(),
		Zones: append([]config.Zone{}, c.Zones...), RouterSource: c.RouterSource(), RouterEndpoint: config.RedactedEndpoint(endpoint),
		Entrypoints: append([]string{}, c.TraefikEntrypoints...), ServiceEndpoint: c.TraefikServiceEndpoint,
		SkipTLSRoutes: c.SkipTLSRoutes, OriginNoTLSVerify: c.OriginNoTLSVerify,
		PollSeconds: c.PollInterval.Seconds(), ResyncSeconds: c.ResyncInterval.Seconds(),
		IgnorePatterns: patterns, DNSCleanup: c.EnableDNSCleanup, DNSOverwrite: c.DNSOverwrite,
		DryRun: c.DryRun, MaxRemovePercent: c.MaxRemovePercent,
		Persistent: s.opt.Store.Persistent(), AuthMode: c.Dashboard.Auth, Version: s.opt.Version, AccessSetup: s.accessEngine() != nil,
		Warnings: append([]string{}, c.Warnings...),
	}
}

type stateResponse struct {
	Status    reconcile.Status              `json:"status"`
	Rules     []store.Rule                  `json:"rules"`
	Overrides map[string]store.HostOverride `json:"overrides"`
	History   []store.Run                   `json:"history"`
	Settings  Settings                      `json:"settings"`
	Healthy   bool                          `json:"healthy"`
}

func (s *Server) state(w http.ResponseWriter, _ *http.Request) {
	st := s.opt.Store.Snapshot()
	writeJSON(w, http.StatusOK, stateResponse{
		Status: s.opt.Engine.Status(), Rules: st.Rules, Overrides: st.Overrides, History: st.History,
		Settings: s.settings(), Healthy: s.opt.Engine.Healthy(),
	})
}

func (s *Server) plan(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), syncTimeout)
	defer cancel()
	p, err := s.opt.Engine.Preview(ctx)
	if err != nil {
		s.providerError(w, "the preview", err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) sync(w http.ResponseWriter, r *http.Request) {
	// Keep syncing if the browser goes away; the run is recorded either way.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), syncTimeout)
	defer cancel()
	run, err := s.opt.Engine.SyncNow(ctx, reconcile.TriggerManual)
	switch {
	case errors.Is(err, reconcile.ErrPaused):
		writeError(w, http.StatusConflict, "syncing is paused; resume it first")
	case err != nil && run.ID == "":
		s.providerError(w, "the sync", err)
	default:
		writeJSON(w, http.StatusOK, run)
	}
}

func (s *Server) pause(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paused *bool `json:"paused"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.Paused == nil {
		writeError(w, http.StatusBadRequest, "paused is required")
		return
	}
	// Save the pause between syncs, so once it is acknowledged no sync that
	// was already waiting can change Cloudflare.
	saved := false
	s.opt.Engine.Exclusive(func() {
		saved = s.update(w, func(st *store.State) error { st.Paused = *body.Paused; return nil })
	})
	if !saved {
		return
	}
	if !*body.Paused {
		s.opt.Engine.Trigger(reconcile.TriggerSettings)
	}
	s.opt.Log.Info("syncing paused changed", "paused", *body.Paused)
	writeJSON(w, http.StatusOK, map[string]bool{"paused": *body.Paused})
}

func (s *Server) putHost(w http.ResponseWriter, r *http.Request) {
	host := config.NormalizeHost(r.PathValue("hostname"))
	if !config.ValidPublicName(host) {
		writeError(w, http.StatusBadRequest, "not a valid hostname")
		return
	}
	var o store.HostOverride
	if !readJSON(w, r, &o) {
		return
	}
	if err := validOriginOptions(o.OriginOptions); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !o.OriginOptions.Empty() && !s.opt.Store.Persistent() {
		writeError(w, http.StatusForbidden, "origin settings require persistent dashboard state")
		return
	}
	if !s.update(w, func(st *store.State) error {
		if reservedByAccess(st, host) {
			return errAccessOwned
		}
		if o.Empty() {
			delete(st.Overrides, host)
		} else {
			st.Overrides[host] = o
		}
		return nil
	}) {
		return
	}
	s.opt.Engine.Trigger(reconcile.TriggerSettings)
	writeJSON(w, http.StatusOK, o)
}

func (s *Server) deleteHost(w http.ResponseWriter, r *http.Request) {
	host := config.NormalizeHost(r.PathValue("hostname"))
	if !s.update(w, func(st *store.State) error {
		if reservedByAccess(st, host) {
			return errAccessOwned
		}
		delete(st.Overrides, host)
		return nil
	}) {
		return
	}
	s.opt.Engine.Trigger(reconcile.TriggerSettings)
	w.WriteHeader(http.StatusNoContent)
}

type ruleInput struct {
	Hostname      string                   `json:"hostname"`
	Service       string                   `json:"service"`
	NoTLSVerify   bool                     `json:"noTLSVerify"`
	HTTP2Origin   bool                     `json:"http2Origin"`
	Disabled      bool                     `json:"disabled"`
	Path          string                   `json:"path"`
	OriginOptions cloudflare.OriginOptions `json:"originOptions,omitzero"`
}

var serviceSchemes = []string{"http", "https", "tcp", "ssh", "rdp", "smb"}

var hostPort = regexp.MustCompile(`^[A-Za-z0-9._-]+(:[0-9]{1,5})?$|^\[[0-9A-Fa-f:.]+\](:[0-9]{1,5})?$`)

// validService accepts origin URLs cloudflared understands.
func validService(s string) error {
	if s == "http_status:404" || s == "hello_world" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || !slices.Contains(serviceSchemes, u.Scheme) || u.Host == "" || !hostPort.MatchString(u.Host) {
		return errors.New("service must be a URL such as http://192.168.1.10:8080, https://app:443 or tcp://db:5432")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("service must not include a user, path or query")
	}
	return nil
}

func (s *Server) checkRule(in *ruleInput) error {
	in.Hostname = config.NormalizeHost(in.Hostname)
	in.Service = strings.TrimSpace(in.Service)
	if !config.ValidHostname(in.Hostname) {
		return errors.New("enter a full hostname such as app.example.com")
	}
	if _, ok := s.opt.Config.ZoneFor(in.Hostname); !ok {
		return errors.New("no configured Cloudflare zone covers this hostname")
	}
	if err := validService(in.Service); err != nil {
		return err
	}
	if err := validateRoutePath(in.Hostname, in.Service, in.Path); err != nil {
		return err
	}
	if (in.Path != "" || !in.OriginOptions.Empty()) && !s.opt.Store.Persistent() {
		return errors.New("origin settings and path routes require persistent dashboard state")
	}
	return validOriginOptions(in.OriginOptions)
}

func (s *Server) createRule(w http.ResponseWriter, r *http.Request) {
	var in ruleInput
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.checkRule(&in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rule := store.Rule{ID: store.NewID(), Hostname: in.Hostname, Service: in.Service, NoTLSVerify: in.NoTLSVerify,
		HTTP2Origin: in.HTTP2Origin, Disabled: in.Disabled, CreatedAt: s.opt.Now().UTC(), Path: in.Path, OriginOptions: in.OriginOptions}
	if !s.update(w, func(st *store.State) error {
		if reservedByAccess(st, rule.Hostname) || slices.ContainsFunc(st.Rules, func(x store.Rule) bool { return x.Hostname == rule.Hostname }) {
			return errConflict
		}
		if len(st.Rules) >= 500 {
			return errors.New("there are already 500 rules")
		}
		st.Rules = append(st.Rules, rule)
		return nil
	}) {
		return
	}
	s.opt.Engine.Trigger(reconcile.TriggerSettings)
	writeJSON(w, http.StatusCreated, rule)
}

var (
	errConflict    = errors.New("a rule for this hostname already exists")
	errAccessOwned = errors.New("the verified Cloudflare Access flow owns this hostname")
	errNotFound    = errors.New("rule not found")
)

func (s *Server) updateRule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in ruleInput
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.checkRule(&in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var out store.Rule
	if !s.update(w, func(st *store.State) error {
		i := slices.IndexFunc(st.Rules, func(x store.Rule) bool { return x.ID == id })
		if i < 0 {
			return errNotFound
		}
		if reservedByAccess(st, in.Hostname) || slices.ContainsFunc(st.Rules, func(x store.Rule) bool { return x.ID != id && x.Hostname == in.Hostname }) {
			return errConflict
		}
		r := &st.Rules[i]
		if reservedByAccess(st, r.Hostname) {
			return errAccessOwned
		}
		r.Path, r.OriginOptions = in.Path, in.OriginOptions
		r.Hostname, r.Service, r.NoTLSVerify, r.HTTP2Origin, r.Disabled = in.Hostname, in.Service, in.NoTLSVerify, in.HTTP2Origin, in.Disabled
		out = *r
		return nil
	}) {
		return
	}
	s.opt.Engine.Trigger(reconcile.TriggerSettings)
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.update(w, func(st *store.State) error {
		n := len(st.Rules)
		if i := slices.IndexFunc(st.Rules, func(x store.Rule) bool { return x.ID == id }); i >= 0 && reservedByAccess(st, st.Rules[i].Hostname) {
			return errAccessOwned
		}
		st.Rules = slices.DeleteFunc(st.Rules, func(x store.Rule) bool { return x.ID == id })
		if len(st.Rules) == n {
			return errNotFound
		}
		return nil
	}) {
		return
	}
	s.opt.Engine.Trigger(reconcile.TriggerSettings)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) update(w http.ResponseWriter, fn func(*store.State) error) bool {
	err := s.opt.Store.Update(fn)
	switch {
	case err == nil:
		return true
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errConflict), errors.Is(err, errAccessOwned):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.opt.Log.Error("could not save settings", "error", err)
		writeError(w, http.StatusInternalServerError, "could not save the change")
	}
	return false
}

// static serves the built dashboard. Unknown paths get index.html so the
// app's own routes work on reload.
func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.opt.UI == nil {
		http.NotFound(w, r)
		return
	}
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name != "" && !strings.HasPrefix(name, ".") {
		if f, err := fs.Stat(s.opt.UI, name); err == nil && !f.IsDir() {
			if strings.HasPrefix(name, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			http.ServeFileFS(w, r, s.opt.UI, name)
			return
		}
		if strings.HasPrefix(name, "assets/") {
			http.NotFound(w, r)
			return
		}
	}
	index, err := fs.ReadFile(s.opt.UI, "index.html")
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "The dashboard was not built into this binary. Run `pnpm run build` in web/ and rebuild.\n")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(index)
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "send JSON")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "the request body is not valid")
		return false
	}
	if dec.More() {
		writeError(w, http.StatusBadRequest, "the request body is not valid")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError sends {"error": msg} as a sentence the dashboard can show as is.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": sentence(msg)})
}

func sentence(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return http.StatusText(http.StatusInternalServerError) + "."
	}
	r, size := utf8.DecodeRuneInString(msg)
	msg = string(unicode.ToUpper(r)) + msg[size:]
	if !strings.HasSuffix(msg, ".") && !strings.HasSuffix(msg, "?") && !strings.HasSuffix(msg, "!") {
		msg += "."
	}
	return msg
}
