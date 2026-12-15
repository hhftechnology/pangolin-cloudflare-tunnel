// Package config reads the service configuration from environment variables.
//
// Every variable supported by earlier releases keeps its name and default so
// existing Compose files keep working. New settings are optional.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DefaultCloudflareAPI is the public Cloudflare v4 API base URL.
const DefaultCloudflareAPI = "https://api.cloudflare.com/client/v4"

// Dashboard authentication modes.
const (
	AuthPassword = "password"
	AuthNone     = "none"
)

// Config holds the effective application configuration.
type Config struct {
	CloudflareToken       string
	CloudflareAccountID   string
	CloudflareTunnelID    string
	CloudflareAPIBase     string
	AnalyticsToken        string
	AccessToken           string
	AccessTeam            string
	Zones                 []Zone
	TunnelProfilesKey     []byte
	IsolatedTunnelProfile bool

	TraefikAPIEndpoint     string
	PangolinAPIEndpoint    string
	PangolinAPIToken       string
	TraefikEntrypoints     []string
	TraefikServiceEndpoint string

	SkipTLSRoutes     bool
	OriginNoTLSVerify bool
	PollInterval      time.Duration
	ResyncInterval    time.Duration
	IgnorePatterns    []*regexp.Regexp
	EnableDNSCleanup  bool
	DNSOverwrite      bool
	// DryRun plans every sync and records it without changing Cloudflare.
	DryRun bool
	// MaxRemovePercent holds back an automatic sync that would remove more
	// than this share of the tunnel's hostnames at once (0 turns it off).
	// A sync started from the dashboard is not held back.
	MaxRemovePercent int

	DataDir   string
	Dashboard Dashboard

	LogLevel  slog.Level
	LogFormat string

	// Warnings lists settings that were invalid and replaced by a default.
	Warnings []string
}

// Zone is a Cloudflare zone and the domain it serves.
type Zone struct {
	ID     string `json:"id"`
	Domain string `json:"domain"`
}

// Dashboard configures the web interface.
type Dashboard struct {
	UpdateCheck  bool
	Addr         string
	Auth         string
	Password     string
	SecureCookie bool
}

// Enabled reports whether the dashboard and its API are served.
func (d Dashboard) Enabled() bool {
	return d.Auth == AuthNone || d.Password != ""
}

// Source supplies raw settings. It lets tests load configuration without
// touching the process environment or file system.
type Source struct {
	Lookup   func(string) (string, bool)
	ReadFile func(string) ([]byte, error)
}

// Load reads the configuration from the process environment.
func Load() (*Config, error) {
	return LoadFrom(Source{Lookup: os.LookupEnv, ReadFile: os.ReadFile})
}

var accessTeamPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func (c Config) AccessEnabled() bool {
	return c.AccessToken != "" && accessTeamPattern.MatchString(c.AccessTeam) &&
		c.CloudflareAPIBase == DefaultCloudflareAPI && c.Dashboard.Auth == AuthPassword && c.Dashboard.Password != ""
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// LoadFrom reads and validates the configuration from src.
func LoadFrom(src Source) (*Config, error) {
	l := loader{src: src}
	cfg := &Config{
		CloudflareToken:        l.secret("CLOUDFLARE_API_TOKEN"),
		AnalyticsToken:         l.secret("CLOUDFLARE_ANALYTICS_TOKEN"),
		AccessToken:            l.secret("CLOUDFLARE_ACCESS_API_TOKEN"),
		AccessTeam:             l.str("CLOUDFLARE_ACCESS_TEAM"),
		CloudflareAccountID:    l.str("CLOUDFLARE_ACCOUNT_ID"),
		CloudflareTunnelID:     l.str("CLOUDFLARE_TUNNEL_ID"),
		CloudflareAPIBase:      strings.TrimRight(l.strDefault("CLOUDFLARE_API_BASE_URL", DefaultCloudflareAPI), "/"),
		TraefikAPIEndpoint:     strings.TrimRight(l.str("TRAEFIK_API_ENDPOINT"), "/"),
		PangolinAPIEndpoint:    strings.TrimRight(l.str("PANGOLIN_API_ENDPOINT"), "/"),
		PangolinAPIToken:       l.secret("PANGOLIN_API_TOKEN"),
		TraefikServiceEndpoint: l.str("TRAEFIK_SERVICE_ENDPOINT"),
		TraefikEntrypoints:     l.list("TRAEFIK_ENTRYPOINTS"),
		SkipTLSRoutes:          l.boolean("SKIP_TLS_ROUTES", true),
		OriginNoTLSVerify:      l.boolean("ORIGIN_NO_TLS_VERIFY", true),
		PollInterval:           l.duration("POLL_INTERVAL", 10*time.Second, time.Second),
		ResyncInterval:         l.duration("RESYNC_INTERVAL", 5*time.Minute, 0),
		EnableDNSCleanup:       l.boolean("ENABLE_DNS_CLEANUP", true),
		DNSOverwrite:           l.boolean("DNS_OVERWRITE", true),
		DryRun:                 l.boolean("DRY_RUN", false),
		MaxRemovePercent:       l.integer("SYNC_MAX_REMOVE_PERCENT", 50, 0, 100),
		DataDir:                l.strDefault("DATA_DIR", "/data"),
		LogFormat:              strings.ToLower(l.strDefault("LOG_FORMAT", "text")),
		Dashboard: Dashboard{
			UpdateCheck:  l.boolean("DASHBOARD_UPDATE_CHECK", true),
			Addr:         l.strDefault("DASHBOARD_ADDR", ":8080"),
			Auth:         strings.ToLower(l.strDefault("DASHBOARD_AUTH", AuthPassword)),
			Password:     l.secret("DASHBOARD_PASSWORD"),
			SecureCookie: l.boolean("DASHBOARD_SECURE_COOKIE", false),
		},
	}
	if len(cfg.TraefikEntrypoints) == 0 {
		// Earlier releases accepted a single entrypoint.
		if ep := l.str("TRAEFIK_ENTRYPOINT"); ep != "" {
			cfg.TraefikEntrypoints = []string{ep}
		}
	}
	cfg.LogLevel = l.level("LOG_LEVEL")
	if cfg.LogFormat != "text" && cfg.LogFormat != "json" {
		l.warn("LOG_FORMAT must be text or json, using text")
		cfg.LogFormat = "text"
	}
	if cfg.ResyncInterval > 0 && cfg.ResyncInterval < cfg.PollInterval {
		cfg.ResyncInterval = cfg.PollInterval
	}

	zones, err := l.zones()
	if err != nil {
		return nil, err
	}
	cfg.Zones = zones
	if path := l.str("TUNNEL_PROFILES_KEY_FILE"); path != "" {
		key, err := src.ReadFile(path)
		if err != nil || len(key) > 128 {
			return nil, errors.New("TUNNEL_PROFILES_KEY_FILE could not be read as an encryption key")
		}
		cfg.TunnelProfilesKey, err = base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(string(key)))
		if err != nil || len(cfg.TunnelProfilesKey) != 32 {
			return nil, errors.New("TUNNEL_PROFILES_KEY_FILE must contain exactly 32 bytes encoded as standard base64")
		}
	}
	patterns, err := l.patterns()
	if err != nil {
		return nil, err
	}
	cfg.IgnorePatterns = patterns
	cfg.Warnings = l.warnings
	if l.err != nil {
		return nil, l.err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

type loader struct {
	src      Source
	warnings []string
	err      error
}

func (l *loader) warn(format string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

func (l *loader) str(key string) string {
	v, _ := l.src.Lookup(key)
	return strings.TrimSpace(v)
}

func (l *loader) strDefault(key, def string) string {
	if v := l.str(key); v != "" {
		return v
	}
	return def
}

// secret reads KEY or the file named by KEY_FILE, which suits Docker secrets.
func (l *loader) secret(key string) string {
	if path := l.str(key + "_FILE"); path != "" {
		b, err := l.src.ReadFile(path)
		if err != nil {
			if l.err == nil {
				l.err = fmt.Errorf("%s_FILE could not be read", key)
			}
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	return l.str(key)
}

func (l *loader) list(key string) []string {
	var out []string
	for _, part := range strings.Split(l.str(key), ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func (l *loader) boolean(key string, def bool) bool {
	raw := l.str(key)
	if raw == "" {
		return def
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		if l.err == nil {
			l.err = fmt.Errorf("%s must be a boolean", key)
		}
		// LoadFrom discards the result when a boolean is invalid. This
		// value is only used to complete construction of that result.
		return def
	}
	return v
}

func (l *loader) integer(key string, def, lo, hi int) int {
	raw := l.str(key)
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < lo || v > hi {
		l.warn("%s=%q must be a whole number from %d to %d, using %d", key, raw, lo, hi, def)
		return def
	}
	return v
}

func (l *loader) duration(key string, def, min time.Duration) time.Duration {
	raw := l.str(key)
	if raw == "" {
		return def
	}
	v, err := time.ParseDuration(raw)
	if err != nil || v < 0 {
		l.warn("%s=%q is not a valid duration, using %s", key, raw, def)
		return def
	}
	if v < min {
		l.warn("%s=%q is below the minimum, using %s", key, raw, min)
		return min
	}
	return v
}

func (l *loader) level(key string) slog.Level {
	switch strings.ToLower(l.str(key)) {
	case "", "info":
		return slog.LevelInfo
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		l.warn("%s must be debug, info, warn or error, using info", key)
		return slog.LevelInfo
	}
}

// zones supports the multi-zone pair CLOUDFLARE_ZONE_IDS and DOMAIN_NAMES and
// the single-zone pair CLOUDFLARE_ZONE_ID and DOMAIN_NAME.
func (l *loader) zones() ([]Zone, error) {
	ids, names := l.list("CLOUDFLARE_ZONE_IDS"), l.list("DOMAIN_NAMES")
	if len(ids) > 0 && len(names) > 0 {
		if len(ids) != len(names) {
			return nil, errors.New("CLOUDFLARE_ZONE_IDS and DOMAIN_NAMES must have the same number of comma-separated values")
		}
		zones := make([]Zone, len(ids))
		for i := range ids {
			zones[i] = Zone{ID: ids[i], Domain: NormalizeHost(names[i])}
		}
		return zones, nil
	}
	if id := l.str("CLOUDFLARE_ZONE_ID"); id != "" {
		return []Zone{{ID: id, Domain: NormalizeHost(l.str("DOMAIN_NAME"))}}, nil
	}
	return nil, nil
}

func (l *loader) patterns() ([]*regexp.Regexp, error) {
	var out []*regexp.Regexp
	for _, raw := range l.list("IGNORE_PATTERNS") {
		re, err := regexp.Compile(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid IGNORE_PATTERNS entry %q: %w", raw, err)
		}
		out = append(out, re)
	}
	return out, nil
}

// HasLegacyTunnel detects complete or partial environment tunnel input.
// Partial legacy input still fails validation instead of silently disappearing.
func (c *Config) HasLegacyTunnel() bool {
	return c.CloudflareToken != "" || c.CloudflareAccountID != "" || c.CloudflareTunnelID != "" || len(c.Zones) > 0 ||
		c.AccessToken != "" || c.AccessTeam != ""
}

// Validate reports missing or malformed settings.
func (c *Config) Validate() error {
	profileOnly := len(c.TunnelProfilesKey) == 32 && !c.HasLegacyTunnel()
	if len(c.TunnelProfilesKey) > 0 && (len(c.TunnelProfilesKey) != 32 || c.Dashboard.Auth != AuthPassword || c.Dashboard.Password == "" || c.CloudflareAPIBase != DefaultCloudflareAPI) {
		return errors.New("encrypted tunnel profiles require a password-protected dashboard and the official Cloudflare API")
	}

	var missing []string
	need := func(ok bool, name string) {
		if !ok {
			missing = append(missing, name)
		}
	}
	if !profileOnly {
		need(c.CloudflareToken != "", "CLOUDFLARE_API_TOKEN")
		need(c.CloudflareAccountID != "", "CLOUDFLARE_ACCOUNT_ID")
		need(c.CloudflareTunnelID != "", "CLOUDFLARE_TUNNEL_ID")
		need(len(c.Zones) > 0, "CLOUDFLARE_ZONE_ID or CLOUDFLARE_ZONE_IDS+DOMAIN_NAMES")
	}
	need(c.TraefikAPIEndpoint != "" || c.PangolinAPIEndpoint != "", "TRAEFIK_API_ENDPOINT or PANGOLIN_API_ENDPOINT")
	need(len(c.TraefikEntrypoints) > 0, "TRAEFIK_ENTRYPOINTS or TRAEFIK_ENTRYPOINT")
	need(c.TraefikServiceEndpoint != "", "TRAEFIK_SERVICE_ENDPOINT")
	if len(missing) > 0 {
		return fmt.Errorf("missing required environment variables: %s", strings.Join(missing, ", "))
	}

	if !profileOnly && !idPattern.MatchString(c.CloudflareAccountID) {
		return errors.New("CLOUDFLARE_ACCOUNT_ID has an invalid format")
	}
	if !profileOnly && !idPattern.MatchString(c.CloudflareTunnelID) {
		return errors.New("CLOUDFLARE_TUNNEL_ID has an invalid format")
	}
	for i, z := range c.Zones {
		if !idPattern.MatchString(z.ID) {
			return fmt.Errorf("zone %d has an invalid zone ID", i+1)
		}
		if z.Domain == "" && len(c.Zones) > 1 {
			return fmt.Errorf("zone %d needs a domain name when several zones are configured", i+1)
		}
	}
	for name, raw := range map[string]string{
		"TRAEFIK_API_ENDPOINT":     c.TraefikAPIEndpoint,
		"PANGOLIN_API_ENDPOINT":    c.PangolinAPIEndpoint,
		"TRAEFIK_SERVICE_ENDPOINT": c.TraefikServiceEndpoint,
		"CLOUDFLARE_API_BASE_URL":  c.CloudflareAPIBase,
	} {
		if raw == "" && (name == "TRAEFIK_API_ENDPOINT" || name == "PANGOLIN_API_ENDPOINT") {
			continue
		}
		if err := checkURL(raw); err != nil {
			return fmt.Errorf("%s %w", name, err)
		}
	}
	if c.AnalyticsToken != "" {
		if !ValidAnalyticsToken(c.AnalyticsToken) || c.AnalyticsToken == c.CloudflareToken || c.AnalyticsToken == c.AccessToken {
			return errors.New("CLOUDFLARE_ANALYTICS_TOKEN must be a separate, valid Analytics Read token")
		}
		if profileOnly || c.Dashboard.Auth != AuthPassword || c.Dashboard.Password == "" || c.CloudflareAPIBase != DefaultCloudflareAPI {
			return errors.New("environment analytics needs an environment tunnel, the official Cloudflare API, and a password-protected dashboard")
		}
	}
	if c.AccessToken != "" || c.AccessTeam != "" {
		if !c.AccessEnabled() {
			return errors.New("configuration for Cloudflare Access needs the official Cloudflare API, separate Access token, team slug, and password-protected dashboard")
		}
		if c.AccessToken == c.CloudflareToken {
			return errors.New("configuration for Cloudflare Access must use a separate API token")
		}
	}
	if c.Dashboard.Auth != AuthPassword && c.Dashboard.Auth != AuthNone {
		return errors.New("DASHBOARD_AUTH must be password or none")
	}
	if c.Dashboard.Auth == AuthPassword && c.Dashboard.Password != "" && len(c.Dashboard.Password) < 12 {
		return errors.New("DASHBOARD_PASSWORD must be at least 12 characters")
	}
	if _, _, err := net.SplitHostPort(c.Dashboard.Addr); err != nil {
		return errors.New("DASHBOARD_ADDR must look like :8080 or 127.0.0.1:8080")
	}
	return nil
}

// ValidAnalyticsToken bounds a token before using it as an Authorization value.
func ValidAnalyticsToken(value string) bool {
	if value == "" || len(value) > 4096 {
		return false
	}
	for i := range len(value) {
		if value[i] < '!' || value[i] > '~' {
			return false
		}
	}
	return true
}

func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be an http or https URL")
	}
	if u.User != nil {
		return errors.New("must not contain credentials")
	}
	return nil
}

// RouterSource names where routers are read from: "pangolin" when
// PANGOLIN_API_ENDPOINT is set, otherwise "traefik".
func (c *Config) RouterSource() string {
	if c.PangolinAPIEndpoint != "" {
		return "pangolin"
	}
	return "traefik"
}

// TunnelTarget is the CNAME content Cloudflare expects for this tunnel.
func (c *Config) TunnelTarget() string {
	return c.CloudflareTunnelID + ".cfargotunnel.com"
}

// ZoneFor returns the zone with the longest domain suffix matching host.
// With a single zone and no domain name it returns that zone, which keeps the
// behaviour of single-zone installations that never set DOMAIN_NAME.
func (c *Config) ZoneFor(host string) (Zone, bool) {
	host = NormalizeHost(host)
	best, found := Zone{}, false
	for _, z := range c.Zones {
		if z.Domain == "" {
			continue
		}
		if host == z.Domain || strings.HasSuffix(host, "."+z.Domain) {
			if !found || len(z.Domain) > len(best.Domain) {
				best, found = z, true
			}
		}
	}
	if found {
		return best, true
	}
	if len(c.Zones) == 1 && c.Zones[0].Domain == "" {
		return c.Zones[0], true
	}
	return Zone{}, false
}

// IgnoredBy returns the first ignore pattern that matches host, if any.
func (c *Config) IgnoredBy(host string) string {
	for _, re := range c.IgnorePatterns {
		if re.MatchString(host) {
			return re.String()
		}
	}
	return ""
}

// NormalizeHost lowercases a hostname and removes a trailing dot.
func NormalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

var hostLabel = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$`)

// ValidPublicName is ValidHostname that also accepts a wildcard such as
// *.apps.example.com, which Pangolin 1.28 makes for wildcard resources and
// Cloudflare can publish as a tunnel route and a DNS record.
func ValidPublicName(host string) bool {
	if rest, ok := strings.CutPrefix(host, "*."); ok {
		return strings.Count(rest, ".") >= 1 && ValidHostname(rest)
	}
	return ValidHostname(host)
}

// ValidHostname reports whether host is a DNS name Cloudflare can publish.
func ValidHostname(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	return true
}
