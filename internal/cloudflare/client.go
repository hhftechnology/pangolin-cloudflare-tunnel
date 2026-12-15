// Package cloudflare is a small client for the parts of the Cloudflare v4 API
// this service needs: a remotely managed tunnel's configuration and status,
// and DNS records.
//
// Errors never include the API token, request bodies or provider messages, so
// they are safe to log and to show in the dashboard.
package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Client talks to the Cloudflare API for one account and tunnel.
type Client struct {
	base, token, account, tunnel string
	http                         *http.Client
	maxRetries                   int
	sleep                        func(context.Context, time.Duration) error
}

// New returns a client. base is normally https://api.cloudflare.com/client/v4.
func New(base, token, accountID, tunnelID string) *Client {
	return &Client{
		base: base, token: token, account: accountID, tunnel: tunnelID,
		maxRetries: 3,
		sleep:      sleepCtx,
		http: &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// ErrInvalidResponse reports a response that did not match the API contract.
var ErrInvalidResponse = errors.New("cloudflare returned an invalid or incomplete response")

// APIError is a non-successful API response.
type APIError struct {
	Status int
	Code   int
}

func (e *APIError) Error() string {
	hint := map[int]string{
		400: "check the request settings",
		401: "check that the API token is valid",
		403: "check the token permissions and account",
		404: "check the account, tunnel and zone IDs",
		409: "the record already exists",
		429: "rate limited, it will retry later",
	}[e.Status]
	if hint == "" {
		hint = "check Cloudflare status"
	}
	if e.Code > 0 {
		return fmt.Sprintf("cloudflare API returned HTTP %d (code %d), %s", e.Status, e.Code, hint)
	}
	return fmt.Sprintf("cloudflare API returned HTTP %d, %s", e.Status, hint)
}

type envelope struct {
	Success bool            `json:"success"`
	Result  json.RawMessage `json:"result"`
	Info    *pageInfo       `json:"result_info"`
	Errors  []struct {
		Code int `json:"code"`
	} `json:"errors"`
}

type pageInfo struct {
	Page       int `json:"page"`
	PerPage    int `json:"per_page"`
	TotalPages int `json:"total_pages"`
	Count      int `json:"count"`
	TotalCount int `json:"total_count"`
}

func retryable(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusInternalServerError:
		return true
	}
	return false
}

func retryAfter(h http.Header, attempt int) time.Duration {
	delay := 500 * time.Millisecond << attempt
	if v := h.Get("Retry-After"); v != "" {
		if s, err := strconv.Atoi(v); err == nil && s >= 0 {
			delay = time.Duration(s) * time.Second
		} else if t, err := http.ParseTime(v); err == nil {
			delay = max(0, time.Until(t))
		}
	}
	return min(delay, 30*time.Second)
}

// do sends one API request with retries. Reads retry on 429 and 5xx. Writes
// retry only on 429, which Cloudflare sends before doing any work.
func (c *Client) do(ctx context.Context, method, path string, body, result any) (*pageInfo, error) {
	if c.token == "" {
		return nil, errors.New("cloudflare API token is not set")
	}
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, errors.New("could not encode the cloudflare request")
		}
	}
	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
		if err != nil {
			return nil, errors.New("could not build the cloudflare request")
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if method == http.MethodGet && attempt < c.maxRetries {
				if err := c.sleep(ctx, retryAfter(nil, attempt)); err != nil {
					return nil, err
				}
				continue
			}
			return nil, errors.New("cloudflare API is unreachable")
		}
		if attempt < c.maxRetries && retryable(resp.StatusCode) &&
			(method == http.MethodGet || resp.StatusCode == http.StatusTooManyRequests) {
			delay := retryAfter(resp.Header, attempt)
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
			if err := c.sleep(ctx, delay); err != nil {
				return nil, err
			}
			continue
		}
		info, err := decode(resp, result)
		_ = resp.Body.Close()
		return info, err
	}
}

func decode(resp *http.Response, result any) (*pageInfo, error) {
	const maxBody = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return nil, ErrInvalidResponse
	}
	var env envelope
	jsonErr := json.Unmarshal(raw, &env)
	if resp.StatusCode < 200 || resp.StatusCode > 299 || (jsonErr == nil && !env.Success) {
		e := &APIError{Status: resp.StatusCode}
		if jsonErr == nil && len(env.Errors) > 0 {
			e.Code = env.Errors[0].Code
		}
		return nil, e
	}
	if jsonErr != nil {
		return nil, ErrInvalidResponse
	}
	if result != nil {
		if len(env.Result) == 0 || bytes.Equal(env.Result, []byte("null")) || json.Unmarshal(env.Result, result) != nil {
			return nil, ErrInvalidResponse
		}
	}
	return env.Info, nil
}

func (c *Client) tunnelPath() (string, error) {
	if !validID.MatchString(c.account) || !validID.MatchString(c.tunnel) {
		return "", errors.New("cloudflare account or tunnel ID is invalid")
	}
	return "/accounts/" + c.account + "/cfd_tunnel/" + c.tunnel, nil
}

func dnsPath(zoneID string) (string, error) {
	if !validID.MatchString(zoneID) {
		return "", errors.New("cloudflare zone ID is invalid")
	}
	return "/zones/" + zoneID + "/dns_records", nil
}

// Tunnel is the status of a Cloudflare Tunnel.
type Tunnel struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Status      string       `json:"status"`
	ConfigSrc   string       `json:"config_src,omitempty"`
	Connections []Connection `json:"connections"`
}

// Connection is one cloudflared connection to the Cloudflare edge.
type Connection struct {
	ColoName           string    `json:"colo_name"`
	OpenedAt           time.Time `json:"opened_at"`
	OriginIP           string    `json:"origin_ip,omitempty"`
	ClientVersion      string    `json:"client_version,omitempty"`
	IsPendingReconnect bool      `json:"is_pending_reconnect"`
}

// Tunnel returns the tunnel's name, health and connections.
func (c *Client) Tunnel(ctx context.Context) (Tunnel, error) {
	path, err := c.tunnelPath()
	if err != nil {
		return Tunnel{}, err
	}
	var t Tunnel
	if _, err := c.do(ctx, http.MethodGet, path, nil, &t); err != nil {
		return Tunnel{}, err
	}
	if t.ID == "" {
		return Tunnel{}, ErrInvalidResponse
	}
	return t, nil
}

// IngressRule is one rule in a tunnel's ingress list.
//
// A rule read from Cloudflare keeps every field it had, including ones this
// type does not name, such as originRequest.connectTimeout or access. Writing
// it back sends them unchanged, so a route made by hand keeps its settings.
type IngressRule struct {
	Hostname      string         `json:"hostname,omitempty"`
	Path          string         `json:"path,omitempty"`
	Service       string         `json:"service"`
	OriginRequest *OriginRequest `json:"originRequest,omitempty"`

	// extra holds the fields of a rule read from Cloudflare that the fields
	// above do not cover.
	extra map[string]json.RawMessage
}

// OriginRequest holds the per-rule origin settings this service manages.
type OriginRequest struct {
	HTTPHostHeader   string `json:"httpHostHeader,omitempty"`
	OriginServerName string `json:"originServerName,omitempty"`
	NoTLSVerify      *bool  `json:"noTLSVerify,omitempty"`
	HTTP2Origin      *bool  `json:"http2Origin,omitempty"`
	// MatchSNIToHost sends the visitor's hostname as SNI, for wildcard routes
	// where no single hostname fits.
	MatchSNIToHost bool            `json:"matchSNItoHost,omitempty"`
	Access         json.RawMessage `json:"access,omitempty"`

	extra map[string]json.RawMessage
}

// AccessOrigin is the exact Cloudflare Tunnel JWT constraint for a protected route.
type AccessOrigin struct {
	Required bool     `json:"required"`
	TeamName string   `json:"teamName"`
	AUDTag   []string `json:"audTag"`
}

// Same reports whether two origin settings are equal, unnamed fields included.
func (o OriginRequest) Same(p OriginRequest) bool {
	a, _ := json.Marshal(o)
	b, _ := json.Marshal(p)
	return bytes.Equal(a, b)
}

// IsZero reports whether o sets nothing.
func (o OriginRequest) IsZero() bool { return o.Same(OriginRequest{}) }

type ingressRuleFields IngressRule
type originRequestFields OriginRequest

// UnmarshalJSON keeps the fields the struct does not name.
func (r *IngressRule) UnmarshalJSON(b []byte) error {
	var f ingressRuleFields
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	extra, err := unknownFields(b, "hostname", "path", "service", "originRequest")
	if err != nil {
		return err
	}
	*r = IngressRule(f)
	r.extra = extra
	return nil
}

// MarshalJSON writes the named fields over the ones kept from Cloudflare.
func (r IngressRule) MarshalJSON() ([]byte, error) {
	return withExtra(ingressRuleFields(r), r.extra)
}

// UnmarshalJSON keeps the fields the struct does not name.
func (o *OriginRequest) UnmarshalJSON(b []byte) error {
	var f originRequestFields
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	// Keep explicit empty Host/SNI values and false matchSNIToHost when the
	// connector's global settings would otherwise supply a nonempty value.
	extra, err := unknownFields(b, "noTLSVerify", "http2Origin", "access")
	if err != nil {
		return err
	}
	if f.HTTPHostHeader != "" {
		delete(extra, "httpHostHeader")
	}
	if f.OriginServerName != "" {
		delete(extra, "originServerName")
	}
	if f.MatchSNIToHost {
		delete(extra, "matchSNItoHost")
	}
	*o = OriginRequest(f)
	o.extra = extra
	return nil
}

// MarshalJSON writes the named fields over the ones kept from Cloudflare.
func (o OriginRequest) MarshalJSON() ([]byte, error) {
	return withExtra(originRequestFields(o), o.extra)
}

func unknownFields(b []byte, known ...string) (map[string]json.RawMessage, error) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	for _, k := range known {
		delete(all, k)
	}
	if len(all) == 0 {
		return nil, nil
	}
	return all, nil
}

func withExtra(fields any, extra map[string]json.RawMessage) ([]byte, error) {
	b, err := json.Marshal(fields)
	if err != nil || len(extra) == 0 {
		return b, err
	}
	var named map[string]json.RawMessage
	if err := json.Unmarshal(b, &named); err != nil {
		return nil, err
	}
	out := make(map[string]json.RawMessage, len(extra)+len(named))
	for k, v := range extra {
		out[k] = v
	}
	for k, v := range named {
		out[k] = v
	}
	return json.Marshal(out)
}

// ErrIngressChanged reports that the tunnel's routes changed in Cloudflare
// after the sync read them. Nothing was written; the next sync plans again.
var ErrIngressChanged = errors.New("the tunnel's routes changed in Cloudflare during the sync, so nothing was written; the next sync tries again")

type configResult struct {
	TunnelID string          `json:"tunnel_id"`
	Version  *int64          `json:"version"`
	Config   json.RawMessage `json:"config"`
}

// Ingress returns the tunnel's current ingress rules.
func (c *Client) Ingress(ctx context.Context) ([]IngressRule, error) {
	_, rules, err := c.configuration(ctx)
	return rules, err
}

func (c *Client) configuration(ctx context.Context) (map[string]json.RawMessage, []IngressRule, error) {
	path, err := c.tunnelPath()
	if err != nil {
		return nil, nil, err
	}
	var res configResult
	if _, err := c.do(ctx, http.MethodGet, path+"/configurations", nil, &res); err != nil {
		return nil, nil, err
	}
	if !strings.EqualFold(res.TunnelID, c.tunnel) || res.Version == nil || *res.Version < 0 || len(res.Config) == 0 {
		return nil, nil, ErrInvalidResponse
	}
	// Cloudflare explicitly reports version 0 and a null config on a new
	// tunnel. A missing config, or null from an existing revision, is not an
	// authoritative empty configuration and must never unlock a write.
	if bytes.Equal(res.Config, []byte("null")) {
		if *res.Version != 0 {
			return nil, nil, ErrInvalidResponse
		}
		return map[string]json.RawMessage{}, nil, nil
	}
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(res.Config, &cfg); err != nil || cfg == nil {
		return nil, nil, ErrInvalidResponse
	}
	var rules []IngressRule
	if raw, ok := cfg["ingress"]; ok {
		if err := json.Unmarshal(raw, &rules); err != nil || rules == nil {
			return nil, nil, ErrInvalidResponse
		}
		for _, rule := range rules {
			if strings.TrimSpace(rule.Service) == "" {
				return nil, nil, ErrInvalidResponse
			}
		}
	}
	return cfg, rules, nil
}

// SetIngress replaces the ingress rules and keeps every other setting of the
// remote configuration, such as warp-routing and global origin settings.
// base is the ingress list the rules were planned from. When Cloudflare's
// list no longer matches it, because someone changed a route in the
// meantime, SetIngress writes nothing and returns ErrIngressChanged.
// Cloudflare offers no version check on this endpoint, so a change made
// between the read and the write is still overwritten; the engine reads
// the routes back afterwards and reports a sync whose write did not stick.
func (c *Client) SetIngress(ctx context.Context, base, rules []IngressRule) error {
	if len(rules) == 0 || rules[len(rules)-1].Hostname != "" || rules[len(rules)-1].Path != "" {
		return errors.New("ingress rules must end with a catch-all rule")
	}
	cfg, latest, err := c.configuration(ctx)
	if err != nil {
		return err
	}
	if !SameIngress(base, latest) {
		return ErrIngressChanged
	}
	raw, err := json.Marshal(rules)
	if err != nil {
		return errors.New("could not encode ingress rules")
	}
	cfg["ingress"] = raw
	path, _ := c.tunnelPath()
	_, err = c.do(ctx, http.MethodPut, path+"/configurations", map[string]any{"config": cfg}, nil)
	return err
}

// SameIngress reports whether two ingress lists are equal, every field of
// every rule included.
func SameIngress(a, b []IngressRule) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	x, errA := CanonicalIngress(a)
	y, errB := CanonicalIngress(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

// DNSRecord is a DNS record in a zone.
type DNSRecord struct {
	ID       string          `json:"id,omitempty"`
	Type     string          `json:"type"`
	Name     string          `json:"name"`
	Content  string          `json:"content"`
	Proxied  *bool           `json:"proxied,omitempty"`
	TTL      int             `json:"ttl,omitempty"`
	Comment  string          `json:"comment,omitempty"`
	Tags     []string        `json:"tags,omitempty"`
	Settings json.RawMessage `json:"settings,omitempty"`
}

const (
	dnsPageSize = 100
	maxDNSPages = 500
)

// DNSRecords returns the complete zone snapshot or an error. Partial data
// would turn existing records into apparently unused names during planning.
func (c *Client) DNSRecords(ctx context.Context, zoneID string) ([]DNSRecord, error) {
	path, err := dnsPath(zoneID)
	if err != nil {
		return nil, err
	}
	var all []DNSRecord
	var first *pageInfo
	seen := make(map[string]bool)
	for page := 1; page <= maxDNSPages; page++ {
		var batch []DNSRecord
		q := url.Values{"page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(dnsPageSize)}}
		info, err := c.do(ctx, http.MethodGet, path+"?"+q.Encode(), nil, &batch)
		if err != nil {
			return nil, err
		}
		if page == 1 {
			first = info
		}
		if (info == nil) != (first == nil) || len(batch) > dnsPageSize {
			return nil, ErrInvalidResponse
		}
		last := len(batch) < dnsPageSize // bounded fallback for omitted metadata
		if info != nil {
			last, err = dnsPageEnd(page, len(all), len(batch), info, first)
			if err != nil {
				return nil, err
			}
		}
		for _, record := range batch {
			if !validID.MatchString(record.ID) || seen[record.ID] {
				return nil, ErrInvalidResponse
			}
			seen[record.ID] = true
		}
		all = append(all, batch...)
		if last {
			return all, nil
		}
	}
	return nil, errors.New("cloudflare returned too many pages of DNS records")
}

func dnsPageEnd(page, before, count int, info, first *pageInfo) (bool, error) {
	if info.Page != page || info.PerPage < 1 || info.PerPage > dnsPageSize ||
		info.Count != count || info.TotalCount < 0 || info.TotalCount > dnsPageSize*maxDNSPages ||
		info.PerPage != first.PerPage || info.TotalCount != first.TotalCount || info.TotalPages != first.TotalPages {
		return false, ErrInvalidResponse
	}
	pages := max(1, (info.TotalCount+info.PerPage-1)/info.PerPage)
	// Providers use either zero or one total page for an empty zone.
	emptyZone := info.TotalCount == 0 && info.TotalPages == 0
	if info.TotalPages != pages && !emptyZone {
		return false, ErrInvalidResponse
	}
	remaining := info.TotalCount - before
	if pages > maxDNSPages || page > pages || remaining < 0 || count != min(info.PerPage, remaining) {
		return false, ErrInvalidResponse
	}
	return page == pages && before+count == info.TotalCount, nil
}

// CreateDNS creates a record and returns it with its ID.
func (c *Client) CreateDNS(ctx context.Context, zoneID string, rec DNSRecord) (DNSRecord, error) {
	path, err := dnsPath(zoneID)
	if err != nil {
		return DNSRecord{}, err
	}
	rec.ID = ""
	var out DNSRecord
	_, err = c.do(ctx, http.MethodPost, path, rec, &out)
	return out, err
}

// UpdateDNS overwrites the record with the given ID.
func (c *Client) UpdateDNS(ctx context.Context, zoneID, id string, rec DNSRecord) error {
	path, err := dnsPath(zoneID)
	if err != nil {
		return err
	}
	if !validID.MatchString(id) {
		return errors.New("cloudflare record ID is invalid")
	}
	rec.ID = ""
	_, err = c.do(ctx, http.MethodPut, path+"/"+id, rec, nil)
	return err
}

// DeleteDNS removes the record with the given ID.
func (c *Client) DeleteDNS(ctx context.Context, zoneID, id string) error {
	path, err := dnsPath(zoneID)
	if err != nil {
		return err
	}
	if !validID.MatchString(id) {
		return errors.New("cloudflare record ID is invalid")
	}
	_, err = c.do(ctx, http.MethodDelete, path+"/"+id, nil, nil)
	return err
}
