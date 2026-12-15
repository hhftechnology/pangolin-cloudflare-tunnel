package traffic

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testZone  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testToken = "fixture-analytics-token"
	testFrom  = "2026-12-15T06:00:00Z"
)

func sampleSpec() QuerySpec {
	from := time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC)
	return QuerySpec{
		ZoneID: testZone, From: from, To: from.Add(30 * time.Minute),
		Bucket: 15 * time.Minute, Exact: []string{"api.example.test"},
		Wildcard: []string{"*.w.example.test"}, Limit: 20,
	}
}

func TestTrafficAnalyticsGraphQLRoundTrip(t *testing.T) {
	var requests atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+testToken ||
			r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected GraphQL method or headers")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var q graphQuery
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var reply string
		if strings.HasPrefix(q.Query, "query TrafficSettings") {
			if q.Variables["zone"] != testZone {
				t.Error("settings did not use the requested zone variable")
			}
			reply = `{"data":{"viewer":{"zones":[{"zoneTag":"` + testZone + `","settings":{"httpRequestsAdaptiveGroups":{"enabled":true,"maxDuration":86400,"maxPageSize":10000,"notOlderThan":2678400}}}]}}}`
		} else {
			if !strings.HasPrefix(q.Query, "query TrafficSeries") || strings.Contains(q.Query, "api.example.test") ||
				strings.Contains(q.Query, testZone) || !strings.Contains(q.Query, "start:datetimeFifteenMinutes") {
				t.Error("unsafe or wrong GraphQL query shape")
			}
			f, ok := q.Variables["filter0"].(map[string]any)
			if !ok || f["requestSource"] != "eyeball" || f["datetime_geq"] != testFrom {
				t.Error("missing fixed time and request-source variables")
			}
			filter4xx, ok := q.Variables["filter4xx0"].(map[string]any)
			if !ok || filter4xx["edgeResponseStatus_geq"] != float64(400) || filter4xx["edgeResponseStatus_lt"] != float64(500) {
				t.Error("wrong status constraints")
			}
			filterCache, ok := q.Variables["filterCache0"].(map[string]any)
			if !ok || filterCache["cacheStatus"] != "hit" {
				t.Error("wrong cache policy")
			}
			reply = testGraphReply("z0", testZone,
				totalRow("api.example.test", 8, 400, 2)+","+totalRow("x.w.example.test", 3, 40, 1)+","+totalRow("nested.x.w.example.test", 99, 200, 1),
				filteredRow("api.example.test", 2, 1),
				filteredRow("x.w.example.test", 1, 1),
				filteredRow("api.example.test", 4, 1))
		}
		if _, err := io.WriteString(w, reply); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(h.Close)
	c := NewGraphQLForTest(h.URL)
	limits, err := c.Settings(t.Context(), testToken, testZone)
	if err != nil || limits != (Limits{MaxDuration: 24 * time.Hour, MaxPageSize: 10_000, Retention: 31 * 24 * time.Hour}) {
		t.Fatalf("settings got %+v: %v", limits, err)
	}
	spec := sampleSpec()
	got, err := c.Fetch(t.Context(), testToken, []QuerySpec{spec})
	want := ZoneRows{CacheAvailable: true, Rows: []Row{
		{Host: "api.example.test", Start: spec.From, Requests: 8, Bytes: 400, ClientErrors: 2, CacheServed: 4, Estimated: true, CacheAvailable: true},
		{Host: "x.w.example.test", Start: spec.From, Requests: 3, Bytes: 40, ServerErrors: 1, CacheAvailable: true},
	}}
	if err != nil || requests.Load() != 2 || !reflect.DeepEqual(got[testZone], want) {
		t.Fatalf("traffic got %+v: %v", got, err)
	}
}

func testGraphReply(alias, zone, total, cl, sv, cache string) string {
	return fmt.Sprintf(`{"data":{"viewer":{"%s":[{"zoneTag":"%s","series":[%s],"clientErrors":[%s],"serverErrors":[%s],"cache":[%s]}]}}}`, alias, zone, total, cl, sv, cache)
}

func totalRow(host string, count, size, sample int) string {
	return fmt.Sprintf(`{"count":%d,"avg":{"sampleInterval":%d},"sum":{"edgeResponseBytes":%d},"dimensions":{"host":%q,"start":%q}}`, count, sample, size, host, testFrom)
}

func filteredRow(host string, count, sample int) string {
	return fmt.Sprintf(`{"count":%d,"avg":{"sampleInterval":%d},"dimensions":{"host":%q,"start":%q}}`, count, sample, host, testFrom)
}

func TestTrafficGraphQLProviderFailuresAreBoundedAndSafe(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   Kind
		retry  time.Duration
	}{
		{"explicit access rejection", 403, "rejected " + testToken, ErrUnauthorized, 0},
		{"GraphQL partial denial", 200, `{"data":{"viewer":{}},"errors":[{"message":"zones [secret] are not authorized"}]}`, ErrUnauthorized, 0},
		{"rate limit", 429, "", ErrRateLimited, 30 * time.Minute},
		{"provider budget", 200, `{"data":null,"errors":[{"message":"query budget exceeded: ` + testToken + `"}]}`, ErrRateLimited, 30 * time.Minute},
		{"too many nodes", 429, `{"errors":[{"message":"in combination, your request queries too many nodes, zones and accounts"}]}`, ErrTooComplex, 0},
		{"resource complexity", 429, `{"errors":[{"message":"query consumed excessive resources, please try running smaller queries"}]}`, ErrTooComplex, 0},
		{"cache field rejected", 200, `{"errors":[{"message":"Field cacheStatus is not defined on the input object."}]}`, ErrUnknownCacheField, 0},
		{"other field rejected", 200, `{"errors":[{"message":"Cannot query field edgeResponseBytes."}]}`, ErrUnknownField, 0},
		{"other GraphQL error", 200, `{"errors":[{"message":"` + testToken + `"}]}`, ErrUnavailable, 0},
		{"bad JSON", 200, "[] trailing", ErrUnavailable, 0},
		{"body over limit", 200, strings.Repeat(" ", maxGraphBody+1), ErrTooComplex, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "9876543210")
				w.WriteHeader(tc.status)
				if _, err := io.WriteString(w, tc.body); err != nil && !strings.Contains(err.Error(), "broken pipe") {
					t.Log("fixture client closed the response")
				}
			}))
			t.Cleanup(h.Close)
			g := NewGraphQLForTest(h.URL)
			got, err := g.Fetch(t.Context(), testToken, []QuerySpec{sampleSpec()})
			if got != nil || err == nil || ErrorKind(err) != tc.want || RetryAfter(err) != tc.retry {
				t.Fatalf("wrong classification result: %v, kind %v, retry %v", got, ErrorKind(err), RetryAfter(err))
			}
			if strings.Contains(err.Error(), testToken) {
				t.Fatal("error included a token")
			}
		})
	}
}

func TestTrafficGraphQLNoRedirectOrNonLoopbackFixture(t *testing.T) {
	var redirected atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/other" {
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
			return
		}
		redirected.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(h.Close)
	c := NewGraphQLForTest(h.URL)
	if _, err := c.Fetch(t.Context(), testToken, []QuerySpec{sampleSpec()}); ErrorKind(err) != ErrUnavailable || redirected.Load() != 0 {
		t.Fatalf("redirect unexpectedly followed, calls=%d", redirected.Load())
	}
	for _, endpoint := range []string{"https://127.0.0.1", "http://localhost", "http://192.0.2.1", "http://user@127.0.0.1", "http://127.0.0.1/?query=x"} {
		if g := NewGraphQLForTest(endpoint); g.endpoint != "" {
			t.Errorf("unsafe fixture endpoint admitted: %q", endpoint)
		}
	}
}

func TestTrafficGraphQLTruncatedResultsNeverLookEmpty(t *testing.T) {
	spec := sampleSpec()
	row := totalRow("api.example.test", 10, 100, 1)
	for _, tc := range []struct {
		name, body string
		modify     func(*QuerySpec)
		want       Kind
		available  bool
	}{
		{"empty complete", testGraphReply("z0", testZone, "", "", "", ""), nil, "", true},
		{"empty without cache", `{"data":{"viewer":{"z0":[{"zoneTag":"` + testZone + `","series":[],"clientErrors":[],"serverErrors":[]}]}}}`, func(s *QuerySpec) { s.OmitCache = true }, "", false},
		{"missing alias", testGraphReply("wrong", testZone, "", "", "", ""), nil, ErrUnavailable, false},
		{"mismatched zone", testGraphReply("z0", "00000000000000000000000000000000", "", "", "", ""), nil, ErrUnavailable, false},
		{"missing cache array", strings.Replace(testGraphReply("z0", testZone, row, "", "", ""), ",\"cache\":[]", "", 1), nil, ErrUnavailable, false},
		{"missing required count", testGraphReply("z0", testZone, strings.Replace(row, `"count":10,`, "", 1), "", "", ""), nil, ErrUnavailable, false},
		{"duplicate row", testGraphReply("z0", testZone, row+","+row, "", "", ""), nil, ErrTruncated, false},
		{"at page limit", testGraphReply("z0", testZone, row, "", "", ""), func(s *QuerySpec) { s.Limit = 1 }, ErrTruncated, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := spec
			if tc.modify != nil {
				tc.modify(&s)
			}
			var e graphEnvelope
			if err := json.Unmarshal([]byte(tc.body), &e); err != nil || e.Data == nil {
				t.Fatal("invalid test fixture", err)
			}
			got, err := decodeSeries(e.Data.Viewer, []QuerySpec{s})
			if ErrorKind(err) != tc.want {
				t.Fatalf("got kind %v want %v", ErrorKind(err), tc.want)
			}
			if err == nil && (got[testZone].Rows == nil || len(got[testZone].Rows) != 0 || got[testZone].CacheAvailable != tc.available) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestTrafficGraphQLQueryBatchBounds(t *testing.T) {
	spec := sampleSpec()
	const otherZone = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	other := spec
	other.ZoneID = otherZone
	other.OmitCache = true
	q, err := makeSeriesQuery([]QuerySpec{spec, other})
	if err != nil || q.Variables["zone0"] != testZone || q.Variables["zone1"] != otherZone ||
		strings.Contains(q.Query, "filterCache1") || strings.Count(q.Query, ":zones(") != 2 {
		t.Fatalf("wrong batch shape: %+v: %v", q, err)
	}
	bad := spec
	bad.Wildcard = []string{"*.%.example.test"}
	tooMany := make([]QuerySpec, 11)
	for _, input := range [][]QuerySpec{nil, {spec, spec}, {bad}, tooMany} {
		if _, err := makeSeriesQuery(input); ErrorKind(err) != ErrInvalid {
			t.Errorf("invalid batch: %v", err)
		}
	}
	if _, err := NewGraphQLForTest("").Fetch(context.Background(), testToken, []QuerySpec{spec}); ErrorKind(err) != ErrInvalid {
		t.Errorf("unsafe destination: %v", err)
	}
}

func FuzzDecodeTrafficGraphQL(f *testing.F) {
	f.Add([]byte(testGraphReply("z0", testZone, totalRow("api.example.test", 1, 32, 1), "", "", "")))
	f.Add([]byte(`{"data":{"viewer":{"z0":null}}}`))
	spec := sampleSpec()
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 32768 {
			return
		}
		var e graphEnvelope
		if err := json.Unmarshal(data, &e); err != nil || e.Data == nil {
			return
		}
		result, err := decodeSeries(e.Data.Viewer, []QuerySpec{spec})
		if err == nil && len(result[testZone].Rows) >= spec.Limit {
			t.Fatal("unbounded result")
		}
	})
}
