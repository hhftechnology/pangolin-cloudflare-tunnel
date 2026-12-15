package fakes_test

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

// A complete read must precede any write. Check both inputs through their
// production clients with an already published route and DNS record.
func TestIncompleteReadLeavesPublishedConfigurationUntouched(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider bool
		doc      string
	}{
		{"cloudflare missing configuration", true, `{}`},
		{"cloudflare missing config field", true, fmt.Sprintf(`{"tunnel_id":%q,"version":1}`, tunnel)},
		{"cloudflare null configured revision", true, fmt.Sprintf(`{"tunnel_id":%q,"version":1,"config":null}`, tunnel)},
		{"cloudflare wrong tunnel", true, `{"tunnel_id":"other","version":1,"config":{}}`},
		{"cloudflare missing version", true, fmt.Sprintf(`{"tunnel_id":%q,"config":{}}`, tunnel)},
		{"cloudflare null ingress", true, fmt.Sprintf(`{"tunnel_id":%q,"version":1,"config":{"ingress":null}}`, tunnel)},
		{"cloudflare incomplete ingress rule", true, fmt.Sprintf(`{"tunnel_id":%q,"version":1,"config":{"ingress":[{}]}}`, tunnel)},
		{"traefik missing status", false, `[{"name":"photos@file"}]`},
		{"traefik unknown status", false, `[{"name":"photos@file","status":"starting"}]`},
		{"traefik missing entrypoints", false, `[{"name":"photos@file","status":"enabled","rule":"Host(\"photos.example.com\")"}]`},
		{"traefik missing rule", false, `[{"name":"photos@file","status":"enabled","entryPoints":["websecure"]}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var invalid atomic.Bool
			e, cf, tr := setupWithResponses(t, false, func(w http.ResponseWriter, r *http.Request) bool {
				if tc.provider && invalid.Load() && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/configurations") {
					_, _ = fmt.Fprintf(w, `{"success":true,"result":%s}`, tc.doc)
					return true
				}
				return false
			}, func(w http.ResponseWriter, r *http.Request) bool {
				if !tc.provider && invalid.Load() && r.URL.Path == "/api/http/routers" {
					_, _ = fmt.Fprint(w, tc.doc)
					return true
				}
				return false
			})
			tr.SetRouters([]traefik.Router{{Name: "photos@file", Rule: "Host(`photos.example.com`)", Status: "enabled", EntryPoints: []string{"websecure"}}})
			if _, err := e.SyncNow(ctx, reconcile.TriggerManual); err != nil {
				t.Fatal(err)
			}
			before := len(cf.Requests())
			ingress := cf.Ingress()
			dns := cf.Records("zone-com")
			if len(ingress) != 2 || len(dns) != 1 || dns[0].Name != "photos.example.com" {
				t.Fatalf("test did not start with a published route: %v %+v", ingress, dns)
			}
			invalid.Store(true)
			if _, err := e.SyncNow(ctx, reconcile.TriggerManual); err == nil {
				t.Fatal("incomplete response accepted")
			}
			if got := cf.Requests()[before:]; len(got) != 0 {
				t.Fatalf("unexpected writes: %v", got)
			}
			if !cloudflare.SameIngress(cf.Ingress(), ingress) || !reflect.DeepEqual(cf.Records("zone-com"), dns) {
				t.Fatal("published route or DNS changed")
			}
		})
	}
}
