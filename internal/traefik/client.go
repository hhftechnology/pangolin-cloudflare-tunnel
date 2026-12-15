// Package traefik reads HTTP routers from the Traefik API.
package traefik

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Router is the part of a Traefik HTTP router this service uses.
type Router struct {
	Name        string     `json:"name"`
	Provider    string     `json:"provider,omitempty"`
	Service     string     `json:"service,omitempty"`
	Rule        string     `json:"rule"`
	Status      string     `json:"status"`
	EntryPoints []string   `json:"entryPoints"`
	Middlewares []string   `json:"middlewares,omitempty"`
	Priority    int        `json:"priority,omitempty"`
	TLS         *RouterTLS `json:"tls,omitempty"`
}

// RouterTLS is the TLS section of a router.
type RouterTLS struct {
	CertResolver string        `json:"certResolver,omitempty"`
	Options      string        `json:"options,omitempty"`
	Domains      []DomainEntry `json:"domains,omitempty"`
}

// DomainEntry is a TLS domain request. Older releases decoded it as a string,
// so a plain string is accepted too.
type DomainEntry struct {
	Main string   `json:"main"`
	SANs []string `json:"sans,omitempty"`
}

// UnmarshalJSON accepts an object or a string.
func (d *DomainEntry) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		d.Main = s
		return nil
	}
	type plain DomainEntry
	return json.Unmarshal(b, (*plain)(d))
}

// Enabled reports whether Traefik serves the router.
func (r Router) Enabled() bool { return r.Status == "enabled" }

// HasTLS matches the rule used by earlier releases: a certificate resolver
// together with TLS options or explicit domains.
func (r Router) HasTLS() bool {
	return r.TLS != nil && r.TLS.CertResolver != "" && (r.TLS.Options != "" || len(r.TLS.Domains) > 0)
}

// OnEntrypoint reports whether the router listens on any allowed entrypoint.
// An empty allow list accepts every router.
func (r Router) OnEntrypoint(allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, ep := range r.EntryPoints {
		if slices.Contains(allowed, ep) {
			return true
		}
	}
	return false
}

// Client reads routers from the Traefik API.
type Client struct {
	base    string
	http    *http.Client
	perPage int
	sleep   func(context.Context, time.Duration) error
}

// NewClient returns a client for the Traefik API at base, for example
// http://traefik:8080.
func NewClient(base string) *Client {
	return &Client{
		base:    base,
		perPage: 1000,
		sleep:   sleepCtx,
		http: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

const maxPages = 1000

// Routers returns every HTTP router, following Traefik's pagination.
//
// Any failure returns an error and no routers, so the caller never mistakes an
// unreachable or broken API for an empty configuration. Pages are not a
// snapshot: a router added or removed while they are read shifts the rest,
// and one router can fall between two pages. So a list that needed more than
// one page is read again, and used only once two reads in a row agree.
func (c *Client) Routers(ctx context.Context) ([]Router, error) {
	prev, pages, err := c.readAll(ctx)
	if err != nil || pages == 1 {
		return prev, err
	}
	for range maxRereads {
		cur, _, err := c.readAll(ctx)
		if err != nil {
			return nil, err
		}
		if sameNames(prev, cur) {
			return cur, nil
		}
		prev = cur
	}
	return nil, errors.New("traefik's router list kept changing while it was read; it is read again on the next poll")
}

const maxRereads = 3

func (c *Client) readAll(ctx context.Context) ([]Router, int, error) {
	var all []Router
	for page := 1; page <= maxPages; page++ {
		batch, next, err := c.page(ctx, page)
		if err != nil {
			return nil, 0, err
		}
		all = append(all, batch...)
		if next <= page {
			return all, page, nil
		}
	}
	return nil, 0, errors.New("traefik API returned too many pages")
}

func sameNames(a, b []Router) bool {
	if len(a) != len(b) {
		return false
	}
	names := make(map[string]int, len(a))
	for _, r := range a {
		names[r.Name]++
	}
	for _, r := range b {
		if names[r.Name] == 0 {
			return false
		}
		names[r.Name]--
	}
	return true
}

func (c *Client) page(ctx context.Context, page int) ([]Router, int, error) {
	url := fmt.Sprintf("%s/api/http/routers?page=%d&per_page=%d", c.base, page, c.perPage)
	var next string
	body, err := getPage(ctx, c, url, &next)
	if err != nil {
		return nil, 0, err
	}
	var routers []Router
	if err := json.Unmarshal(body, &routers); err != nil || routers == nil {
		return nil, 0, errors.New("traefik API returned an invalid router list")
	}
	for _, r := range routers {
		if strings.TrimSpace(r.Name) == "" {
			return nil, 0, fmt.Errorf("traefik API returned an invalid router list: %w", errNoName)
		}
		switch r.Status {
		case "disabled", "warning":
			// Traefik can report a router that could not be served.
		case "enabled":
			if strings.TrimSpace(r.Rule) == "" || len(r.EntryPoints) == 0 ||
				slices.ContainsFunc(r.EntryPoints, func(ep string) bool { return strings.TrimSpace(ep) == "" }) {
				return nil, 0, errors.New("traefik API returned an incomplete enabled router")
			}
		default:
			return nil, 0, errors.New("traefik API returned a router with invalid status")
		}
	}
	n := 1
	if next != "" {
		v, err := strconv.Atoi(next)
		if err != nil || v < 1 {
			return nil, 0, errors.New("traefik API returned an invalid page header")
		}
		n = v
	}
	return routers, n, nil
}

// getPage reads one page and its X-Next-Page header.
func getPage(ctx context.Context, c *Client, url string, next *string) ([]byte, error) {
	client := *c.http
	inner := client.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := inner.RoundTrip(r)
		if err == nil {
			*next = resp.Header.Get("X-Next-Page")
		}
		return resp, err
	})
	return get(ctx, &client, "traefik", url, nil, c.sleep)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
