// Command fakes runs stand-in Cloudflare and Traefik APIs for local
// development and the end-to-end tests. It is not part of the image.
package main

import (
	"errors"
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/fakes"
)

func main() {
	cfAddr := flag.String("cloudflare", "127.0.0.1:18081", "address for the fake Cloudflare API")
	trAddr := flag.String("traefik", "127.0.0.1:18082", "address for the fake Traefik API")
	token := flag.String("token", "fake-token", "API token the fake Cloudflare accepts")
	account := flag.String("account", "acct0000000000000000000000000001", "account ID")
	tunnel := flag.String("tunnel", "6ff42ae2-765d-4adf-8112-31c55c1551ef", "tunnel ID")
	demo := flag.Bool("demo", true, "seed demo routers and DNS records")
	flag.Parse()

	cf := fakes.NewCloudflare(*token, *account, *tunnel, "zone-example-com", "zone-example-org")
	tr := fakes.NewTraefik()
	if *demo {
		tr = fakes.NewTraefik(fakes.DemoRouters()...)
		proxied := true
		cf.AddRecord("zone-example-com", cloudflare.DNSRecord{Type: "A", Name: "vault.example.com", Content: "203.0.113.10", Proxied: &proxied})
		cf.AddRecord("zone-example-com", cloudflare.DNSRecord{Type: "CNAME", Name: "old.example.com", Content: *tunnel + ".cfargotunnel.com", Proxied: &proxied})
	}
	serve := func(addr string, h http.Handler) {
		srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}
		log.Printf("listening on %s", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}
	// The real production binary has no GraphQL URL override; tests inject
	// this endpoint explicitly, never via a dashboard configuration.
	analytics := &fakes.GraphQL{Zones: map[string][]fakes.GraphRequest{
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": {}, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb": {},
	}}
	mux := http.NewServeMux()
	mux.Handle("/client/v4/graphql", analytics)
	mux.Handle("/", cf)
	go serve(*cfAddr, mux)
	serve(*trAddr, tr)
}
