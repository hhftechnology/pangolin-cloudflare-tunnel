//go:build live

package live

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
)

func TestCleanupUsesExactJournaledRun(t *testing.T) {
	led := ledger{Account: "acct", Zone: "zone", Domain: "one.example.com", Project: "pct-live-test-one",
		Tunnel: cfTunnel{ID: "first", Name: "pct-live-test-one"}}
	s := settings{account: led.Account, zone: led.Zone, domain: led.Domain}
	if err := led.validate(s); err != nil {
		t.Fatal(err)
	}
	otherScope := s
	otherScope.domain = "two.example.com"
	if err := led.validate(otherScope); err == nil {
		t.Fatal("other run's ledger accepted")
	}

	target := led.Tunnel.ID + ".cfargotunnel.com"
	f := &fakeCleanupProvider{
		first:  led.Tunnel,
		second: cfTunnel{ID: "second", Name: "pct-live-test-two"},
		records: []cfRecord{
			{ID: "our-dns", Name: "grafana." + s.domain, Type: "CNAME", Content: target},
			{ID: "other-dns", Name: "files." + s.domain, Type: "CNAME", Content: "second.cfargotunnel.com"},
			{ID: "other-domain", Name: "grafana." + otherScope.domain, Type: "CNAME", Content: "second.cfargotunnel.com"},
		},
	}
	saves := 0
	if err := cleanupCloudflare(f, &led, func() error { saves++; return nil }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.deleted, []string{"our-dns", "first"}) || !led.Deleted || saves < 3 {
		t.Fatalf("unexpected cleanup: deleted %v, ledger %+v, saves %d", f.deleted, led, saves)
	}
	if len(f.records) != 2 {
		t.Fatalf("expected both nonmatching records to remain: %+v", f.records)
	}
}

func TestCleanupRefusesMismatchedTunnel(t *testing.T) {
	led := ledger{Account: "acct", Zone: "zone", Domain: "one.example.com", Project: "pct-live-test-one",
		Tunnel: cfTunnel{ID: "first", Name: "pct-live-test-one"}}
	f := &fakeCleanupProvider{first: cfTunnel{ID: "first", Name: "pct-live-test-other"}}
	if err := cleanupCloudflare(f, &led, func() error { return nil }); err == nil || len(f.deleted) != 0 {
		t.Fatalf("unexpected cleanup on mismatched tunnel: %v, deleted %v", err, f.deleted)
	}
}

func TestRequireLiveHosts(t *testing.T) {
	tests := []struct {
		hosts []dashboardHost
		pass  bool
	}{
		{nil, false},
		{[]dashboardHost{{"grafana", "live"}}, false},
		{[]dashboardHost{{"grafana", "live"}, {"files", "pending"}}, false},
		{[]dashboardHost{{"grafana", "live"}, {"files", "live"}}, true},
	}
	for _, tt := range tests {
		if got := requireLiveHosts(tt.hosts, "grafana", "files"); (got == nil) != tt.pass {
			t.Errorf("hosts %v: requireLiveHosts = %v; want success = %v", tt.hosts, got, tt.pass)
		}
	}
}

type fakeCleanupProvider struct {
	first, second cfTunnel
	records       []cfRecord
	deleted       []string
}

func (f *fakeCleanupProvider) recordsUnder() ([]cfRecord, error) { return slices.Clone(f.records), nil }

func (f *fakeCleanupProvider) do(method, path string, _ any, out any) error {
	for _, t := range []*cfTunnel{&f.first, &f.second} {
		if t.ID == "" || path != "/accounts/acct/cfd_tunnel/"+t.ID {
			continue
		}
		switch method {
		case http.MethodGet:
			*out.(*cfTunnel) = *t
			return nil
		case http.MethodDelete:
			f.deleted = append(f.deleted, t.ID)
			t.DeletedAt = "confirmed"
			return nil
		}
	}
	for i, r := range f.records {
		if path != "/zones/zone/dns_records/"+r.ID {
			continue
		}
		switch method {
		case http.MethodGet:
			*out.(*cfRecord) = r
			return nil
		case http.MethodDelete:
			f.deleted = append(f.deleted, r.ID)
			f.records = slices.Delete(f.records, i, i+1)
			return nil
		}
	}
	return fmt.Errorf("unexpected request: %s %s", method, path)
}
