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
)

// GraphRequest is one synthetic edge request; no client data is modeled.
type GraphRequest struct {
	Host   string
	When   time.Time
	Bytes  uint64
	Status int
	Cache  bool
}

// GraphQL is a loopback-only test fixture for the aggregate Analytics API.
// Set status per token or zone to exercise isolation and recovery.
type GraphQL struct {
	mu          sync.Mutex
	Zones       map[string][]GraphRequest
	TokenStatus map[string]int
	ZoneStatus  map[string]int
	OmitCache   bool
	requests    int
}

func (g *GraphQL) Requests() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requests
}

type graphFilter struct {
	From time.Time `json:"datetime_geq"`
	To   time.Time `json:"datetime_lt"`
	OR   []struct {
		Exact []string `json:"clientRequestHTTPHost_in"`
		Like  string   `json:"clientRequestHTTPHost_like"`
	} `json:"OR"`
	Min int    `json:"edgeResponseStatus_geq"`
	Max int    `json:"edgeResponseStatus_lt"`
	Hit string `json:"cacheStatus"`
}

type graphGroup struct {
	Count uint64             `json:"count"`
	Avg   map[string]float64 `json:"avg"`
	Sum   map[string]uint64  `json:"sum,omitempty"`
	Dims  struct {
		Host  string    `json:"host"`
		Start time.Time `json:"start"`
	} `json:"dimensions"`
}

func (g *GraphQL) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests++
	w.Header().Set("Content-Type", "application/json")
	reply := func(status int, body any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	fail := func(status int, message string) {
		if status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "300")
		}
		reply(status, map[string]any{"data": nil, "errors": []map[string]string{{"message": message}}})
	}
	token, authorized := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !authorized || token == "" {
		fail(http.StatusUnauthorized, "unauthorized")
		return
	}
	if status := g.TokenStatus[token]; status != 0 {
		fail(status, "analytics token error")
		return
	}
	if r.Method != http.MethodPost {
		fail(http.StatusMethodNotAllowed, "expected a GraphQL POST query")
		return
	}
	query := struct {
		Query     string                     `json:"query"`
		Variables map[string]json.RawMessage `json:"variables"`
	}{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&query); err != nil {
		fail(http.StatusBadRequest, "invalid query")
		return
	}
	readZone := func(key string) (string, bool) {
		var id string
		if json.Unmarshal(query.Variables[key], &id) != nil || id == "" {
			fail(http.StatusBadRequest, "invalid zone variable")
			return "", false
		}
		if status := g.ZoneStatus[id]; status != 0 {
			fail(status, "zones are not authorized")
			return "", false
		}
		if _, ok := g.Zones[id]; !ok {
			fail(http.StatusForbidden, "zones are not authorized")
			return "", false
		}
		return id, true
	}
	viewer := map[string]any{}
	switch {
	case strings.HasPrefix(query.Query, "query TrafficSettings"):
		id, ok := readZone("zone")
		if !ok {
			return
		}
		viewer["zones"] = []map[string]any{{"zoneTag": id, "settings": map[string]any{
			"httpRequestsAdaptiveGroups": map[string]any{"enabled": true, "maxDuration": 86400, "maxPageSize": 10000, "notOlderThan": 2678400},
		}}}
	case strings.HasPrefix(query.Query, "query TrafficSeries"):
		if g.OmitCache && strings.Contains(query.Query, "cache:httpRequests") {
			fail(http.StatusOK, "unknown field cacheStatus")
			return
		}
		bucket := time.Minute
		if strings.Contains(query.Query, "start:datetimeFifteenMinutes") {
			bucket = 15 * time.Minute
		} else if strings.Contains(query.Query, "start:datetimeHour") {
			bucket = time.Hour
		}
		for i := range 10 {
			suffix := strconv.Itoa(i)
			if query.Variables["zone"+suffix] == nil {
				break
			}
			id, ok := readZone("zone" + suffix)
			if !ok {
				return
			}
			var limit int
			if json.Unmarshal(query.Variables["limit"+suffix], &limit) != nil || limit < 1 || limit > 50000 {
				fail(http.StatusBadRequest, "invalid limit")
				return
			}
			result := map[string]any{"zoneTag": id}
			for _, node := range []struct{ name, filter string }{
				{"series", "filter"}, {"clientErrors", "filter4xx"}, {"serverErrors", "filter5xx"}, {"cache", "filterCache"},
			} {
				arg, exists := query.Variables[node.filter+suffix]
				if !exists && node.name == "cache" {
					continue
				}
				var filter graphFilter
				if json.Unmarshal(arg, &filter) != nil {
					fail(http.StatusBadRequest, "invalid filter")
					return
				}
				result[node.name] = fakeGroups(g.Zones[id], filter, bucket, limit, node.name == "series")
			}
			viewer[fmt.Sprintf("z%d", i)] = []map[string]any{result}
		}
	default:
		fail(http.StatusBadRequest, "unsupported graph query")
		return
	}
	reply(http.StatusOK, map[string]any{"data": map[string]any{"viewer": viewer}})
}

func fakeGroups(requests []GraphRequest, filter graphFilter, bucket time.Duration, limit int, size bool) []graphGroup {
	type key struct {
		host  string
		start time.Time
	}
	out := []graphGroup{}
	acc := map[key]*graphGroup{}
	for _, req := range requests {
		if req.When.Before(filter.From) || !req.When.Before(filter.To) ||
			(filter.Max != 0 && (req.Status < filter.Min || req.Status >= filter.Max)) ||
			(filter.Hit == "hit" && !req.Cache) {
			continue
		}
		match := false
		for _, alt := range filter.OR {
			match = match || slices.Contains(alt.Exact, req.Host) ||
				(strings.HasPrefix(alt.Like, "%.") && strings.HasSuffix(req.Host, alt.Like[1:]))
		}
		if !match {
			continue
		}
		k := key{req.Host, req.When.UTC().Truncate(bucket)}
		group := acc[k]
		if group == nil {
			group = &graphGroup{Avg: map[string]float64{"sampleInterval": 1}}
			group.Dims.Host, group.Dims.Start = k.host, k.start
			if size {
				group.Sum = map[string]uint64{"edgeResponseBytes": 0}
			}
			acc[k] = group
		}
		group.Count++
		if size {
			group.Sum["edgeResponseBytes"] += req.Bytes
		}
	}
	for _, entry := range acc {
		out = append(out, *entry)
	}
	slices.SortFunc(out, func(a, b graphGroup) int {
		if order := a.Dims.Start.Compare(b.Dims.Start); order != 0 {
			return order
		}
		return strings.Compare(a.Dims.Host, b.Dims.Host)
	})
	return out[:min(limit, len(out))]
}
