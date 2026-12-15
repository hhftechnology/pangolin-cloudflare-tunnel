package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/fakes"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/profiles"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traffic"
)

func TestTrafficReadsAuthenticatedCachedGraphQLAggregates(t *testing.T) {
	now := time.Now().UTC()
	const zone = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const host = "app.example.com"
	const token = "synthetic-readonly-analytics-value"
	graph := &fakes.GraphQL{Zones: map[string][]fakes.GraphRequest{zone: {
		{Host: host, When: now.Add(-7 * time.Minute), Bytes: 100, Status: 200, Cache: true},
		{Host: host, When: now.Add(-7 * time.Minute), Bytes: 500, Status: 502},
		{Host: "unmanaged.example.com", When: now.Add(-7 * time.Minute), Bytes: 1000, Status: 200},
	}}}
	fake := httptest.NewServer(graph)
	defer fake.Close()
	collector := traffic.New(traffic.NewGraphQLForTest(fake.URL), func() []traffic.Scope {
		return []traffic.Scope{{ProfileID: "a", ProfileLabel: "Apps", ZoneID: zone, Domain: "example.com", Token: token, Hosts: map[string]time.Time{host: now.Add(-24 * time.Hour)}}}
	})
	ctx := t.Context()
	go collector.Run(ctx)
	s := New(Options{Config: testConfig(config.AuthPassword, password), Traffic: collector})
	request := func(path, session, tag string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if session != "" {
			req.AddCookie(s.auth.cookie(req, session, int(sessionTTL.Seconds())))
		}
		if tag != "" {
			req.Header.Set("If-None-Match", tag)
		}
		res := httptest.NewRecorder()
		s.ServeHTTP(res, req)
		return res
	}
	const tree = "/api/traffic?window=1h"
	if got := request(tree, "", "").Code; got != http.StatusUnauthorized || graph.Requests() != 0 {
		t.Fatalf("anonymous request: %d, %d provider calls", got, graph.Requests())
	}
	req := httptest.NewRequest(http.MethodGet, tree, nil)
	session, _ := s.auth.newSession(s.auth.clientIP(req))
	if res := request("/api/traffic?window=week", session, ""); res.Code != http.StatusBadRequest {
		t.Fatalf("invalid window status: %d", res.Code)
	}
	first := request(tree, session, "")
	if first.Code != http.StatusOK {
		t.Fatalf("initial request returned %d", first.Code)
	}
	var ready *httptest.ResponseRecorder
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		ready = request(tree, session, "")
		weekly := request("/api/traffic?window=7d", session, "")
		if bytes.Contains(ready.Body.Bytes(), []byte(`"cacheServed":1`)) &&
			bytes.Contains(weekly.Body.Bytes(), []byte(`"updatedAt":`)) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ready == nil || ready.Code != http.StatusOK || ready.Header().Get("ETag") == "" ||
		!bytes.Contains(ready.Body.Bytes(), []byte(`"bytes":600`)) ||
		!bytes.Contains(ready.Body.Bytes(), []byte(`"serverErrors":1`)) ||
		!bytes.Contains(ready.Body.Bytes(), []byte(`"cacheServed":1`)) ||
		bytes.Contains(ready.Body.Bytes(), []byte(token)) || bytes.Contains(ready.Body.Bytes(), []byte("unmanaged.example.com")) {
		t.Fatalf("bad scoped traffic snapshot: %v", ready)
	}
	calls := graph.Requests()
	for range 100 {
		if got := request(tree, session, ready.Header().Get("ETag")); got.Code != http.StatusNotModified || got.Body.Len() != 0 {
			t.Fatalf("conditional traffic response: %d", got.Code)
		}
	}
	if after := graph.Requests(); calls != after {
		t.Fatalf("dashboard polling queried provider: %d → %d", calls, after)
	}
	if got := request("/api/traffic/series?window=1h&node=bad", session, "").Code; got != http.StatusNotFound {
		t.Fatalf("unknown node status: %d", got)
	}
	if got := request("/api/traffic/series?window=1h&node=all", session, ""); got.Code != http.StatusOK ||
		!bytes.Contains(got.Body.Bytes(), []byte(`"cacheServed":1`)) {
		t.Fatalf("series not available: %d", got.Code)
	}
}

func TestAnalyticsProfileViewIsWriteOnly(t *testing.T) {
	const token = "fake-distinct-analytics-token"
	view := ProfileInfo(profiles.Profile{AnalyticsToken: token})
	encoded, err := json.Marshal(view)
	if err != nil || bytes.Contains(encoded, []byte(token)) || !bytes.Contains(encoded, []byte(`"hasAnalyticsToken":true`)) {
		t.Fatal("profile response must report only whether analytics is configured")
	}
}
