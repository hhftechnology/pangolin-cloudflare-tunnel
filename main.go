// Command pangolin-cloudflare-tunnel publishes Traefik and Pangolin
// hostnames through a Cloudflare Tunnel and serves a small dashboard.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/server"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traffic"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/updates"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/webui"
)

// Version is set at build time with -ldflags "-X main.Version=...".
var Version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "health":
			os.Exit(health(os.Getenv("DASHBOARD_ADDR")))
		case "version", "--version", "-v":
			fmt.Println(Version)
			return
		default:
			fmt.Fprintf(os.Stderr, "unknown command %q; use health or version\n", os.Args[1])
			os.Exit(2)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// health checks the running service from inside the container.
func health(addr string) int {
	if addr == "" {
		addr = ":8080"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 1
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz")
	if err != nil {
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func newLogger(w io.Writer, cfg *config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.LogFormat == "json" {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

func run(ctx context.Context, logOut io.Writer) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := newLogger(logOut, cfg)
	for _, w := range cfg.Warnings {
		log.Warn("configuration", "warning", w)
	}

	st, notes, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	for _, n := range notes {
		log.Warn("state", "note", n)
	}

	var src reconcile.RouterSource
	if cfg.RouterSource() == "pangolin" {
		src = traefik.NewPangolinClient(cfg.PangolinAPIEndpoint, cfg.PangolinAPIToken)
	} else {
		src = traefik.NewClient(cfg.TraefikAPIEndpoint)
	}
	if len(cfg.TunnelProfilesKey) != 0 {
		src = reconcile.NewSharedSource(src, min(cfg.PollInterval/2, 2*time.Second))
	}
	ctx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	directory, err := newTunnelDirectory(ctx, cfg, src, log)
	if err != nil {
		return err
	}

	var primary *reconcile.Engine
	var engine server.Engine = dashboardOnlyEngine{}
	if cfg.HasLegacyTunnel() {
		primary, _ = makeTunnelEngine(cfg, src, st, log)
		engine = primary
	}
	var scoped server.ProfileDirectory
	if directory != nil {
		scoped = directory
	}
	opt := server.Options{Config: cfg, Engine: engine, Store: st, Log: log, UI: webui.FS(), Version: Version, Profiles: scoped}
	var checker *updates.Checker
	if cfg.Dashboard.Enabled() && cfg.Dashboard.UpdateCheck {
		checker = updates.New(Version)
		opt.Updates = checker.Status
	}
	var analytics *traffic.Collector
	if cfg.Dashboard.Auth == config.AuthPassword && cfg.Dashboard.Password != "" {
		analytics = traffic.New(traffic.NewGraphQL(), func() []traffic.Scope {
			return trafficScopes(cfg, st, directory)
		})
		st.SetManagedChangeHook(analytics.Invalidate)
		if directory != nil {
			directory.trafficChanged = analytics.Invalidate
			for _, rt := range directory.runtimes {
				rt.state.SetManagedChangeHook(analytics.Invalidate)
			}
		}
		opt.Traffic = analytics
	}
	handler := server.New(opt)
	srv := &http.Server{
		Addr:              cfg.Dashboard.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      3 * time.Minute, // a manual sync can take a while
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	ln, err := net.Listen("tcp", cfg.Dashboard.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Dashboard.Addr, err)
	}

	log.Info("starting", "version", Version, "source", cfg.RouterSource(), "tunnel", cfg.CloudflareTunnelID,
		"zones", len(cfg.Zones), "dashboard", cfg.Dashboard.Enabled(), "addr", ln.Addr().String(),
		"persistent_state", st.Persistent())
	if !cfg.Dashboard.Enabled() {
		log.Warn("dashboard is off: set DASHBOARD_PASSWORD (12+ characters), or DASHBOARD_AUTH=none behind your own sign-in")
	}

	if checker != nil {
		go checker.Run(ctx)
	}
	trafficDone := make(chan struct{})
	go func() {
		defer close(trafficDone)
		if analytics != nil {
			analytics.Run(ctx)
		}
	}()
	if directory != nil {
		directory.startSaved()
	}
	errc := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if primary != nil {
			primary.Run(ctx)
		}
	}()

	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	cancelRun()
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	<-done
	<-trafficDone
	if directory != nil {
		directory.waitForShutdown()
	}
	return err
}
