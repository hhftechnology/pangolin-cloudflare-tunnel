package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// These tests replay answers recorded from Cloudflare's real API (see
// testdata/recorded/README.md) through the client, so the client is checked
// against what Cloudflare actually sends, not only against our own fakes.

const (
	recAccount = "acct0000000000000000000000000001"
	recTunnel  = "6ff42ae2-765d-4adf-8112-31c55c1551ef"
	recZone    = "zone0000000000000000000000000001"
)

func recorded(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "recorded", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// replay answers each request with a recorded file chosen by route, and
// keeps the body of the last configuration PUT.
func replay(t *testing.T, routes map[string]string) (*Client, *[]byte) {
	t.Helper()
	var put []byte
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" {
			key += "?" + r.URL.RawQuery
		}
		file, ok := routes[key]
		if !ok {
			t.Errorf("unexpected request %s", key)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodPut {
			put, _ = io.ReadAll(r.Body)
		}
		status := http.StatusOK
		if file == "error-no-catch-all.json" {
			status = http.StatusBadRequest
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(recorded(t, file))
	})
	c.account, c.tunnel = recAccount, recTunnel
	return c, &put
}

const tunnelPath = "/accounts/" + recAccount + "/cfd_tunnel/" + recTunnel

func TestRecordedTunnel(t *testing.T) {
	c, _ := replay(t, map[string]string{"GET " + tunnelPath: "tunnel.json"})
	tun, err := c.Tunnel(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tun.ID != recTunnel || tun.Status != "inactive" || tun.ConfigSrc != "cloudflare" || len(tun.Connections) != 0 {
		t.Fatalf("got %+v", tun)
	}
}

func TestRecordedNewTunnelHasNoRules(t *testing.T) {
	c, _ := replay(t, map[string]string{"GET " + tunnelPath + "/configurations": "configuration-new.json"})
	rules, err := c.Ingress(context.Background())
	if err != nil || len(rules) != 0 {
		t.Fatalf("rules %v, error %v", rules, err)
	}
}

// Writing back the rules as read must send Cloudflare the configuration it
// gave us, every field included: settings this client does not know about
// (keepAliveConnections, warp-routing, the global originRequest) survive.
func TestRecordedConfigurationRoundTrips(t *testing.T) {
	c, put := replay(t, map[string]string{
		"GET " + tunnelPath + "/configurations": "configuration.json",
		"PUT " + tunnelPath + "/configurations": "configuration.json",
	})
	ctx := context.Background()
	rules, err := c.Ingress(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 4 || rules[0].Hostname != "app.pct-test.example.com" ||
		rules[0].OriginRequest == nil || rules[0].OriginRequest.NoTLSVerify == nil || !*rules[0].OriginRequest.NoTLSVerify ||
		rules[2].Path != "^/admin" || rules[3].Hostname != "" || rules[3].Service != "http_status:404" {
		t.Fatalf("parsed %+v", rules)
	}
	if err := c.SetIngress(ctx, rules, rules); err != nil {
		t.Fatal(err)
	}
	var sent, want struct {
		Config any `json:"config"`
	}
	if err := json.Unmarshal(*put, &sent); err != nil {
		t.Fatal(err)
	}
	var file struct {
		Result struct {
			Config any `json:"config"`
		} `json:"result"`
	}
	if err := json.Unmarshal(recorded(t, "configuration.json"), &file); err != nil {
		t.Fatal(err)
	}
	want.Config = file.Result.Config
	if !reflect.DeepEqual(sent, want) {
		got, _ := json.MarshalIndent(sent, "", "  ")
		t.Fatalf("sent a different configuration:\n%s", got)
	}
}

func TestRecordedDNSPages(t *testing.T) {
	path := "/zones/" + recZone + "/dns_records"
	c, _ := replay(t, map[string]string{
		"GET " + path + "?page=1&per_page=100": "dns-page-1.json",
		"GET " + path + "?page=2&per_page=100": "dns-page-2.json",
	})
	recs, err := c.DNSRecords(context.Background(), recZone)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[1].Name != "ssh.pct-test.example.com" || recs[0].Proxied == nil || !*recs[0].Proxied ||
		recs[0].Content != recTunnel+".cfargotunnel.com" || recs[0].Comment != "managed by pangolin-cloudflare-tunnel" {
		t.Fatalf("got %+v", recs)
	}
}

func TestRecordedDNSWrites(t *testing.T) {
	path := "/zones/" + recZone + "/dns_records"
	c, _ := replay(t, map[string]string{
		"POST " + path: "dns-create.json",
		"DELETE " + path + "/rec00000000000000000000000000002": "dns-delete.json",
	})
	ctx := context.Background()
	yes := true
	rec, err := c.CreateDNS(ctx, recZone, DNSRecord{Type: "CNAME", Name: "app.pct-test.example.com", Content: recTunnel + ".cfargotunnel.com", Proxied: &yes})
	if err != nil || rec.ID != "rec00000000000000000000000000001" {
		t.Fatalf("record %+v, error %v", rec, err)
	}
	if err := c.DeleteDNS(ctx, recZone, "rec00000000000000000000000000002"); err != nil {
		t.Fatal(err)
	}
}

func TestRecordedRefusalIsTyped(t *testing.T) {
	c, _ := replay(t, map[string]string{
		"GET " + tunnelPath + "/configurations": "configuration-new.json",
		"PUT " + tunnelPath + "/configurations": "error-no-catch-all.json",
	})
	err := c.SetIngress(context.Background(), nil, []IngressRule{{Service: "http_status:404"}})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Code != 1056 {
		t.Fatalf("got %v", err)
	}
}
