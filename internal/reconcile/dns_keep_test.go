package reconcile

import (
	"context"
	"slices"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

// G5: turning the proxy on for an existing CNAME keeps the tags and
// settings someone set on it in Cloudflare.
func TestDNSUpdateKeepsTagsAndSettings(t *testing.T) {
	e, src, cf, _ := newEngine(t, testConfig())
	cf.add("zone1", cloudflare.DNSRecord{Type: "CNAME", Name: "a.example.com", Content: target, Proxied: ptr(false),
		Tags: []string{"team:web"}, Settings: []byte(`{"flatten_cname":false}`)})
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)")}, nil)
	if !e.Poll(context.Background(), TriggerStartup, true) {
		t.Fatal("sync failed")
	}
	rec := cf.records["zone1"][0]
	if rec.Proxied == nil || !*rec.Proxied {
		t.Fatal("proxy not turned on")
	}
	if !slices.Equal(rec.Tags, []string{"team:web"}) || string(rec.Settings) != `{"flatten_cname":false}` {
		t.Fatalf("tags %v settings %s", rec.Tags, rec.Settings)
	}
}

// G7: the same settings in another key order or spacing are the same record.
func TestSameAddressComparesSettingsByValue(t *testing.T) {
	a := cloudflare.DNSRecord{Type: "A", Name: "a.example.com", Content: "203.0.113.1",
		Settings: []byte(`{"ipv4_only":false,"ipv6_only":false}`)}
	b := a
	b.Settings = []byte(`{ "ipv6_only": false, "ipv4_only": false }`)
	if !sameAddress(a, b, true) {
		t.Error("reordered settings counted as a change")
	}
	b.Settings = []byte(`{"ipv4_only":true,"ipv6_only":false}`)
	if sameAddress(a, b, true) {
		t.Error("a changed setting was missed")
	}
	a.Settings, b.Settings = nil, []byte(`{}`)
	if !sameAddress(a, b, true) {
		t.Error("no settings and empty settings counted as a change")
	}
}
