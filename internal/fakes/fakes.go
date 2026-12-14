// Package fakes provides small stand-ins for the Cloudflare and Traefik
// APIs. Tests and the end-to-end suite run the real binary against them,
// so no Cloudflare account is needed. They are never built into the image.
package fakes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

// Cloudflare is an in-memory Cloudflare API for one account and tunnel.
type Cloudflare struct {
	Token     string
	AccountID string
	TunnelID  string

	mu       sync.Mutex
	config   map[string]json.RawMessage
	records  map[string][]cloudflare.DNSRecord
	zones    map[string]bool
	nextID   int
	fail     map[string]int // "METHOD path-prefix" -> status
	requests []string
	healthy  bool
}

// NewCloudflare returns a fake with the given zones.
func NewCloudflare(token, account, tunnel string, zones ...string) *Cloudflare {
	c := &Cloudflare{Token: token, AccountID: account, TunnelID: tunnel}
	c.reset(zones)
	return c
}

func (c *Cloudflare) reset(zones []string) {
	c.config = map[string]json.RawMessage{
		"ingress":      json.RawMessage(`[{"service":"http_status:404"}]`),
		"warp-routing": json.RawMessage(`{"enabled":false}`),
	}
	c.records = map[string][]cloudflare.DNSRecord{}
	c.zones = map[string]bool{}
	for _, z := range zones {
		c.zones[z] = true
	}
	c.fail = map[string]int{}
	c.requests = nil
	c.healthy = true
}

// AddRecord seeds a DNS record and returns its ID.
func (c *Cloudflare) AddRecord(zone string, r cloudflare.DNSRecord) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	r.ID = fmt.Sprintf("%032x", c.nextID)
	c.records[zone] = append(c.records[zone], r)
	return r.ID
}

// Records returns a zone's records.
func (c *Cloudflare) Records(zone string) []cloudflare.DNSRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.records[zone])
}

// Ingress returns the current ingress rules.
func (c *Cloudflare) Ingress() []cloudflare.IngressRule {
	c.mu.Lock()
	defer c.mu.Unlock()
	var rules []cloudflare.IngressRule
	_ = json.Unmarshal(c.config["ingress"], &rules)
	return rules
}

// SetIngress replaces the ingress rules, as an edit in Cloudflare would.
func (c *Cloudflare) SetIngress(rules []cloudflare.IngressRule) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, _ := json.Marshal(rules)
	c.config["ingress"] = b
}

// Config returns the raw tunnel configuration.
func (c *Cloudflare) Config() map[string]json.RawMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]json.RawMessage{}
	for k, v := range c.config {
		out[k] = v
	}
	return out
}

// Fail makes requests whose "METHOD /path" starts with prefix return status.
// A status of 0 removes the failure.
func (c *Cloudflare) Fail(prefix string, status int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if status == 0 {
		delete(c.fail, prefix)
		return
	}
	c.fail[prefix] = status
}

// Requests returns "METHOD path" for each write so far.
func (c *Cloudflare) Requests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

type cfResponse struct {
	Success    bool          `json:"success"`
	Errors     []cfMessage   `json:"errors"`
	Messages   []cfMessage   `json:"messages"`
	Result     any           `json:"result"`
	ResultInfo *cfResultInfo `json:"result_info,omitempty"`
}

type cfMessage struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type cfResultInfo struct {
	Page       int `json:"page"`
	PerPage    int `json:"per_page"`
	TotalPages int `json:"total_pages"`
	Count      int `json:"count"`
	TotalCount int `json:"total_count"`
}

func cfWrite(w http.ResponseWriter, status int, result any, info *cfResultInfo) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	resp := cfResponse{Success: status < 300, Errors: []cfMessage{}, Messages: []cfMessage{}, Result: result, ResultInfo: info}
	if status >= 300 {
		resp.Errors = []cfMessage{{Code: 10000 + status, Message: http.StatusText(status)}}
		resp.Result = nil
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// ServeHTTP implements the subset of the v4 API the service uses, plus a
// control API under /_fake/.
func (c *Cloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/_fake/") {
		c.control(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+c.Token {
		cfWrite(w, http.StatusUnauthorized, nil, nil)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	if r.Method != http.MethodGet {
		c.requests = append(c.requests, key)
	}
	for prefix, status := range c.fail {
		if strings.HasPrefix(key, prefix) {
			cfWrite(w, status, nil, nil)
			return
		}
	}
	tunnel := "/accounts/" + c.AccountID + "/cfd_tunnel/" + c.TunnelID
	switch {
	case r.URL.Path == tunnel && r.Method == http.MethodGet:
		status, conns := "healthy", []map[string]any{
			{"colo_name": "fra08", "opened_at": "2026-12-01T09:00:00Z", "origin_ip": "198.51.100.7", "client_version": "2026.11.0", "is_pending_reconnect": false},
			{"colo_name": "ams01", "opened_at": "2026-12-01T09:00:01Z", "origin_ip": "198.51.100.7", "client_version": "2026.11.0", "is_pending_reconnect": false},
		}
		if !c.healthy {
			status, conns = "down", []map[string]any{}
		}
		cfWrite(w, 200, map[string]any{"id": c.TunnelID, "name": "home-tunnel", "status": status, "config_src": "cloudflare", "connections": conns}, nil)
	case r.URL.Path == tunnel+"/configurations" && r.Method == http.MethodGet:
		cfWrite(w, 200, map[string]any{"tunnel_id": c.TunnelID, "version": 1, "config": c.config}, nil)
	case r.URL.Path == tunnel+"/configurations" && r.Method == http.MethodPut:
		var body struct {
			Config map[string]json.RawMessage `json:"config"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Config == nil {
			cfWrite(w, 400, nil, nil)
			return
		}
		c.config = body.Config
		cfWrite(w, 200, map[string]any{"tunnel_id": c.TunnelID, "config": c.config}, nil)
	case strings.HasPrefix(r.URL.Path, "/zones/"):
		c.dns(w, r)
	default:
		cfWrite(w, 404, nil, nil)
	}
}

func (c *Cloudflare) dns(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/zones/"), "/")
	if len(parts) < 2 || parts[1] != "dns_records" || !c.zones[parts[0]] {
		cfWrite(w, 404, nil, nil)
		return
	}
	zone := parts[0]
	if len(parts) == 2 {
		switch r.Method {
		case http.MethodGet:
			perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			perPage, page = max(1, min(perPage, 100)), max(1, page)
			all := c.records[zone]
			pages := max(1, (len(all)+perPage-1)/perPage)
			start, end := min((page-1)*perPage, len(all)), min(page*perPage, len(all))
			batch := append([]cloudflare.DNSRecord{}, all[start:end]...)
			cfWrite(w, 200, batch, &cfResultInfo{Page: page, PerPage: perPage, TotalPages: pages, Count: len(batch), TotalCount: len(all)})
		case http.MethodPost:
			var rec cloudflare.DNSRecord
			if json.NewDecoder(r.Body).Decode(&rec) != nil || rec.Name == "" || rec.Type == "" {
				cfWrite(w, 400, nil, nil)
				return
			}
			for _, x := range c.records[zone] {
				if strings.EqualFold(x.Name, rec.Name) && (x.Type == "CNAME" || rec.Type == "CNAME") {
					cfWrite(w, 400, nil, nil) // a CNAME cannot share its name
					return
				}
			}
			c.nextID++
			rec.ID = fmt.Sprintf("%032x", c.nextID)
			c.records[zone] = append(c.records[zone], rec)
			cfWrite(w, 200, rec, nil)
		default:
			cfWrite(w, 405, nil, nil)
		}
		return
	}
	id := parts[2]
	i := slices.IndexFunc(c.records[zone], func(x cloudflare.DNSRecord) bool { return x.ID == id })
	if i < 0 {
		cfWrite(w, 404, nil, nil)
		return
	}
	switch r.Method {
	case http.MethodPut:
		var rec cloudflare.DNSRecord
		if json.NewDecoder(r.Body).Decode(&rec) != nil {
			cfWrite(w, 400, nil, nil)
			return
		}
		rec.ID = id
		c.records[zone][i] = rec
		cfWrite(w, 200, rec, nil)
	case http.MethodDelete:
		c.records[zone] = slices.Delete(c.records[zone], i, i+1)
		cfWrite(w, 200, map[string]string{"id": id}, nil)
	default:
		cfWrite(w, 405, nil, nil)
	}
}

// control lets the e2e suite inspect and change the fake.
func (c *Cloudflare) control(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /_fake/state":
		c.mu.Lock()
		state := map[string]any{"config": c.config, "records": c.records, "requests": c.requests, "healthy": c.healthy}
		c.mu.Unlock()
		writeJSON(w, state)
	case "POST /_fake/reset":
		c.mu.Lock()
		zones := make([]string, 0, len(c.zones))
		for z := range c.zones {
			zones = append(zones, z)
		}
		c.reset(zones)
		c.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "POST /_fake/records":
		var body struct {
			Zone   string               `json:"zone"`
			Record cloudflare.DNSRecord `json:"record"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "bad body", 400)
			return
		}
		writeJSON(w, map[string]string{"id": c.AddRecord(body.Zone, body.Record)})
	case "POST /_fake/fail":
		var body struct {
			Prefix string `json:"prefix"`
			Status int    `json:"status"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "bad body", 400)
			return
		}
		c.Fail(body.Prefix, body.Status)
		w.WriteHeader(http.StatusNoContent)
	case "POST /_fake/health":
		var body struct {
			Healthy bool `json:"healthy"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.mu.Lock()
		c.healthy = body.Healthy
		c.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

// Traefik is an in-memory Traefik API that serves routers in pages.
type Traefik struct {
	mu      sync.Mutex
	initial []traefik.Router
	routers []traefik.Router
	status  int
	delay   time.Duration
}

// NewTraefik returns a fake that serves routers.
func NewTraefik(routers ...traefik.Router) *Traefik {
	return &Traefik{initial: slices.Clone(routers), routers: routers}
}

// SetRouters replaces the routers.
func (t *Traefik) SetRouters(routers []traefik.Router) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.routers = slices.Clone(routers)
}

// SetStatus makes the router list fail with status; 0 restores it.
func (t *Traefik) SetStatus(status int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.status = status
}

func (t *Traefik) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /api/http/routers":
		t.mu.Lock()
		routers, status := slices.Clone(t.routers), t.status
		t.mu.Unlock()
		if status != 0 {
			http.Error(w, http.StatusText(status), status)
			return
		}
		perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		perPage, page = max(1, min(perPage, 100)), max(1, page)
		start, end := min((page-1)*perPage, len(routers)), min(page*perPage, len(routers))
		next := 1
		if end < len(routers) {
			next = page + 1
		}
		w.Header().Set("X-Next-Page", strconv.Itoa(next))
		writeJSON(w, append([]traefik.Router{}, routers[start:end]...))
	case "POST /_fake/routers":
		var routers []traefik.Router
		if json.NewDecoder(r.Body).Decode(&routers) != nil {
			http.Error(w, "bad body", 400)
			return
		}
		t.SetRouters(routers)
		w.WriteHeader(http.StatusNoContent)
	case "POST /_fake/status":
		var body struct {
			Status int `json:"status"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		t.SetStatus(body.Status)
		w.WriteHeader(http.StatusNoContent)
	case "POST /_fake/reset":
		t.mu.Lock()
		t.routers, t.status = slices.Clone(t.initial), 0
		t.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "GET /_fake/routers":
		t.mu.Lock()
		defer t.mu.Unlock()
		writeJSON(w, t.routers)
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// DemoRouters is a realistic Pangolin set of routers for demos and screenshots.
func DemoRouters() []traefik.Router {
	mk := func(name, rule string, mw ...string) traefik.Router {
		return traefik.Router{Name: name + "@http", Provider: "http", Service: name + "-service@http", Rule: rule,
			Status: "enabled", EntryPoints: []string{"websecure"}, Middlewares: mw}
	}
	return []traefik.Router{
		mk("api-router", "Host(`pangolin.example.com`) && PathPrefix(`/api/v1`)"),
		mk("next-router", "Host(`pangolin.example.com`) && !PathPrefix(`/api/v1`)"),
		mk("1-grafana-router", "Host(`grafana.example.com`)", "badger@http"),
		mk("2-jellyfin-router", "Host(`media.example.com`)"),
		mk("3-nextcloud-router", "Host(`cloud.example.com`)", "badger@http"),
		mk("4-homeassistant-router", "Host(`home.example.com`)", "badger@http"),
		mk("5-vaultwarden-router", "Host(`vault.example.com`)"),
		mk("6-gitea-router", "Host(`git.example.org`)", "badger@http"),
		mk("7-internal-router", "Host(`internal.example.com`)"),
		{Name: "8-paperless-router@http", Provider: "http", Rule: "Host(`docs.example.com`)", Status: "disabled", EntryPoints: []string{"websecure"}},
		{Name: "1-grafana-router-redirect@http", Provider: "http", Rule: "Host(`grafana.example.com`)", Status: "enabled",
			EntryPoints: []string{"web"}, Middlewares: []string{"redirect-to-https@file"}},
	}
}
