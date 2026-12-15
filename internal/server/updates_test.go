package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/updates"
)

func TestUpdatesOnlyReadsCachedStatusForSignedInUser(t *testing.T) {
	opt := Options{Config: testConfig(config.AuthPassword, password)}
	calls := 0
	opt.Updates = func() updates.Status {
		calls++
		return updates.Status{Manager: &updates.Release{
			Version: "2.10.0", URL: "https://github.com/hhftechnology/pangolin-cloudflare-tunnel/releases/tag/v2.10.0",
		}}
	}
	s := New(opt)
	req := httptest.NewRequest(http.MethodGet, "/api/updates", nil)
	res := httptest.NewRecorder()
	s.ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized || calls != 0 {
		t.Fatalf("anonymous response %d; %d reads", res.Code, calls)
	}

	token, _ := s.auth.newSession(s.auth.clientIP(req))
	req.AddCookie(s.auth.cookie(req, token, int(sessionTTL.Seconds())))
	res = httptest.NewRecorder()
	s.ServeHTTP(res, req)
	if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" || calls != 1 {
		t.Fatalf("authenticated response %d with %q; %d reads", res.Code, res.Header().Get("Cache-Control"), calls)
	}

	opt.Config = testConfig(config.AuthNone, "")
	opt.Updates = nil
	res = httptest.NewRecorder()
	New(opt).ServeHTTP(res, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/updates", nil))
	if res.Code != http.StatusOK || res.Body.String() != "{}\n" {
		t.Fatalf("disabled checker should return no notices: %d %s", res.Code, res.Body.String())
	}
}
