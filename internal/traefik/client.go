// Package traefik reads HTTP routers from the Traefik API.
package traefik

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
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
}

// NewClient returns a client for the Traefik API at base, for example
// http://traefik:8080.
func NewClient(base string) *Client {
	return &Client{
		base:    base,
		perPage: 100,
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
// unreachable or broken API for an empty configuration.
func (c *Client) Routers(ctx context.Context) ([]Router, error) {
	var all []Router
	for page := 1; page <= maxPages; page++ {
		batch, next, err := c.page(ctx, page)
		if err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if next <= page {
			return all, nil
		}
	}
	return nil, errors.New("traefik API returned too many pages")
}

func (c *Client) page(ctx context.Context, page int) ([]Router, int, error) {
	url := fmt.Sprintf("%s/api/http/routers?page=%d&per_page=%d", c.base, page, c.perPage)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("traefik request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, errors.New("traefik API is unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, 0, fmt.Errorf("traefik API returned HTTP %d", resp.StatusCode)
	}
	const maxBody = 32 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, 0, errors.New("traefik API response was interrupted")
	}
	if len(body) > maxBody {
		return nil, 0, errors.New("traefik API response is too large")
	}
	var routers []Router
	if err := json.Unmarshal(body, &routers); err != nil || routers == nil {
		return nil, 0, errors.New("traefik API returned an invalid router list")
	}
	next := 1
	if h := resp.Header.Get("X-Next-Page"); h != "" {
		n, err := strconv.Atoi(h)
		if err != nil || n < 1 {
			return nil, 0, errors.New("traefik API returned an invalid page header")
		}
		next = n
	}
	return routers, next, nil
}
