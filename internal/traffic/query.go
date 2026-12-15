package traffic

import (
	"fmt"
	"strings"
	"time"
)

const (
	maxZonesPerQuery = 10
	maxQueryHosts    = 4096
	maxQueryRows     = 50_000
	filterInputType  = "ZoneHttpRequestsAdaptiveGroupsFilter_InputObject"
)

type Limits struct {
	MaxDuration time.Duration
	MaxPageSize int
	Retention   time.Duration
}

type QuerySpec struct {
	ZoneID          string
	From, To        time.Time
	Bucket          time.Duration
	Exact, Wildcard []string // wildcard names begin with "*."
	Limit           int
	OmitCache       bool
}

type Row struct {
	Host                                        string
	Start                                       time.Time
	Requests, Bytes, ClientErrors, ServerErrors uint64
	CacheServed                                 uint64
	Estimated, CacheAvailable                   bool
}

type ZoneRows struct {
	Rows           []Row
	CacheAvailable bool
}

type graphQuery struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func makeSeriesQuery(specs []QuerySpec) (graphQuery, error) {
	if len(specs) == 0 || len(specs) > maxZonesPerQuery {
		return graphQuery{}, ErrInvalid
	}
	var params, zones []string
	variables := make(map[string]any)
	seen := make(map[string]bool)
	for i, spec := range specs {
		dim, ok := bucketDimension(spec.Bucket)
		hosts := len(spec.Exact) + len(spec.Wildcard)
		if !ok || !validZone(spec.ZoneID) || seen[spec.ZoneID] || !spec.From.Before(spec.To) ||
			spec.From.IsZero() || !spec.From.Equal(spec.From.Truncate(spec.Bucket)) ||
			!spec.To.Equal(spec.To.Truncate(spec.Bucket)) || spec.To.Sub(spec.From) > 7*24*time.Hour ||
			hosts == 0 || hosts > maxQueryHosts || spec.Limit < 1 || spec.Limit > maxQueryRows {
			return graphQuery{}, ErrInvalid
		}
		seen[spec.ZoneID] = true
		exact := make([]string, 0, len(spec.Exact))
		for _, host := range spec.Exact {
			host = canonicalName(host)
			if !validHost(host) {
				return graphQuery{}, ErrInvalid
			}
			exact = append(exact, host)
		}
		or := make([]map[string]any, 0, 1+len(spec.Wildcard))
		if len(exact) != 0 {
			or = append(or, map[string]any{"clientRequestHTTPHost_in": exact})
		}
		for _, wildcard := range spec.Wildcard {
			suffix, ok := strings.CutPrefix(canonicalName(wildcard), "*.")
			if !ok || !validHost(suffix) {
				return graphQuery{}, ErrInvalid
			}
			or = append(or, map[string]any{"clientRequestHTTPHost_like": "%." + suffix})
		}
		z, limit := fmt.Sprintf("zone%d", i), fmt.Sprintf("limit%d", i)
		params = append(params, "$"+z+": string!", "$"+limit+": uint64!")
		variables[z], variables[limit] = spec.ZoneID, spec.Limit
		base := map[string]any{
			"datetime_geq":  spec.From.UTC().Format(time.RFC3339),
			"datetime_lt":   spec.To.UTC().Format(time.RFC3339),
			"requestSource": "eyeball",
			"OR":            or,
		}
		var selections []string
		for _, node := range [...]struct {
			response, filter, extra, sum string
			min, max                     uint16
		}{
			{response: "series", filter: "filter", sum: "sum {edgeResponseBytes} "},
			{response: "clientErrors", filter: "filter4xx", min: 400, max: 500},
			{response: "serverErrors", filter: "filter5xx", min: 500, max: 600},
			{response: "cache", filter: "filterCache", extra: "hit"},
		} {
			if node.response == "cache" && spec.OmitCache {
				continue
			}
			filter := make(map[string]any, len(base)+2)
			for k, v := range base {
				filter[k] = v
			}
			if node.min != 0 {
				filter["edgeResponseStatus_geq"], filter["edgeResponseStatus_lt"] = node.min, node.max
			}
			if node.extra != "" {
				filter["cacheStatus"] = node.extra
			}
			f := fmt.Sprintf("%s%d", node.filter, i)
			params = append(params, "$"+f+": "+filterInputType+"!")
			variables[f] = filter
			selections = append(selections, fmt.Sprintf("%s:httpRequestsAdaptiveGroups(limit:$%s, filter:$%s, orderBy:[%s_ASC,clientRequestHTTPHost_ASC]) {count avg{sampleInterval} %sdimensions{host:clientRequestHTTPHost start:%s}}", node.response, limit, f, dim, node.sum, dim))
		}
		zones = append(zones, fmt.Sprintf("z%d:zones(filter:{zoneTag:$%s}){zoneTag %s}", i, z, strings.Join(selections, " ")))
	}
	return graphQuery{
		Query:     "query TrafficSeries(" + strings.Join(params, ",") + "){viewer{" + strings.Join(zones, " ") + "}}",
		Variables: variables,
	}, nil
}

func bucketDimension(d time.Duration) (string, bool) {
	switch d {
	case time.Minute:
		return "datetimeMinute", true
	case 15 * time.Minute:
		return "datetimeFifteenMinutes", true
	case time.Hour:
		return "datetimeHour", true
	default:
		return "", false
	}
}

func validZone(zone string) bool {
	if len(zone) != 32 {
		return false
	}
	for i := range len(zone) {
		c := zone[i]
		if (c < 'a' || c > 'f') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

const settingsQuery = "query TrafficSettings($zone:string!){viewer{zones(filter:{zoneTag:$zone}){zoneTag settings{httpRequestsAdaptiveGroups{enabled maxDuration maxPageSize notOlderThan}}}}}"
