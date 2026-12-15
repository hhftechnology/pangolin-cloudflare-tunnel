package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
)

const (
	sessionCookie = "pct_session"
	csrfHeader    = "X-CSRF-Token"
	sessionTTL    = 12 * time.Hour
	maxSessions   = 64
	maxFailures   = 5
	failureWindow = 15 * time.Minute
	lockoutPeriod = 15 * time.Minute
	maxTrackedIPs = 4096
	// globalMaxFailures caps guesses spread over many addresses. Reaching it
	// pauses every sign-in for lockoutPeriod.
	globalMaxFailures = 100
	loginSlowdown     = 300 * time.Millisecond
	tokenBytes        = 32
	minPasswordLen    = 12
)

func randomToken() string {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

type session struct {
	csrf    string
	expires time.Time
	created time.Time
}

type failure struct {
	count  int
	first  time.Time
	locked time.Time
}

// auth keeps sessions in memory: a restart signs everyone out.
type auth struct {
	none         bool
	passwordHash [32]byte
	cookieMode   string
	trusted      []netip.Prefix
	now          func() time.Time
	// openCSRF guards writes when authentication is off.
	openCSRF string

	mu       sync.Mutex
	sessions map[string]session
	failures map[string]failure
	global   failure
}

func newAuth(d config.Dashboard, now func() time.Time) *auth {
	mode := d.SecureCookie
	if mode == "" {
		mode = config.CookieAuto
	}
	return &auth{
		none:         d.Auth == config.AuthNone,
		passwordHash: sha256.Sum256([]byte(d.Password)),
		cookieMode:   mode,
		trusted:      slices.Clone(d.TrustedProxies),
		now:          now,
		openCSRF:     randomToken(),
		sessions:     map[string]session{},
		failures:     map[string]failure{},
	}
}

func parseAddr(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap().WithZone(""), true
}

func (a *auth) isTrusted(ip netip.Addr) bool {
	return slices.ContainsFunc(a.trusted, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// clientIP is the address sign-in failures are counted against. Behind a
// trusted proxy it is the last X-Forwarded-For entry the proxies did not
// add. IPv6 visitors are grouped by /64, the block one host usually holds.
func (a *auth) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, ok := parseAddr(host)
	if !ok {
		return host
	}
	if a.isTrusted(ip) {
		hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		for i := len(hops) - 1; i >= 0; i-- {
			hop, ok := parseAddr(hops[i])
			if !ok {
				break
			}
			ip = hop
			if !a.isTrusted(hop) {
				break
			}
		}
	}
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}

// lockedOut reports how long ip must wait before trying again.
func (a *auth) lockedOut(ip string) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	wait := a.global.locked.Sub(now)
	if f, ok := a.failures[ip]; ok {
		wait = max(wait, f.locked.Sub(now))
	}
	return max(wait, 0)
}

func (f failure) add(now time.Time, limit int) failure {
	if now.Sub(f.first) > failureWindow {
		f = failure{first: now, locked: f.locked}
	}
	f.count++
	if f.count >= limit {
		f.locked = now.Add(lockoutPeriod)
		f.count, f.first = 0, now
	}
	return f
}

func (a *auth) recordFailure(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	a.global = a.global.add(now, globalMaxFailures)
	if _, ok := a.failures[ip]; !ok && len(a.failures) >= maxTrackedIPs {
		a.evict(now)
		if len(a.failures) >= maxTrackedIPs {
			// Every entry is locked out. The global budget still counts this one.
			return
		}
	}
	a.failures[ip] = a.failures[ip].add(now, maxFailures)
}

// evict drops finished entries, then the oldest entries that are not locked
// out, so a full table never forgets an active lockout.
func (a *auth) evict(now time.Time) {
	type entry struct {
		key   string
		first time.Time
	}
	var open []entry
	for k, f := range a.failures {
		switch {
		case now.Before(f.locked):
		case now.Sub(f.first) > failureWindow:
			delete(a.failures, k)
		default:
			open = append(open, entry{k, f.first})
		}
	}
	if len(a.failures) < maxTrackedIPs*3/4 {
		return
	}
	slices.SortFunc(open, func(x, y entry) int { return x.first.Compare(y.first) })
	for _, e := range open {
		if len(a.failures) < maxTrackedIPs*3/4 {
			return
		}
		delete(a.failures, e.key)
	}
}

func (a *auth) checkPassword(pw string) bool {
	h := sha256.Sum256([]byte(pw))
	return subtle.ConstantTimeCompare(h[:], a.passwordHash[:]) == 1
}

func (a *auth) newSession(ip string) (string, session) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.failures, ip)
	now := a.now()
	for k, s := range a.sessions {
		if now.After(s.expires) {
			delete(a.sessions, k)
		}
	}
	if len(a.sessions) >= maxSessions {
		var oldest string
		for k, s := range a.sessions {
			if oldest == "" || s.created.Before(a.sessions[oldest].created) {
				oldest = k
			}
		}
		delete(a.sessions, oldest)
	}
	token := randomToken()
	s := session{csrf: randomToken(), expires: now.Add(sessionTTL), created: now}
	a.sessions[token] = s
	return token, s
}

// lookup returns the session for the request's cookie.
func (a *auth) lookup(r *http.Request) (string, session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return "", session{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[c.Value]
	if !ok {
		return "", session{}, false
	}
	if a.now().After(s.expires) {
		delete(a.sessions, c.Value)
		return "", session{}, false
	}
	return c.Value, s, true
}

func (a *auth) drop(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, token)
}

// cookie builds the session cookie. In auto mode it is Secure when the
// request came over HTTPS, directly or through a proxy that says so. A
// spoofed header can only add the flag, never remove it.
func (a *auth) cookie(r *http.Request, value string, maxAge int) *http.Cookie {
	secure := a.cookieMode == config.CookieAlways
	if a.cookieMode == config.CookieAuto {
		proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
		secure = r.TLS != nil || strings.EqualFold(strings.TrimSpace(proto), "https")
	}
	return &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode,
	}
}

// csrfFor returns the token writes must carry, and whether the request is
// signed in.
func (a *auth) csrfFor(r *http.Request) (string, bool) {
	if a.none {
		return a.openCSRF, true
	}
	_, s, ok := a.lookup(r)
	return s.csrf, ok
}

func tokensEqual(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
