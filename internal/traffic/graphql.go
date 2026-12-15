package traffic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	graphqlEndpoint = "https://api.cloudflare.com/client/v4/graphql"
	maxGraphBody    = 8 << 20
	maxGraphRequest = 8 << 20
	graphqlTimeout  = 15 * time.Second
)

// Kind is deliberately safe for JSON, logs, and the dashboard. The provider
// response, request parameters, and credentials never become an error string.
type Kind string

const (
	ErrInvalid           Kind = "invalid analytics request"
	ErrUnauthorized      Kind = "Cloudflare refused this analytics token or zone"
	ErrRateLimited       Kind = "Cloudflare analytics is rate limited"
	ErrTooComplex        Kind = "Cloudflare analytics query exceeds its limits"
	ErrUnknownField      Kind = "Cloudflare analytics does not support a required field"
	ErrUnknownCacheField Kind = "Cloudflare analytics does not support cache status"
	ErrUnavailable       Kind = "Cloudflare analytics is unavailable"
	ErrTruncated         Kind = "Cloudflare analytics returned an incomplete page"
)

func (k Kind) Error() string { return string(k) }

type throttled struct{ after time.Duration }

func (t throttled) Error() string { return ErrRateLimited.Error() }
func (t throttled) Unwrap() error { return ErrRateLimited }

func ErrorKind(err error) Kind {
	var kind Kind
	if errors.As(err, &kind) {
		return kind
	}
	if err == nil {
		return ""
	}
	return ErrUnavailable
}

func RetryAfter(err error) time.Duration {
	var rate throttled
	if errors.As(err, &rate) {
		return rate.after
	}
	return 0
}

type GraphQL struct {
	endpoint string
	client   *http.Client
	now      func() time.Time
}

func NewGraphQL() *GraphQL {
	return graphClient(graphqlEndpoint)
}

// NewGraphQLForTest accepts an explicit numeric loopback fixture only. The
// deployed collector uses NewGraphQL: no settings send its token elsewhere.
func NewGraphQLForTest(endpoint string) *GraphQL {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return graphClient("")
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || !ip.IsLoopback() {
		return graphClient("")
	}
	return graphClient(endpoint)
}

func graphClient(endpoint string) *GraphQL {
	return &GraphQL{
		endpoint: endpoint,
		client: &http.Client{
			Timeout: graphqlTimeout,
			Transport: &http.Transport{
				DialContext: (&net.Dialer{
					Timeout: 5 * time.Second, KeepAlive: 30 * time.Second,
				}).DialContext,
				ForceAttemptHTTP2:     true,
				TLSHandshakeTimeout:   5 * time.Second,
				ResponseHeaderTimeout: 10 * time.Second,
				MaxIdleConns:          4,
				MaxConnsPerHost:       4,
				IdleConnTimeout:       45 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now: time.Now,
	}
}

type graphEnvelope struct {
	Data *struct {
		Viewer map[string]json.RawMessage `json:"viewer"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func (g *GraphQL) request(ctx context.Context, token string, q graphQuery) (map[string]json.RawMessage, error) {
	if g.endpoint == "" || token == "" || len(token) > 4096 {
		return nil, ErrInvalid
	}
	for i := range len(token) {
		if token[i] < 33 || token[i] > 126 {
			return nil, ErrInvalid
		}
	}
	body, err := json.Marshal(q)
	if err != nil || len(body) > maxGraphRequest {
		return nil, ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, ErrInvalid
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrUnavailable
	}
	defer func() { _ = resp.Body.Close() }() // The HTTP body is read-only; errors while reading are handled below.
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, ErrUnauthorized
	case http.StatusOK, http.StatusBadRequest, http.StatusTooManyRequests:
		// GraphQL transports commonly represent query errors as either status.
	default:
		return nil, ErrUnavailable
	}
	rate := throttled{retryDelay(resp.Header.Get("Retry-After"), g.now())}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxGraphBody+1))
	if resp.StatusCode == http.StatusTooManyRequests {
		// Cloudflare uses 429 for query complexity as well as quota. Only a
		// recognized complexity error permits the collector to split the
		// request. Malformed, oversized, or opaque 429s stop this token.
		if err == nil && len(raw) <= maxGraphBody {
			var envelope graphEnvelope
			if json.Unmarshal(raw, &envelope) == nil && graphErrorKind(envelope) == ErrTooComplex {
				return nil, ErrTooComplex
			}
		}
		return nil, rate
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	if len(raw) > maxGraphBody {
		return nil, ErrTooComplex
	}
	var envelope graphEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, ErrUnavailable
	}
	if len(envelope.Errors) != 0 {
		kind := graphErrorKind(envelope)
		if kind == ErrRateLimited {
			return nil, rate
		}
		return nil, kind
	}
	if resp.StatusCode != http.StatusOK || envelope.Data == nil || envelope.Data.Viewer == nil {
		return nil, ErrUnavailable
	}
	return envelope.Data.Viewer, nil
}

func graphErrorKind(e graphEnvelope) Kind {
	result := ErrUnavailable
	for _, item := range e.Errors {
		m := strings.ToLower(item.Message)
		switch {
		case strings.Contains(m, "no access to") || strings.Contains(m, "not authorized") || strings.Contains(m, "unauthorized") ||
			strings.Contains(m, "does not have access") || strings.Contains(m, "forbidden"):
			return ErrUnauthorized
		case strings.Contains(m, "rate limit") || strings.Contains(m, "budget") || strings.Contains(m, "too many requests"):
			return ErrRateLimited
		case strings.Contains(m, "too many nodes") || strings.Contains(m, "too many zones") ||
			strings.Contains(m, "excessive resources") || strings.Contains(m, "query too complex") ||
			strings.Contains(m, "time range") || strings.Contains(m, "query duration"):
			return ErrTooComplex
		case strings.Contains(m, "unknown field") || strings.Contains(m, "cannot query field") ||
			strings.Contains(m, "not defined") || strings.Contains(m, "doesn't exist on type") ||
			(strings.Contains(m, "field") && strings.Contains(m, "does not exist")):
			if strings.Contains(m, "cachestatus") && result != ErrUnknownField {
				result = ErrUnknownCacheField
			} else {
				result = ErrUnknownField
			}
		}
	}
	return result
}

func retryDelay(header string, now time.Time) time.Duration {
	if secs, err := strconv.ParseUint(header, 10, 64); err == nil {
		return time.Duration(min(secs, 1800)) * time.Second
	}
	when, err := http.ParseTime(header)
	if err != nil {
		return 0
	}
	return min(max(when.Sub(now), 0), 30*time.Minute)
}

func (g *GraphQL) Settings(ctx context.Context, token, zone string) (Limits, error) {
	if !validZone(zone) {
		return Limits{}, ErrInvalid
	}
	viewer, err := g.request(ctx, token, graphQuery{Query: settingsQuery, Variables: map[string]any{"zone": zone}})
	if err != nil {
		return Limits{}, err
	}
	var zones []struct {
		ZoneTag  string `json:"zoneTag"`
		Settings struct {
			Dataset *struct {
				Enabled      bool  `json:"enabled"`
				MaxDuration  int64 `json:"maxDuration"`
				MaxPageSize  int   `json:"maxPageSize"`
				NotOlderThan int64 `json:"notOlderThan"`
			} `json:"httpRequestsAdaptiveGroups"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(viewer["zones"], &zones); err != nil || len(zones) != 1 ||
		zones[0].ZoneTag != zone || zones[0].Settings.Dataset == nil {
		return Limits{}, ErrUnavailable
	}
	d := zones[0].Settings.Dataset
	if !d.Enabled {
		return Limits{}, ErrUnauthorized
	}
	if d.MaxDuration <= 0 || d.NotOlderThan <= 0 || d.MaxPageSize <= 0 {
		return Limits{}, ErrUnavailable
	}
	const maxSeconds = int64(365 * 24 * 3600)
	return Limits{
		MaxDuration: time.Duration(min(d.MaxDuration, maxSeconds)) * time.Second,
		MaxPageSize: min(d.MaxPageSize, maxQueryRows),
		Retention:   time.Duration(min(d.NotOlderThan, maxSeconds)) * time.Second,
	}, nil
}

func (g *GraphQL) Fetch(ctx context.Context, token string, specs []QuerySpec) (map[string]ZoneRows, error) {
	q, err := makeSeriesQuery(specs)
	if err != nil {
		return nil, err
	}
	viewer, err := g.request(ctx, token, q)
	if err != nil {
		return nil, err
	}
	return decodeSeries(viewer, specs)
}

type graphRow struct {
	Count *uint64 `json:"count"`
	Avg   struct {
		SampleInterval *float64 `json:"sampleInterval"`
	} `json:"avg"`
	Sum struct {
		EdgeResponseBytes *uint64 `json:"edgeResponseBytes"`
	} `json:"sum"`
	Dimensions struct {
		Host  string    `json:"host"`
		Start time.Time `json:"start"`
	} `json:"dimensions"`
}

func decodeSeries(viewer map[string]json.RawMessage, specs []QuerySpec) (map[string]ZoneRows, error) {
	results := make(map[string]ZoneRows, len(specs))
	for i, spec := range specs {
		var zones []struct {
			ZoneTag      string     `json:"zoneTag"`
			Series       []graphRow `json:"series"`
			ClientErrors []graphRow `json:"clientErrors"`
			ServerErrors []graphRow `json:"serverErrors"`
			Cache        []graphRow `json:"cache"`
		}
		if err := json.Unmarshal(viewer[fmt.Sprintf("z%d", i)], &zones); err != nil || len(zones) != 1 ||
			zones[0].ZoneTag != spec.ZoneID {
			return nil, ErrUnavailable
		}
		z := zones[0]
		fields := [][]graphRow{z.Series, z.ClientErrors, z.ServerErrors}
		if !spec.OmitCache {
			fields = append(fields, z.Cache)
		}
		type rowKey struct {
			host  string
			start time.Time
		}
		result := ZoneRows{Rows: []Row{}, CacheAvailable: !spec.OmitCache}
		baseIndex := make(map[rowKey]int, len(z.Series))
		exact := make(map[string]bool, len(spec.Exact))
		wild := make(map[string]bool, len(spec.Wildcard))
		for _, host := range spec.Exact {
			exact[canonicalName(host)] = true
		}
		for _, host := range spec.Wildcard {
			wild[strings.TrimPrefix(canonicalName(host), "*.")] = true
		}
		for field, rows := range fields {
			if rows == nil {
				return nil, ErrUnavailable
			}
			// Upper-bound hit is not proof of completeness: ask the planner
			// for a narrower range rather than undercounting silently.
			if len(rows) >= spec.Limit {
				return nil, ErrTruncated
			}
			seen := make(map[rowKey]bool, len(rows))
			for _, row := range rows {
				host := canonicalName(row.Dimensions.Host)
				start := row.Dimensions.Start.UTC()
				if !validHost(host) || row.Count == nil || row.Avg.SampleInterval == nil ||
					*row.Avg.SampleInterval < 1 || start.Before(spec.From) || !start.Before(spec.To) ||
					!start.Equal(start.Truncate(spec.Bucket)) {
					return nil, ErrUnavailable
				}
				// SQL-style % can include multiple labels. Pangolin's
				// wildcard covers exactly one, so drop deeper matches.
				_, suffix, _ := strings.Cut(host, ".")
				if !exact[host] && !wild[suffix] {
					continue
				}
				key := rowKey{host: host, start: start}
				if seen[key] {
					return nil, ErrTruncated
				}
				seen[key] = true
				estimated := *row.Avg.SampleInterval > 1
				n := *row.Count
				if field == 0 {
					if row.Sum.EdgeResponseBytes == nil {
						return nil, ErrUnavailable
					}
					baseIndex[key] = len(result.Rows)
					result.Rows = append(result.Rows, Row{
						Host: host, Start: start, Requests: n, Bytes: *row.Sum.EdgeResponseBytes,
						Estimated: estimated, CacheAvailable: result.CacheAvailable,
					})
					continue
				}
				index, ok := baseIndex[key]
				if !ok {
					// The provider can sample filtered estimates independently.
					// Without a total there is nothing safe to attribute here.
					return nil, ErrUnavailable
				}
				dst := &result.Rows[index]
				if n > dst.Requests && !estimated && !dst.Estimated {
					return nil, ErrUnavailable
				}
				dst.Estimated = dst.Estimated || estimated
				switch field {
				case 1:
					dst.ClientErrors = n
				case 2:
					dst.ServerErrors = n
				case 3:
					dst.CacheServed = n
				}
			}
		}
		results[spec.ZoneID] = result
	}
	return results, nil
}
