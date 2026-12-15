package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const token = "super-secret-token"

func newTest(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(srv.URL, token, "acc", "tun")
	c.sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	return c, srv
}

func ok(w http.ResponseWriter, result any, info *pageInfo) {
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result, "result_info": info, "errors": []any{}})
}

func fail(w http.ResponseWriter, status, code int) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []any{map[string]any{"code": code, "message": "secret detail " + token}}})
}

func TestTunnel(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.URL.Path != "/accounts/acc/cfd_tunnel/tun" {
			fail(w, 403, 10000)
			return
		}
		ok(w, map[string]any{"id": "tun", "name": "home", "status": "healthy", "connections": []any{
			map[string]any{"colo_name": "ams01", "opened_at": "2026-12-14T10:00:00Z"},
		}}, nil)
	})
	tun, err := c.Tunnel(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tun.Status != "healthy" || len(tun.Connections) != 1 || tun.Connections[0].ColoName != "ams01" {
		t.Fatalf("got %+v", tun)
	}
}

func TestErrorsAreSafeAndTyped(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { fail(w, 403, 9109) })
	_, err := c.Tunnel(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 403 || apiErr.Code != 9109 {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "secret detail") {
		t.Fatalf("error leaks provider details: %v", err)
	}
	if !strings.Contains(err.Error(), "permissions") {
		t.Fatalf("missing hint: %v", err)
	}
}

func TestSuccessFalseWithHTTP200(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":1003}]}`))
	})
	_, err := c.Tunnel(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 1003 {
		t.Fatalf("got %v", err)
	}
}

func TestInvalidResponses(t *testing.T) {
	for name, body := range map[string]string{
		"not json":    "<html>",
		"null result": `{"success":true,"result":null}`,
		"no id":       `{"success":true,"result":{"name":"x"}}`,
		"wrong type":  `{"success":true,"result":[1,2]}`,
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
			if _, err := c.Tunnel(context.Background()); !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestReadRetriesOnServerErrors(t *testing.T) {
	var calls atomic.Int32
	var delays []time.Duration
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.Header().Set("Retry-After", "2")
			fail(w, 503, 0)
			return
		}
		ok(w, map[string]any{"id": "tun"}, nil)
	})
	c.sleep = func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }
	if _, err := c.Tunnel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || len(delays) != 2 || delays[0] != 2*time.Second {
		t.Fatalf("calls %d delays %v", calls.Load(), delays)
	}
}

func TestReadGivesUpAfterRetries(t *testing.T) {
	var calls atomic.Int32
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); fail(w, 502, 0) })
	_, err := c.Tunnel(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 502 || calls.Load() != 4 {
		t.Fatalf("calls %d err %v", calls.Load(), err)
	}
}

func TestWritesRetryOnlyOn429(t *testing.T) {
	for _, tc := range []struct {
		status int
		calls  int32
	}{{500, 1}, {429, 2}} {
		var calls atomic.Int32
		c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				fail(w, tc.status, 0)
				return
			}
			ok(w, map[string]any{}, nil)
		})
		err := c.DeleteDNS(context.Background(), "zone", "rec")
		if calls.Load() != tc.calls {
			t.Fatalf("status %d: calls %d err %v", tc.status, calls.Load(), err)
		}
	}
}

func TestRetryStopsWhenContextEnds(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { fail(w, 503, 0) })
	ctx, cancel := context.WithCancel(context.Background())
	c.sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	if _, err := c.Tunnel(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestRetryAfterParsing(t *testing.T) {
	h := http.Header{}
	if d := retryAfter(h, 0); d != 500*time.Millisecond {
		t.Fatal(d)
	}
	if d := retryAfter(h, 2); d != 2*time.Second {
		t.Fatal(d)
	}
	h.Set("Retry-After", "600")
	if d := retryAfter(h, 0); d != 30*time.Second {
		t.Fatal("cap", d)
	}
	h.Set("Retry-After", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
	if d := retryAfter(h, 0); d != 0 {
		t.Fatal("past date", d)
	}
}

func TestUnreachable(t *testing.T) {
	c, srv := newTest(t, func(w http.ResponseWriter, r *http.Request) {})
	srv.Close()
	_, err := c.Tunnel(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("got %v", err)
	}
}

func TestInvalidIDsNeverReachTheNetwork(t *testing.T) {
	var calls atomic.Int32
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	bad := New(c.base, token, "../acc", "tun")
	if _, err := bad.Tunnel(context.Background()); err == nil {
		t.Fatal("bad account accepted")
	}
	if _, err := c.DNSRecords(context.Background(), "zone/../x"); err == nil {
		t.Fatal("bad zone accepted")
	}
	if err := c.UpdateDNS(context.Background(), "zone", "id?x=1", DNSRecord{}); err == nil {
		t.Fatal("bad record accepted")
	}
	if err := c.DeleteDNS(context.Background(), "zone", ""); err == nil {
		t.Fatal("empty record accepted")
	}
	if _, err := New(c.base, "", "acc", "tun").Tunnel(context.Background()); err == nil {
		t.Fatal("empty token accepted")
	}
	if calls.Load() != 0 {
		t.Fatalf("%d calls", calls.Load())
	}
}

func TestSetIngressKeepsOtherSettings(t *testing.T) {
	var put map[string]map[string]json.RawMessage
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/accounts/acc/cfd_tunnel/tun/configurations" {
			fail(w, 404, 0)
			return
		}
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"success":true,"result":{"tunnel_id":"tun","version":3,"config":{
				"ingress":[{"hostname":"old.example.com","service":"http://x"},{"service":"http_status:404"}],
				"warp-routing":{"enabled":true},"originRequest":{"connectTimeout":10}}}}`))
		case http.MethodPut:
			if r.Header.Get("Content-Type") != "application/json" {
				fail(w, 400, 0)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&put)
			ok(w, map[string]any{}, nil)
		}
	})
	rules, err := c.Ingress(context.Background())
	if err != nil || len(rules) != 2 || rules[0].Hostname != "old.example.com" {
		t.Fatalf("ingress %v %v", rules, err)
	}
	yes := true
	err = c.SetIngress(context.Background(), rules, []IngressRule{
		{Hostname: "new.example.com", Service: "https://traefik:443", OriginRequest: &OriginRequest{NoTLSVerify: &yes, OriginServerName: "new.example.com"}},
		{Service: "http_status:404"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := put["config"]
	if string(cfg["warp-routing"]) != `{"enabled":true}` || string(cfg["originRequest"]) != `{"connectTimeout":10}` {
		t.Fatalf("lost settings: %s", cfg)
	}
	var sent []IngressRule
	_ = json.Unmarshal(cfg["ingress"], &sent)
	if len(sent) != 2 || sent[0].Hostname != "new.example.com" || !*sent[0].OriginRequest.NoTLSVerify {
		t.Fatalf("ingress sent: %s", cfg["ingress"])
	}
}

// A route made by hand keeps every field, also ones this client does not
// name, when the service writes the list back.
func TestSetIngressKeepsUnnamedRuleFields(t *testing.T) {
	var put map[string]map[string]json.RawMessage
	const current = `[{"hostname":"ssh.example.com","service":"ssh://10.0.0.5:22",
		"originRequest":{"connectTimeout":30,"access":{"required":true,"teamName":"t","audTag":["a"]},"noTLSVerify":true}},
		{"service":"http_status:503"}]`
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"success":true,"result":{"tunnel_id":"tun","version":1,"config":{"ingress":` + current + `}}}`))
		case http.MethodPut:
			_ = json.NewDecoder(r.Body).Decode(&put)
			ok(w, map[string]any{}, nil)
		}
	})
	rules, err := c.Ingress(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// A new managed route goes first; the hand-made one is sent back as read.
	next := append([]IngressRule{{Hostname: "new.example.com", Service: "https://traefik:443"}}, rules...)
	if err := c.SetIngress(context.Background(), rules, next); err != nil {
		t.Fatal(err)
	}
	var sent []map[string]any
	if err := json.Unmarshal(put["config"]["ingress"], &sent); err != nil || len(sent) != 3 {
		t.Fatalf("sent %s", put["config"]["ingress"])
	}
	var want []map[string]any
	_ = json.Unmarshal([]byte(current), &want)
	for i, w := range want {
		a, _ := json.Marshal(sent[i+1])
		b, _ := json.Marshal(w)
		if string(a) != string(b) {
			t.Errorf("rule %d\n got %s\nwant %s", i+1, a, b)
		}
	}
}

// When someone edits the tunnel's routes between the read and the write,
// nothing is written.
func TestSetIngressRefusesAChangedList(t *testing.T) {
	puts := 0
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			puts++
		}
		_, _ = w.Write([]byte(`{"success":true,"result":{"tunnel_id":"tun","version":1,"config":{"ingress":[
			{"hostname":"added.example.com","service":"http://10.0.0.4"},{"service":"http_status:404"}]}}}`))
	})
	base := []IngressRule{{Service: "http_status:404"}}
	err := c.SetIngress(context.Background(), base, []IngressRule{{Hostname: "a.example.com", Service: "http://a"}, {Service: "http_status:404"}})
	if !errors.Is(err, ErrIngressChanged) || puts != 0 {
		t.Fatalf("err %v, %d writes", err, puts)
	}
}

func TestSetIngressNeedsCatchAll(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) { t.Error("no request expected") })
	for _, rules := range [][]IngressRule{nil, {{Hostname: "a.example.com", Service: "http://a"}}} {
		if err := c.SetIngress(context.Background(), nil, rules); err == nil {
			t.Fatalf("accepted %v", rules)
		}
	}
}

func TestEmptyRemoteConfiguration(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"result":{"tunnel_id":"tun","version":0,"config":null}}`))
	})
	rules, err := c.Ingress(context.Background())
	if err != nil || len(rules) != 0 {
		t.Fatalf("got %v %v", rules, err)
	}
}

func TestDNSRecordsPaginates(t *testing.T) {
	total := 230
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		var out []DNSRecord
		for i := (page - 1) * per; i < min(page*per, total); i++ {
			out = append(out, DNSRecord{ID: fmt.Sprint(i), Type: "CNAME", Name: fmt.Sprintf("h%d.example.com", i)})
		}
		ok(w, out, &pageInfo{Page: page, PerPage: per, TotalPages: (total + per - 1) / per, Count: len(out), TotalCount: total})
	})
	recs, err := c.DNSRecords(context.Background(), "zone")
	if err != nil || len(recs) != total {
		t.Fatalf("got %d %v", len(recs), err)
	}
}

func TestDNSWrites(t *testing.T) {
	var seen []string
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
		if r.Method == http.MethodPost {
			ok(w, DNSRecord{ID: "new", Type: "CNAME", Name: "a.example.com"}, nil)
			return
		}
		ok(w, map[string]any{"id": "x"}, nil)
	})
	proxied := true
	rec := DNSRecord{ID: "ignored", Type: "CNAME", Name: "a.example.com", Content: "tun.cfargotunnel.com", Proxied: &proxied, TTL: 1}
	created, err := c.CreateDNS(context.Background(), "zone", rec)
	if err != nil || created.ID != "new" {
		t.Fatalf("create %v %v", created, err)
	}
	if err := c.UpdateDNS(context.Background(), "zone", "rec1", rec); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteDNS(context.Background(), "zone", "rec1"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`POST /zones/zone/dns_records {"type":"CNAME","name":"a.example.com","content":"tun.cfargotunnel.com","proxied":true,"ttl":1}`,
		`PUT /zones/zone/dns_records/rec1 {"type":"CNAME","name":"a.example.com","content":"tun.cfargotunnel.com","proxied":true,"ttl":1}`,
		`DELETE /zones/zone/dns_records/rec1 `,
	}
	for i := range want {
		if strings.TrimSpace(seen[i]) != strings.TrimSpace(want[i]) {
			t.Errorf("request %d:\n got %s\nwant %s", i, seen[i], want[i])
		}
	}
}

func FuzzDecodeEnvelope(f *testing.F) {
	for _, s := range []string{`{"success":true,"result":{"id":"x"}}`, `{"success":false}`, `null`, `[]`, `{"result":1}`} {
		f.Add(s, 200)
	}
	f.Fuzz(func(t *testing.T, body string, status int) {
		if status < 100 || status > 599 {
			return
		}
		resp := &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
		var tun Tunnel
		_, err := decode(resp, &tun)
		if err != nil && strings.Contains(err.Error(), body) && len(body) > 8 {
			t.Fatalf("error echoes the body: %v", err)
		}
	})
}

func TestSetIngressRechecksConfigurationEnvelope(t *testing.T) {
	for _, tc := range []struct{ name, result string }{
		{"empty", `{}`},
		{"missing revision", `{"tunnel_id":"tun","config":{}}`},
		{"negative revision", `{"tunnel_id":"tun","version":-1,"config":{}}`},
		{"missing config on new tunnel", `{"tunnel_id":"tun","version":0}`},
		{"null existing config", `{"tunnel_id":"tun","version":1,"config":null}`},
		{"wrong tunnel", `{"tunnel_id":"not-tun","version":0,"config":null}`},
		{"null ingress", `{"tunnel_id":"tun","version":1,"config":{"ingress":null}}`},
		{"non-object config", `{"tunnel_id":"tun","version":1,"config":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					writes.Add(1)
				}
				_, _ = fmt.Fprintf(w, `{"success":true,"result":%s}`, tc.result)
			})
			if err := c.SetIngress(t.Context(), nil, []IngressRule{{Service: "http_status:404"}}); !errors.Is(err, ErrInvalidResponse) || writes.Load() != 0 {
				t.Fatalf("want invalid response and no writes, got %v with %d writes", err, writes.Load())
			}
		})
	}
}

func TestDNSRecordsRejectsIncompleteSnapshots(t *testing.T) {
	type response struct {
		batch []DNSRecord
		info  *pageInfo
	}
	a := DNSRecord{ID: "first", Type: "A", Name: "first.example.com"}
	b := DNSRecord{ID: "second", Type: "A", Name: "second.example.com"}
	replay := []struct {
		name  string
		pages []response
	}{
		{"malformed page number", []response{
			{[]DNSRecord{a}, &pageInfo{Page: 1, PerPage: 1, Count: 1, TotalPages: 2, TotalCount: 2}},
			{[]DNSRecord{b}, &pageInfo{Page: 1, PerPage: 1, Count: 1, TotalPages: 2, TotalCount: 2}},
		}},
		{"repeated record on next page", []response{
			{[]DNSRecord{a}, &pageInfo{Page: 1, PerPage: 1, Count: 1, TotalPages: 2, TotalCount: 2}},
			{[]DNSRecord{a}, &pageInfo{Page: 2, PerPage: 1, Count: 1, TotalPages: 2, TotalCount: 2}},
		}},
		{"empty intermediate page", []response{
			{[]DNSRecord{a}, &pageInfo{Page: 1, PerPage: 1, Count: 1, TotalPages: 3, TotalCount: 3}},
			{[]DNSRecord{}, &pageInfo{Page: 2, PerPage: 1, Count: 0, TotalPages: 3, TotalCount: 3}},
		}},
		{"truncated last page", []response{
			{[]DNSRecord{a}, &pageInfo{Page: 1, PerPage: 1, Count: 1, TotalPages: 2, TotalCount: 2}},
			{[]DNSRecord{}, &pageInfo{Page: 2, PerPage: 1, Count: 0, TotalPages: 2, TotalCount: 2}},
		}},
		{"wrong announced page count", []response{
			{[]DNSRecord{a}, &pageInfo{Page: 1, PerPage: 1, Count: 1, TotalPages: 1, TotalCount: 2}},
		}},
		{"wrong record count on last page", []response{
			{[]DNSRecord{a}, &pageInfo{Page: 1, PerPage: 1, Count: 1, TotalPages: 2, TotalCount: 2}},
			{[]DNSRecord{b}, &pageInfo{Page: 2, PerPage: 1, Count: 0, TotalPages: 2, TotalCount: 2}},
		}},
		{"zone count changed between pages", []response{
			{[]DNSRecord{a}, &pageInfo{Page: 1, PerPage: 1, Count: 1, TotalPages: 2, TotalCount: 2}},
			{[]DNSRecord{b}, &pageInfo{Page: 2, PerPage: 1, Count: 1, TotalPages: 3, TotalCount: 3}},
		}},
		{"missing metadata mid-read", []response{
			{[]DNSRecord{a}, &pageInfo{Page: 1, PerPage: 1, Count: 1, TotalPages: 2, TotalCount: 2}},
			{[]DNSRecord{b}, nil},
		}},
		{"page bound exceeded", []response{
			{[]DNSRecord{a}, &pageInfo{Page: 1, PerPage: 1, Count: 1, TotalPages: maxDNSPages + 1, TotalCount: maxDNSPages + 1}},
		}},
	}
	for _, tt := range replay {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
				page, err := strconv.Atoi(r.URL.Query().Get("page"))
				if err != nil || page < 1 || page > len(tt.pages) || r.Method != http.MethodGet {
					t.Errorf("unexpected requests: %s %s", r.Method, r.URL)
					fail(w, http.StatusBadRequest, 0)
					return
				}
				calls.Add(1)
				p := tt.pages[page-1]
				ok(w, p.batch, p.info)
			})
			records, err := c.DNSRecords(t.Context(), "zone")
			if records != nil || !errors.Is(err, ErrInvalidResponse) || int(calls.Load()) != len(tt.pages) {
				t.Fatalf("incomplete read escaped: %+v; err %v after %d calls; want %d", records, err, calls.Load(), len(tt.pages))
			}
		})
	}
}

func TestDNSRecordsContinuesFullPagesWithoutMetadata(t *testing.T) {
	batch := make([]DNSRecord, dnsPageSize)
	for i := range batch {
		batch[i] = DNSRecord{ID: fmt.Sprintf("record-%d", i)}
	}
	var calls atomic.Int32
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Query().Get("page") {
		case "1":
			ok(w, batch, nil)
		case "2":
			ok(w, []DNSRecord{{ID: "last-record"}}, nil)
		default:
			t.Errorf("unexpected page: %s", r.URL)
			fail(w, http.StatusBadRequest, 0)
		}
	})
	records, err := c.DNSRecords(t.Context(), "zone")
	if err != nil || len(records) != dnsPageSize+1 || records[dnsPageSize].ID != "last-record" || calls.Load() != 2 {
		t.Fatalf("fallback read got %d records in %d requests: %v", len(records), calls.Load(), err)
	}
}
