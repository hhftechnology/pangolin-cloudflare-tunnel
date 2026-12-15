package traffic

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type fixtureProvider struct {
	mu                sync.Mutex
	calls             []fixtureCall
	settingsCalls     int
	zoneErr           map[string]error
	tokenErr          map[string]error
	hostRows          map[string][]Row
	limits            Limits
	omitCacheRequired bool
	beforeFetch       func(context.Context)
	// fetchErrs and settingsErrs fail the next calls in order, then run out.
	fetchErrs, settingsErrs []error
}

type fixtureCall struct {
	token string
	zones []string
	specs []QuerySpec
}

func (f *fixtureProvider) Settings(ctx context.Context, token, zone string) (Limits, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settingsCalls++
	if len(f.settingsErrs) > 0 {
		err := f.settingsErrs[0]
		f.settingsErrs = f.settingsErrs[1:]
		return Limits{}, err
	}
	if f.limits.MaxPageSize != 0 {
		return f.limits, nil
	}
	return Limits{MaxPageSize: 1000, MaxDuration: 48 * time.Hour, Retention: 31 * 24 * time.Hour}, nil
}
func (f *fixtureProvider) Fetch(ctx context.Context, token string, specs []QuerySpec) (map[string]ZoneRows, error) {
	if f.beforeFetch != nil {
		f.beforeFetch(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	call := fixtureCall{token: token, specs: append([]QuerySpec(nil), specs...)}
	for _, s := range specs {
		call.zones = append(call.zones, s.ZoneID)
	}
	f.calls = append(f.calls, call)
	if len(f.fetchErrs) > 0 {
		err := f.fetchErrs[0]
		f.fetchErrs = f.fetchErrs[1:]
		return nil, err
	}
	if err := f.tokenErr[token]; err != nil {
		return nil, err
	}
	out := map[string]ZoneRows{}
	for _, s := range specs {
		if err := f.zoneErr[s.ZoneID]; err != nil {
			return nil, err
		}
		if f.omitCacheRequired && !s.OmitCache {
			return nil, ErrUnknownCacheField
		}
		rows := ZoneRows{CacheAvailable: !s.OmitCache}
		for _, r := range f.hostRows[s.ZoneID] {
			if r.Start.Before(s.From) || !r.Start.Before(s.To) {
				continue
			}
			inFilter := false
			for _, h := range s.Exact {
				inFilter = inFilter || r.Host == h
			}
			for _, h := range s.Wildcard {
				inFilter = inFilter || strings.HasSuffix(r.Host, strings.TrimPrefix(h, "*"))
			}
			if !inFilter {
				continue
			}
			r.Start = r.Start.Truncate(s.Bucket)
			r.CacheAvailable = !s.OmitCache
			rows.Rows = append(rows.Rows, r)
		}
		out[s.ZoneID] = rows
	}
	return out, nil
}

func treeNodes(t *testing.T, v *View) map[string]node {
	t.Helper()
	if v == nil {
		t.Fatal("missing view")
	}
	m := map[string]node{}
	var out struct{ Nodes []node }
	if err := json.Unmarshal(v.Tree, &out); err != nil {
		t.Fatal(err)
	}
	for _, n := range out.Nodes {
		if _, exists := m[n.ID]; exists {
			t.Fatal("duplicate id", n.ID)
		}
		m[n.ID] = n
	}
	return m
}

func TestCollectorProfileIsolationAndMoves(t *testing.T) {
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	since := now.Add(-48 * time.Hour)
	scope := func(id, domain, zone, token string, hosts ...string) Scope {
		m := map[string]time.Time{}
		for _, h := range hosts {
			m[h] = since
		}
		return Scope{ProfileID: id, ProfileLabel: id, ZoneID: zone, Domain: domain, Token: token, Hosts: m}
	}
	scopes := []Scope{
		scope("p1", "a.shared.test", "shared", "general", "a.shared.test"),
		scope("p2", "b.shared.test", "shared", "shared-fallback", "b.shared.test"),
		scope("p3", "w.test", "wild", "general", "*.w.test", "api.w.test"),
		scope("p4", "m.test", "move", "general", "moved.m.test"),
		scope("p5", "m.test", "move", "general"),
		scope("p6", "one.test", "one", "general", "one.test"),
		scope("p6", "two.test", "two", "general", "two.test"),
		scope("p7", "fail.test", "fail", "failing", "fail.test"),
		scope("p8", "eight.test", "eight", "limited", "eight.test"),
		scope("p9", "nine.test", "nine", "limited", "nine.test"),
		scope("p10", "none.test", "none", "", "none.test"),
	}
	settled := now.Add(-4 * time.Minute)
	row := func(h string, n uint64) Row {
		return Row{Host: h, Start: settled, Requests: n, Bytes: n * 7500000, CacheServed: n}
	}
	f := &fixtureProvider{zoneErr: map[string]error{"fail": ErrUnavailable}, tokenErr: map[string]error{}, hostRows: map[string][]Row{
		"shared": {row("a.shared.test", 2), row("b.shared.test", 3)},
		"wild":   {row("one.w.test", 4), row("api.w.test", 5), row("x.y.w.test", 99)},
		"move":   {row("moved.m.test", 6)},
		"one":    {row("one.test", 7)},
		"two":    {row("two.test", 8)},
		"eight":  {row("eight.test", 9)},
		"nine":   {row("nine.test", 10)},
	}}
	c := New(f, func() []Scope { return scopes })
	c.now = func() time.Time { return now }
	c.refresh(t.Context())
	if len(f.calls) != 0 || f.settingsCalls != 0 {
		t.Fatal("idle collector queried provider")
	}
	c.Demand()
	c.refresh(t.Context())
	if len(f.calls) == 0 {
		t.Fatal("demand did not collect")
	}
	initial := c.View("1h")
	n := treeNodes(t, initial)
	for id, want := range map[string]uint64{"all": 54, "profile/p1": 2, "profile/p2": 3, "profile/p3": 9, "profile/p4": 6, "profile/p5": 0, "profile/p6": 15, "profile/p8": 9, "profile/p9": 10} {
		if n[id].Requests != want {
			t.Errorf("%s requests=%d want %d", id, n[id].Requests, want)
		}
	}
	if _, ok := n["profile/p3/domain/w.test/host/x.y.w.test"]; ok {
		t.Error("nested wildcard child was exposed")
	}
	if n["profile/p7"].State != "unavailable" || n["profile/p10"].State != "unavailable" || !n["all"].Partial {
		t.Fatalf("bad initial state: p7=%+v p10=%+v all=%+v", n["profile/p7"], n["profile/p10"], n["all"])
	}
	if got := n["profile/p1"]; got.CacheServed == nil || *got.CacheServed != 2 || got.RequestsPerMin != 2 || got.Mbps != 2 {
		t.Fatalf("bad latest complete interval: %+v", got)
	}
	var shared int
	for _, call := range f.calls {
		if len(call.zones) > 10 {
			t.Fatal("provider batch exceeded limit")
		}
		for _, s := range call.specs {
			if s.ZoneID == "shared" && s.Bucket == time.Minute {
				shared++
			}
		}
	}
	if shared != 1 {
		t.Fatalf("shared zone fetched %d times in the minute window", shared)
	}
	origCalls := len(f.calls)
	for range 100 {
		c.Demand()
		if c.View("1h") != initial {
			t.Fatal("read changed the snapshot")
		}
	}
	if len(f.calls) != origCalls {
		t.Fatal("HTTP-side operations contacted provider")
	}
	moved := now.Add(time.Minute)
	delete(scopes[3].Hosts, "moved.m.test")
	scopes[4].Hosts["moved.m.test"] = moved
	f.hostRows["move"] = append(f.hostRows["move"], Row{Host: "moved.m.test", Start: moved.Add(time.Minute), Requests: 12})
	f.tokenErr["limited"] = ErrRateLimited
	f.zoneErr["fail"] = ErrUnauthorized
	now = now.Add(6 * time.Minute)
	c.Invalidate()
	if c.View("1h") != nil {
		t.Fatal("invalidated scope shared stale view")
	}
	c.Demand()
	c.refresh(t.Context())
	n = treeNodes(t, c.View("1h"))
	if n["profile/p4"].Requests != 0 || n["profile/p5"].Requests != 12 {
		t.Fatalf("moved history leaked or was lost: %+v %+v", n["profile/p4"], n["profile/p5"])
	}
	if n["profile/p8"].State != "stale" || n["profile/p9"].State != "stale" || n["profile/p1"].State != "ok" {
		t.Fatal("rate-limit isolation failed")
	}
	if n["all"].Requests != 60 {
		t.Fatalf("all count=%d want 60", n["all"].Requests)
	}
	// A previously authorized shared-zone token can be replaced by a sibling's
	// scoped token. Verify other groups are not prevented from refreshing.
	f.tokenErr["general"] = ErrUnauthorized
	delete(f.tokenErr, "limited")
	now = now.Add(7 * time.Minute)
	c.Demand()
	c.refresh(t.Context())
	n = treeNodes(t, c.View("1h"))
	if n["profile/p1"].State != "ok" || n["profile/p2"].State != "ok" || n["profile/p8"].State != "ok" {
		t.Fatalf("fallback/recovery: %+v %+v %+v", n["profile/p1"], n["profile/p2"], n["profile/p8"])
	}
}

func TestCollectorNoTrafficAndUnavailableCacheBreakdown(t *testing.T) {
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	f := &fixtureProvider{omitCacheRequired: true}
	c := New(f, func() []Scope {
		return []Scope{{ProfileID: "p", ProfileLabel: "A", ZoneID: "zone", Domain: "a.test", Token: "analytics", Hosts: map[string]time.Time{"a.test": now.Add(-time.Hour)}}}
	})
	c.now = func() time.Time { return now }
	c.Demand()
	c.refresh(t.Context())
	v := c.View("1h")
	n := treeNodes(t, v)
	if n["all"].State != "no-traffic" || n["all"].CacheServed != nil {
		t.Fatalf("zero data or absent cache metadata mislabeled: %+v", n["all"])
	}
	raw, ok := v.Series("all")
	if !ok {
		t.Fatal("missing series")
	}
	var series struct{ Buckets []bucket }
	if err := json.Unmarshal(raw, &series); err != nil {
		t.Fatal(err)
	}
	if len(series.Buckets) != 60 || series.Buckets[59].CacheServed != nil || !series.Buckets[59].Start.Equal(now.Add(-4*time.Minute)) {
		t.Fatal("invalid series")
	}
	if _, ok = v.Series("other"); ok {
		t.Fatal("unknown series id")
	}
}

func TestCollectorRetriesNetworkAndServerErrorsOnce(t *testing.T) {
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	cases := []struct {
		name                     string
		provider                 *fixtureProvider
		state                    string
		fetches, settingsQueries int
	}{
		{"fetch recovers", &fixtureProvider{fetchErrs: []error{ErrUnavailable}}, "ok", 7, 1},
		{"settings recover", &fixtureProvider{settingsErrs: []error{ErrUnavailable}}, "ok", 6, 2},
		{"fails twice", &fixtureProvider{zoneErr: map[string]error{"zone": ErrUnavailable}}, "unavailable", 6, 1},
		{"refusal is final", &fixtureProvider{zoneErr: map[string]error{"zone": ErrUnauthorized}}, "unavailable", 3, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.provider
			f.hostRows = map[string][]Row{"zone": {{Host: "a.test", Start: now.Add(-10 * time.Minute), Requests: 5}}}
			c := New(f, func() []Scope {
				return []Scope{{ProfileID: "p", ProfileLabel: "A", ZoneID: "zone", Domain: "a.test", Token: "analytics", Hosts: map[string]time.Time{"a.test": now.Add(-time.Hour)}}}
			})
			c.now = func() time.Time { return now }
			c.retryPause = 0
			c.Demand()
			c.refresh(t.Context())
			n := treeNodes(t, c.View("1h"))
			if n["all"].State != tc.state {
				t.Fatalf("state %s (%s), want %s", n["all"].State, n["all"].Reason, tc.state)
			}
			if tc.state == "ok" && n["all"].Requests != 5 {
				t.Fatalf("requests %d after a retry", n["all"].Requests)
			}
			if len(f.calls) != tc.fetches || f.settingsCalls != tc.settingsQueries {
				t.Fatalf("%d data and %d settings queries, want %d and %d", len(f.calls), f.settingsCalls, tc.fetches, tc.settingsQueries)
			}
		})
	}
}

func TestRateLimitedZoneSaysWhenItRetries(t *testing.T) {
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	f := &fixtureProvider{
		fetchErrs: []error{throttled{after: 12 * time.Minute}},
		hostRows:  map[string][]Row{"zone": {{Host: "a.test", Start: now.Add(-10 * time.Minute), Requests: 5}}},
	}
	c := New(f, func() []Scope {
		return []Scope{{ProfileID: "p", ProfileLabel: "A", ZoneID: "zone", Domain: "a.test", Token: "analytics", Hosts: map[string]time.Time{"a.test": now.Add(-time.Hour)}}}
	})
	c.now = func() time.Time { return now }
	c.retryPause = 0
	c.Demand()
	c.refresh(t.Context())
	want := now.Add(12 * time.Minute)
	for id, n := range treeNodes(t, c.View("1h")) {
		if n.Reason != reasonRateLimited || n.RetryAt == nil || !n.RetryAt.Equal(want) {
			t.Fatalf("%s: reason %q, retry at %v, want %v", id, n.Reason, n.RetryAt, want)
		}
	}

	now = want.Add(time.Minute)
	c.Demand()
	c.refresh(t.Context())
	for id, n := range treeNodes(t, c.View("1h")) {
		if n.State != "ok" || n.RetryAt != nil {
			t.Fatalf("%s after the wait: state %s, retry at %v", id, n.State, n.RetryAt)
		}
	}
}

func TestRetryAtWaitsForBudgetAndCooldown(t *testing.T) {
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	c := New(&fixtureProvider{}, func() []Scope { return nil })
	c.now = func() time.Time { return now }
	full := budget{since: now.Add(-time.Minute), count: requestBudget}
	c.budgets[sha256.Sum256([]byte("spent"))] = full
	c.budgets[sha256.Sum256([]byte("backoff"))] = budget{until: now.Add(9 * time.Minute)}
	if got, want := c.retryAt("1h/zone", []string{"spent"}, now), now.Add(4*time.Minute); !got.Equal(want) {
		t.Fatalf("spent budget: %v, want %v", got, want)
	}
	if got, want := c.retryAt("1h/zone", []string{"backoff", "spent"}, now), now.Add(4*time.Minute); !got.Equal(want) {
		t.Fatalf("earliest token: %v, want %v", got, want)
	}
	c.cooldowns["1h/zone"] = cooldown{until: now.Add(6 * time.Minute), strikes: 3}
	if got, want := c.retryAt("1h/zone", []string{"spent"}, now), now.Add(6*time.Minute); !got.Equal(want) {
		t.Fatalf("zone cooldown: %v, want %v", got, want)
	}
	if got := c.retryAt("1h/other", []string{"fresh"}, now); !got.IsZero() {
		t.Fatalf("free token: %v, want no retry time", got)
	}
}

func TestRetryPauseStopsWithContext(t *testing.T) {
	c := New(&fixtureProvider{}, func() []Scope { return nil })
	c.retryPause = time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if c.pauseBeforeRetry(ctx) {
		t.Fatal("retry continued after cancellation")
	}
}

func TestInvalidationRejectsInFlightSnapshot(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f := &fixtureProvider{beforeFetch: func(ctx context.Context) {
		once.Do(func() {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	}}
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	c := New(f, func() []Scope {
		return []Scope{{ProfileID: "p", ZoneID: "zone", Domain: "a.test", Token: "analytics", Hosts: map[string]time.Time{"a.test": now.Add(-time.Hour)}}}
	})
	c.now = func() time.Time { return now }
	c.Demand()
	did := make(chan struct{})
	go func() { defer close(did); c.refresh(t.Context()) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not start")
	}
	c.Invalidate()
	close(release)
	select {
	case <-did:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not stop")
	}
	if c.View("1h") != nil {
		t.Fatal("in-flight snapshot from former scope was published")
	}
}

func TestPlansStayInProviderLimits(t *testing.T) {
	z := zoneWork{id: "zone", exact: []string{"a.test", "b.test", "c.test"}}
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	req, reason, _ := planQueries(z, windows[0], now, Limits{MaxPageSize: 50, MaxDuration: 20 * time.Minute, Retention: 48 * time.Hour})
	if reason != "" || len(req) < 2 {
		t.Fatalf("no planned split: %v %v", req, reason)
	}
	for _, s := range req {
		if s.To.Sub(s.From) > 20*time.Minute || s.Limit > 50 {
			t.Fatalf("provider limit not enforced: %+v", s)
		}
	}
}

func BenchmarkBuildTree4000Hosts(b *testing.B) {
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	scopes := make([]Scope, 16)
	for i := range scopes {
		s := Scope{ProfileID: fmt.Sprintf("p%02d", i), Domain: fmt.Sprintf("p%02d.test", i), Hosts: map[string]time.Time{}}
		for j := range 250 {
			s.Hosts[fmt.Sprintf("h%d.%s", j, s.Domain)] = now.Add(-time.Hour)
		}
		scopes[i] = s
	}
	b.ReportAllocs()
	for range b.N {
		makeView(scopes, nil, windows[0], now, nil)
	}
}

// BenchmarkBuildTree4000HostsWithData builds the hour view for 4,000
// hostnames that each have a row in every minute bucket.
func BenchmarkBuildTree4000HostsWithData(b *testing.B) {
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	from, _ := windows[0].bounds(now)
	scopes := make([]Scope, 16)
	data := map[string]zoneData{}
	for i := range scopes {
		id := fmt.Sprintf("%032x", i+1)
		s := Scope{ProfileID: fmt.Sprintf("p%02d", i), ProfileLabel: fmt.Sprintf("Profile %d", i), ZoneID: id, Token: "analytics", Domain: fmt.Sprintf("p%02d.test", i), Hosts: map[string]time.Time{}}
		z := zoneData{keys: map[[32]byte]bool{sha256.Sum256([]byte(s.Token)): true}, cacheAvailable: true, updated: now}
		for j := range 250 {
			host := fmt.Sprintf("h%d.%s", j, s.Domain)
			s.Hosts[host] = now.Add(-2 * time.Hour)
			for k := range 60 {
				z.rows = append(z.rows, Row{Host: host, Start: from.Add(time.Duration(k) * time.Minute), Requests: 3, Bytes: 4096, CacheServed: 1, CacheAvailable: true})
			}
		}
		scopes[i] = s
		data[id] = z
	}
	b.ReportAllocs()
	for range b.N {
		makeView(scopes, data, windows[0], now, nil)
	}
}

func BenchmarkScopeAndRollup4000Hosts(b *testing.B) {
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	scopes := make([]Scope, 16)
	zones := map[string]zoneData{}
	for i := range scopes {
		id := fmt.Sprintf("p%02d", i)
		s := Scope{ProfileID: id, ZoneID: id, Token: "analytics", Domain: id + ".test", Hosts: map[string]time.Time{}}
		z := zoneData{}
		for j := range 250 {
			host := fmt.Sprintf("host%d.%s", j, s.Domain)
			s.Hosts[host] = now.Add(-time.Hour)
			z.rows = append(z.rows, Row{Host: host, Start: now.Add(-time.Minute), Requests: 1, Bytes: 4096})
		}
		scopes[i] = s
		zones[id] = z
	}
	b.ReportAllocs()
	for range b.N {
		owners := newOwners(scopes)
		var totals [16]counts
		forEachScopedRow(scopes, owners, zones, now.Add(-time.Hour), now, func(o ownership, z zoneData, row Row) {
			totals[o.scope].add(counts{requests: row.Requests, bytes: row.Bytes})
		})
		if totals[0].requests != 250 {
			b.Fatal("incomplete rollup")
		}
	}
}

// G8: a window that reaches past Cloudflare's retention is clipped to the
// retention edge, with a note, instead of being dropped.
func TestPlanClipsWindowToRetention(t *testing.T) {
	z := zoneWork{id: "zone", exact: []string{"a.test"}}
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	limits := Limits{MaxPageSize: 50, MaxDuration: 24 * time.Hour, Retention: 3 * 24 * time.Hour}
	req, reason, note := planQueries(z, windows[2], now, limits)
	if reason != "" || len(req) == 0 {
		t.Fatalf("7-day window with 3-day retention dropped: %q", reason)
	}
	edge := now.Add(-limits.Retention)
	for _, s := range req {
		if s.From.Before(edge) {
			t.Fatalf("query starts before retention: %v < %v", s.From, edge)
		}
	}
	if note == "" {
		t.Error("clipped window has no note")
	}
	if _, reason, _ := planQueries(z, windows[2], now, Limits{MaxPageSize: 50, MaxDuration: time.Hour, Retention: time.Minute}); reason == "" {
		t.Error("a window entirely past retention was not refused")
	}
}
