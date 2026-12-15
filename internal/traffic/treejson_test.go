package traffic

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"
	"time"
)

func FuzzNodeJSONMatchesEncodingJSON(f *testing.F) {
	f.Add("profile/p1/domain/a.test", "Home & <lab>   \x01 \xff \"q\" \\", "stale", int64(1765774800), uint64(7), uint64(1)<<63, 0.0000015, true)
	f.Add("all", "", "", int64(0), uint64(0), uint64(0), 0.0, false)
	f.Add("x", "\t\n\r\b\f\x7f é😀", "ok", int64(-62135596800), ^uint64(0), uint64(3), 1e21, true)
	f.Fuzz(func(t *testing.T, id, label, reason string, unix int64, requests, cache uint64, mbps float64, flag bool) {
		at := time.Unix(unix, int64(requests%1e9)).UTC()
		n := node{ID: id, ParentID: label, Kind: "host", Label: label, State: reason, Reason: reason, Estimate: flag, Requests: requests, Bytes: cache, ClientErrors: requests / 3, ServerErrors: cache / 5, RequestsPerMin: requests ^ cache, Mbps: mbps, Partial: !flag}
		if flag {
			n.UpdatedAt, n.CacheServed = &at, &cache
		} else {
			n.RetryAt = &at
		}
		want, wantErr := json.Marshal(n)
		got, gotErr := appendNodeJSON(nil, &n)
		if (wantErr != nil) != (gotErr != nil) {
			t.Fatalf("errors differ: %v vs %v", wantErr, gotErr)
		}
		if wantErr == nil && !bytes.Equal(got, want) {
			t.Fatalf("got  %s\nwant %s", got, want)
		}
	})
}

func TestNodeJSONMatchesEncodingJSON(t *testing.T) {
	for _, f := range []float64{0, 1e-7, 1.5e-6, 123.456, 1e20, 1e21, 2.4e22, math.SmallestNonzeroFloat64, math.MaxFloat64, 0.1, 1.0 / 3} {
		want, _ := json.Marshal(f)
		if got, _ := appendJSONFloat(nil, f); !bytes.Equal(got, want) {
			t.Errorf("%v: got %s, want %s", f, got, want)
		}
	}
	if _, err := appendJSONFloat(nil, math.NaN()); err == nil {
		t.Error("NaN was encoded")
	}
}
