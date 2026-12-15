package fakes

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
)

func TestCloudflareControlStateConcurrentDNSWrites(t *testing.T) {
	const zone = "zone"
	cf := NewCloudflare("fake-token", "fake-account", "fake-tunnel", zone)
	const base = "/zones/" + zone + "/dns_records"
	send := func(method, path string, rec cloudflare.DNSRecord) *httptest.ResponseRecorder {
		body, err := json.Marshal(rec)
		if err != nil {
			t.Error(err)
			return nil
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+cf.Token)
		w := httptest.NewRecorder()
		cf.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("%s %s: HTTP %d", method, path, w.Code)
			return nil
		}
		return w
	}

	var group sync.WaitGroup
	start := make(chan struct{})
	group.Go(func() {
		<-start
		for range 150 {
			rec := cloudflare.DNSRecord{Type: "A", Name: "snapshot.example.test", Content: "192.0.2.1"}
			w := send(http.MethodPost, base, rec)
			if w == nil {
				return
			}
			var created struct{ Result cloudflare.DNSRecord }
			if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.Result.ID == "" {
				t.Errorf("missing record ID: %v", err)
				return
			}
			path := base + "/" + created.Result.ID
			rec.Content = "192.0.2.2"
			if send(http.MethodPut, path, rec) == nil || send(http.MethodDelete, path, rec) == nil {
				return
			}
		}
	})

	for range 3 {
		group.Go(func() {
			<-start
			for range 150 {
				w := send(http.MethodGet, "/_fake/state", cloudflare.DNSRecord{})
				if w == nil {
					return
				}
				var state struct {
					Records  map[string][]cloudflare.DNSRecord
					Requests []string
					Config   map[string]json.RawMessage
				}
				if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
					t.Error(err)
					return
				}
				if state.Config["ingress"] == nil || len(state.Records[zone]) > 1 {
					t.Error("invalid snapshot")
					return
				}
				// The record and its write journal must describe the same instant.
				writes := len(state.Requests)
				records := state.Records[zone]
				if writes%3 == 0 && len(records) != 0 || writes%3 != 0 && len(records) != 1 {
					t.Error("record state and write journal were not captured together")
					return
				}
				if writes%3 != 0 {
					want := "192.0.2.1"
					if writes%3 == 2 {
						want = "192.0.2.2"
					}
					if records[0].Content != want || records[0].ID == "" {
						t.Errorf("incomplete record in snapshot: %+v", records[0])
						return
					}
				}
			}
		})
	}
	close(start)
	group.Wait()
}
