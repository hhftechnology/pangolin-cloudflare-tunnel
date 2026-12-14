package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	sessionCookie  = "pct_session"
	csrfHeader     = "X-CSRF-Token"
	sessionTTL     = 12 * time.Hour
	maxSessions    = 64
	maxFailures    = 5
	failureWindow  = 15 * time.Minute
	lockoutPeriod  = 15 * time.Minute
	maxTrackedIPs  = 4096
	loginSlowdown  = 300 * time.Millisecond
	tokenBytes     = 32
	minPasswordLen = 12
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
	secureCookie bool
	now          func() time.Time
	// openCSRF guards writes when authentication is off.
	openCSRF string

	mu       sync.Mutex
	sessions map[string]session
	failures map[string]failure
}

func newAuth(mode, password string, secure bool, now func() time.Time) *auth {
	return &auth{
		none:         mode == "none",
		passwordHash: sha256.Sum256([]byte(password)),
		secureCookie: secure,
		now:          now,
		openCSRF:     randomToken(),
		sessions:     map[string]session{},
		failures:     map[string]failure{},
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// lockedOut reports how long ip must wait before trying again.
func (a *auth) lockedOut(ip string) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	f, ok := a.failures[ip]
	if !ok {
		return 0
	}
	if wait := f.locked.Sub(a.now()); wait > 0 {
		return wait
	}
	return 0
}

func (a *auth) recordFailure(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if len(a.failures) >= maxTrackedIPs {
		for k, f := range a.failures {
			if now.Sub(f.first) > failureWindow && now.After(f.locked) {
				delete(a.failures, k)
			}
		}
		if len(a.failures) >= maxTrackedIPs {
			clear(a.failures)
		}
	}
	f := a.failures[ip]
	if now.Sub(f.first) > failureWindow {
		f = failure{first: now}
	}
	f.count++
	if f.count >= maxFailures {
		f.locked = now.Add(lockoutPeriod)
		f.count, f.first = 0, now
	}
	a.failures[ip] = f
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

func (a *auth) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.secureCookie, SameSite: http.SameSiteStrictMode,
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
