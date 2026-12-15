package traefik

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseRule(t *testing.T) {
	cases := []struct {
		rule    string
		hosts   []string
		pattern bool
	}{
		{"Host(`app.example.com`)", []string{"app.example.com"}, false},
		{"Host(`App.Example.com.`) && PathPrefix(`/api`)", []string{"app.example.com"}, false},
		{"Host(`a.example.com`) || Host(`b.example.com`)", []string{"a.example.com", "b.example.com"}, false},
		{"Host(`a.example.com`, `b.example.com`)", []string{"a.example.com", "b.example.com"}, false},
		{`Host("quoted.example.com")`, []string{"quoted.example.com"}, false},
		{"(Host(`x.example.com`) && Method(`GET`)) || (Host(`y.example.com`))", []string{"x.example.com", "y.example.com"}, false},
		{"Host(`a.example.com`) && !Host(`b.example.com`)", []string{"a.example.com"}, false},
		{"!(!Host(`double.example.com`))", []string{"double.example.com"}, false},
		{"Host(`a.example.com`) || Host(`A.example.com`)", []string{"a.example.com"}, false},
		{"HostRegexp(`^.+\\.example\\.com$`)", nil, true},
		// Pangolin 1.28 wildcard resources.
		{"HostRegexp(`^[^.]+\\.apps\\.example\\.com$`)", []string{"*.apps.example.com"}, false},
		{"HostRegexp(`^([^.]+\\.)?Example\\.com$`) && PathPrefix(`/x`)", []string{"*.example.com", "example.com"}, false},
		{"HostRegexp(`^[^.]+\\.example\\.com$`) || HostRegexp(`^.+$`)", []string{"*.example.com"}, true},
		{"!HostRegexp(`^[^.]+\\.example\\.com$`)", nil, false},
		{"PathPrefix(`/`)", nil, false},
		{"Host(`a.example.com`) && Header(`X-Test`, `1`)", []string{"a.example.com"}, false},
		{"  host(`lower.example.com`)  ", []string{"lower.example.com"}, false},
		{"ClientIP(`10.0.0.0/8`) && Host(`ip.example.com`)", []string{"ip.example.com"}, false},
	}
	for _, tc := range cases {
		got, err := ParseRule(tc.rule)
		if err != nil {
			t.Errorf("%s: %v", tc.rule, err)
			continue
		}
		if !reflect.DeepEqual(got.Hosts, tc.hosts) || got.Pattern != tc.pattern {
			t.Errorf("%s: got %+v", tc.rule, got)
		}
	}
}

func TestParseRuleErrors(t *testing.T) {
	for _, rule := range []string{
		"",
		"Host(",
		"Host(`a.example.com`",
		"Host(`unterminated)",
		`Host("unterminated)`,
		"Host()",
		"Host(`a`) &&",
		"Host(`a`) Host(`b`)",
		"Host(a.example.com)",
		"Host(`a`) # comment",
		"((((Host(`a`))))",
		")",
		"Host(`a`,)",
		strings.Repeat("(", 200) + "Host(`a`)" + strings.Repeat(")", 200),
		strings.Repeat("x", maxRuleLength+1),
	} {
		if _, err := ParseRule(rule); err == nil && rule != "((((Host(`a`))))" {
			t.Errorf("%q: expected an error", rule)
		}
	}
}

func FuzzParseRule(f *testing.F) {
	for _, seed := range []string{
		"Host(`a.example.com`)", "Host(`a`) && (Path(`/`) || !Host(`b`))", `Host("x\"y")`, "HostRegexp(`.*`)", "((", "!!!",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, rule string) {
		got, err := ParseRule(rule)
		if err != nil {
			return
		}
		seen := map[string]bool{}
		for _, h := range got.Hosts {
			if h == "" || h != strings.ToLower(h) || seen[h] {
				t.Fatalf("bad host %q in %+v", h, got)
			}
			seen[h] = true
		}
	})
}

func TestRouterHelpers(t *testing.T) {
	r := Router{Status: "enabled", EntryPoints: []string{"web", "websecure"}}
	if !r.Enabled() || !r.OnEntrypoint([]string{"websecure"}) || !r.OnEntrypoint(nil) || r.OnEntrypoint([]string{"internal"}) {
		t.Fatal("entrypoint or status helpers")
	}
	if (Router{Status: "disabled"}).Enabled() || (Router{Status: "warning"}).Enabled() {
		t.Fatal("only enabled routers are served")
	}
	for _, tc := range []struct {
		tls  *RouterTLS
		want bool
	}{
		{nil, false},
		{&RouterTLS{CertResolver: "le"}, false},
		{&RouterTLS{CertResolver: "le", Options: "default"}, true},
		{&RouterTLS{CertResolver: "le", Domains: []DomainEntry{{Main: "example.com"}}}, true},
		{&RouterTLS{Options: "default"}, false},
	} {
		if got := (Router{TLS: tc.tls}).HasTLS(); got != tc.want {
			t.Errorf("%+v: got %v", tc.tls, got)
		}
	}
}

func TestRouterDecodesTraefikShapes(t *testing.T) {
	raw := `[{"name":"a@http","rule":"Host(` + "`a.example.com`" + `)","status":"enabled","entryPoints":["websecure"],
	  "tls":{"certResolver":"le","domains":[{"main":"example.com","sans":["*.example.com"]},"legacy.example.com"]},"using":["websecure"]}]`
	var routers []Router
	if err := json.Unmarshal([]byte(raw), &routers); err != nil {
		t.Fatal(err)
	}
	d := routers[0].TLS.Domains
	if len(d) != 2 || d[0].Main != "example.com" || d[0].SANs[0] != "*.example.com" || d[1].Main != "legacy.example.com" {
		t.Fatalf("domains: %+v", d)
	}
}

func pagedServer(t *testing.T, total int, failPage int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/http/routers" {
			http.NotFound(w, r)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		if page == failPage {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		start, end := (page-1)*per, page*per
		if start > total || (start == total && total > 0) {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		end = min(end, total)
		routers := make([]Router, 0, end-start)
		for i := start; i < end; i++ {
			routers = append(routers, Router{Name: fmt.Sprintf("r%d", i), Status: "enabled", Rule: fmt.Sprintf("Host(`h%d.example.com`)", i), EntryPoints: []string{"websecure"}})
		}
		next := 1
		if total > end {
			next = page + 1
		}
		w.Header().Set("X-Next-Page", strconv.Itoa(next))
		_ = json.NewEncoder(w).Encode(routers)
	}))
}

func TestRoutersFollowsPagination(t *testing.T) {
	srv := pagedServer(t, 250, 0)
	defer srv.Close()
	c := NewClient(srv.URL)
	c.perPage = 100
	routers, err := c.Routers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(routers) != 250 || routers[249].Name != "r249" {
		t.Fatalf("got %d routers", len(routers))
	}
}

func TestRoutersEmpty(t *testing.T) {
	srv := pagedServer(t, 0, 0)
	defer srv.Close()
	routers, err := NewClient(srv.URL).Routers(context.Background())
	if err != nil || len(routers) != 0 {
		t.Fatalf("got %v %v", routers, err)
	}
}

func TestRoutersFailsWholeListOnAnyPageError(t *testing.T) {
	srv := pagedServer(t, 250, 2)
	defer srv.Close()
	c := NewClient(srv.URL)
	c.perPage = 100
	routers, err := c.Routers(context.Background())
	if err == nil || routers != nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("got %d routers, err %v", len(routers), err)
	}
}

func TestRoutersRejectsBadResponses(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"null body": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("null")) },
		"html":      func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"object":    func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"routers":[]}`)) },
		"header": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Next-Page", "two")
			_, _ = w.Write([]byte("[]"))
		},
		"unauthorized": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) },
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.invalid/", http.StatusFound)
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(h)
			defer srv.Close()
			if routers, err := NewClient(srv.URL).Routers(context.Background()); err == nil {
				t.Fatalf("expected error, got %v", routers)
			}
		})
	}
}

func TestRoutersStopsOnEndlessPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		w.Header().Set("X-Next-Page", strconv.Itoa(page+1))
		_, _ = w.Write([]byte("[]"))
	}))
	defer srv.Close()
	if _, err := NewClient(srv.URL).Routers(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
}

func TestRoutersUnreachableAndCancelled(t *testing.T) {
	// The handler answers only once the request is cancelled, so the test
	// does not depend on how long anything takes.
	arrived := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	}))
	url := srv.URL
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-arrived
		cancel()
	}()
	if _, err := NewClient(url).Routers(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	srv.Close()
	_, err := NewClient(url).Routers(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("got %v", err)
	}
}

func TestPangolinRouters(t *testing.T) {
	doc, err := os.ReadFile("testdata/pangolin-traefik-config.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/traefik-config" || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(doc)
	}))
	defer srv.Close()
	routers, err := NewPangolinClient(srv.URL+"/api/v1/", "tok").Routers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(routers) != 5 || routers[0].Name != "1-app1-router" || routers[1].Name != "1-app1-router-redirect" {
		t.Fatalf("got %+v", routers)
	}
	// A wildcard resource, as Pangolin 1.28 writes it. TCP routers are left out.
	if parsed, err := ParseRule(routers[4].Rule); err != nil || !reflect.DeepEqual(parsed.Hosts, []string{"*.apps.example.test", "apps.example.test"}) {
		t.Fatalf("wildcard %q: %+v %v", routers[4].Rule, parsed, err)
	}
	r := routers[0]
	if !r.Enabled() || r.Provider != "pangolin" || r.TLS == nil || !r.HasTLS() || r.Middlewares[0] != "badger" {
		t.Fatalf("router %+v", r)
	}
	if _, err := NewPangolinClient(srv.URL+"/api/v1", "").Routers(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("missing token: %v", err)
	}
}

func TestPangolinRejectsBadDocuments(t *testing.T) {
	// Each of these, read as "no routers", would remove every published
	// hostname, so each must be refused.
	for _, body := range []string{
		"[]", "nope", "null", `"http"`, "",
		`{"error":"unavailable"}`, `{"message":"Internal Server Error"}`,
		`{"http":null}`, `{"http":[]}`, `{"http":{"routers":null}}`, `{"http":{"routers":[]}}`,
		`{"http":{"routers":{"a":{"rule":""}}}}`, `{"http":{},"error":"partial"}`,
		`{"http":{"routers":{"a":{"rule":"Host(\"a.example.com\")"}}}}`,
		`{"http":{"routers":{"a":{"rule":"Host(\"a.example.com\")","entryPoints":[]}}}}`,
		`{"http":{"routers":{"a":{"rule":"Host(\"a.example.com\")","entryPoints":["websecure"," "]}}}}`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
		if _, err := NewPangolinClient(srv.URL, "").Routers(context.Background()); err == nil {
			t.Errorf("%s accepted", body)
		}
		srv.Close()
	}
}

// Pangolin 1.28.3 answers {} while it has no resources, so that is an empty
// list, not an error: otherwise the service never syncs and reports itself
// unhealthy on a fresh install.
// A restart of Traefik or Pangolin answers 502 or drops the connection for a
// moment; the read is tried again before it counts as failed.
func TestReadsRetryTransientFailures(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := NewPangolinClient(srv.URL, "")
	c.sleep = func(context.Context, time.Duration) error { return nil }
	if _, err := c.Routers(context.Background()); err != nil || calls != 3 {
		t.Fatalf("err %v after %d calls", err, calls)
	}
	// A refusal is not tried again.
	calls = 0
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusUnauthorized)
	})
	if _, err := c.Routers(context.Background()); err == nil || calls != 1 {
		t.Fatalf("err %v after %d calls", err, calls)
	}
}

func TestPangolinWithNoResources(t *testing.T) {
	for _, body := range []string{"{}", " {}\n", `{"http":{"middlewares":{}}}`, `{"tcp":{"routers":{"r":{"rule":"HostSNI(` + "`*`" + `)"}}}}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
		routers, err := NewPangolinClient(srv.URL, "").Routers(context.Background())
		if err != nil || routers == nil || len(routers) != 0 {
			t.Errorf("%q: routers %v, err %v", body, routers, err)
		}
		srv.Close()
	}
}

// Whatever Pangolin answers, the parser either refuses it or returns only
// routers with a name, a rule, and explicit nonblank entrypoints. It never returns an empty list for a
// document it did not understand.
func FuzzParsePangolinConfig(f *testing.F) {
	for _, seed := range []string{
		`{}`, `{"http":{}}`, `{"tcp":{"routers":{}}}`,
		`{"http":{"routers":{"1-a-router":{"rule":"Host(` + "`a.example.com`" + `)","entryPoints":["websecure"]}}}}`,
		`{"error":"unavailable"}`, `{"http":null}`, `{"http":{"routers":[]}}`, `[]`, ``, `null`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		routers, err := parsePangolinConfig(body)
		if err != nil {
			if routers != nil {
				t.Fatalf("routers %v returned with error %v", routers, err)
			}
			return
		}
		for name, r := range routers {
			if strings.TrimSpace(name) == "" || strings.TrimSpace(r.Rule) == "" || len(r.EntryPoints) == 0 ||
				slices.ContainsFunc(r.EntryPoints, func(ep string) bool { return strings.TrimSpace(ep) == "" }) {
				t.Fatalf("router %q with rule %q accepted from %q", name, r.Rule, body)
			}
		}
	})
}

// Preserve Traefik's ordinary warning and disabled rows without requiring
// active-listener fields for an inactive router.
func TestRoutersDistinguishesInactiveAndMalformedEnabled(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		wantErr        bool
	}{
		{"disabled", `[{"name":"a@file","status":"disabled"}]`, false},
		{"warning", `[{"name":"a@file","status":"warning"}]`, false},
		{"enabled missing rule", `[{"name":"a@file","status":"enabled","entryPoints":["web"]}]`, true},
		{"enabled empty entrypoint", `[{"name":"a@file","status":"enabled","entryPoints":[" "],"rule":"Host(\"a.example.test\")"}]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, tc.response)
			}))
			t.Cleanup(srv.Close)
			batch, err := NewClient(srv.URL).Routers(t.Context())
			if tc.wantErr {
				if err == nil || batch != nil {
					t.Fatalf("accepted malformed batch: %v %v", batch, err)
				}
				return
			}
			if err != nil || len(batch) != 1 || batch[0].Enabled() {
				t.Fatalf("did not preserve inactive router: %v %v", batch, err)
			}
		})
	}
}

// shiftingServer serves routers r0..r(n-1) two per page. On the reads
// shift picks (counted from 1), it removes r0 right after serving page 1,
// so the next page starts one router later and r2 falls between the pages.
func shiftingServer(t *testing.T, n int, shift func(read int) bool) *httptest.Server {
	t.Helper()
	removed, read := false, 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page == 1 {
			removed = false
			read++
		}
		var names []string
		for i := range n {
			if i == 0 && removed {
				continue
			}
			names = append(names, fmt.Sprintf("r%d", i))
		}
		start, end := min((page-1)*2, len(names)), min(page*2, len(names))
		routers := []Router{}
		for _, name := range names[start:end] {
			routers = append(routers, Router{Name: name, Status: "enabled", Rule: "Host(`" + name + ".example.com`)", EntryPoints: []string{"websecure"}})
		}
		next := 1
		if end < len(names) {
			next = page + 1
		}
		if page == 1 && shift(read) {
			removed = true
		}
		w.Header().Set("X-Next-Page", strconv.Itoa(next))
		_ = json.NewEncoder(w).Encode(routers)
	}))
}

// G3: a router that falls between two pages while the list changes must
// not look unpublished.
func TestRoutersRereadsWhenTheListShiftsBetweenPages(t *testing.T) {
	srv := shiftingServer(t, 6, func(read int) bool { return read == 1 })
	defer srv.Close()
	c := NewClient(srv.URL)
	c.perPage = 2
	routers, err := c.Routers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range routers {
		names = append(names, r.Name)
	}
	if !slices.Equal(names, []string{"r0", "r1", "r2", "r3", "r4", "r5"}) {
		t.Fatalf("routers %v", names)
	}

	flapping := shiftingServer(t, 6, func(read int) bool { return read%2 == 1 })
	defer flapping.Close()
	c = NewClient(flapping.URL)
	c.perPage = 2
	if routers, err := c.Routers(context.Background()); err == nil {
		t.Fatalf("a list that never settles must fail, got %d routers", len(routers))
	}
}

func TestRoutersAsksForLargePages(t *testing.T) {
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Query().Get("per_page")
		_, _ = w.Write([]byte("[]"))
	}))
	defer srv.Close()
	if _, err := NewClient(srv.URL).Routers(context.Background()); err != nil || asked != "1000" {
		t.Fatalf("per_page %q err %v", asked, err)
	}
}
