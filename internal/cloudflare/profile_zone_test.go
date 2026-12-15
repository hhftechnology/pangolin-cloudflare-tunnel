package cloudflare

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
)

func TestZoneBindingsChecksAccountAndDomain(t *testing.T) {
	zone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/zones/zone1" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"success":true,"result":{"id":"zone1","name":"example.com","account":{"id":"acct1"}}}`)); err != nil {
			t.Error(err)
		}
	}))
	defer zone.Close()
	for _, tc := range []struct {
		account, domain string
		ok              bool
	}{
		{"acct1", "example.com", true}, {"acct1", "apps.example.com", true},
		{"acct2", "apps.example.com", false}, {"acct1", "notexample.com", false},
	} {
		c := New(zone.URL, "test-only", tc.account, "test-tunnel")
		err := c.VerifyZoneBindings(t.Context(), []config.Zone{{ID: "zone1", Domain: tc.domain}})
		if (err == nil) != tc.ok {
			t.Fatalf("%s / %s: %v", tc.account, tc.domain, err)
		}
	}
}
