package traffic

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"sort"
	"time"
)

const ingestionDelay = 3 * time.Minute

type windowSpec struct {
	key                       string
	duration, bucket, refresh time.Duration
}

var windows = [...]windowSpec{
	{"1h", time.Hour, time.Minute, time.Minute},
	{"24h", 24 * time.Hour, 15 * time.Minute, 5 * time.Minute},
	{"7d", 7 * 24 * time.Hour, time.Hour, 30 * time.Minute},
}

func (w windowSpec) bounds(now time.Time) (time.Time, time.Time) {
	end := now.Add(-ingestionDelay).Truncate(w.bucket)
	return end.Add(-w.duration), end
}

// ValidWindow reports whether a selector names one of the supported time windows.
func ValidWindow(key string) bool {
	for _, w := range windows {
		if w.key == key {
			return true
		}
	}
	return false
}

type bucket struct {
	Start        time.Time `json:"start"`
	Requests     uint64    `json:"requests"`
	Bytes        uint64    `json:"bytes"`
	ClientErrors uint64    `json:"clientErrors"`
	ServerErrors uint64    `json:"serverErrors"`
	CacheServed  *uint64   `json:"cacheServed,omitempty"`
	Estimate     bool      `json:"estimate,omitempty"`
}

type counts struct {
	requests, bytes, clientErrors, serverErrors, cacheServed uint64
	estimate, cacheKnown                                     bool
}

func plus(a, b uint64) uint64 {
	if math.MaxUint64-a < b {
		return math.MaxUint64
	}
	return a + b
}

func (c *counts) add(x counts) {
	c.requests = plus(c.requests, x.requests)
	c.bytes = plus(c.bytes, x.bytes)
	c.clientErrors = plus(c.clientErrors, x.clientErrors)
	c.serverErrors = plus(c.serverErrors, x.serverErrors)
	c.cacheServed = plus(c.cacheServed, x.cacheServed)
	c.estimate = c.estimate || x.estimate
	c.cacheKnown = c.cacheKnown && x.cacheKnown
}

type node struct {
	ID             string     `json:"id"`
	ParentID       string     `json:"parentId,omitempty"`
	Kind           string     `json:"kind"`
	Label          string     `json:"label"`
	State          string     `json:"state"`
	Reason         string     `json:"reason,omitempty"`
	UpdatedAt      *time.Time `json:"updatedAt,omitempty"`
	Estimate       bool       `json:"estimate,omitempty"`
	Requests       uint64     `json:"requests"`
	Bytes          uint64     `json:"bytes"`
	ClientErrors   uint64     `json:"clientErrors"`
	ServerErrors   uint64     `json:"serverErrors"`
	CacheServed    *uint64    `json:"cacheServed,omitempty"`
	RequestsPerMin uint64     `json:"requestsPerMin"`
	Mbps           float64    `json:"mbps"`
	Partial        bool       `json:"partial,omitempty"`
}

type series struct {
	points     map[int]counts
	cacheKnown bool
}

type buildNode struct {
	node
	series
	children []string
	// covered indicates at least part of the requested range is measured.
	covered bool
}

func (b *buildNode) add(index int, x counts) {
	if b.points == nil {
		b.points = make(map[int]counts)
	}
	c, ok := b.points[index]
	if !ok {
		c.cacheKnown = true
	}
	c.add(x)
	b.points[index] = c
}

func (b *buildNode) summarize() {
	t := counts{cacheKnown: b.cacheKnown}
	for _, c := range b.points {
		t.add(c)
	}
	b.Requests, b.Bytes, b.ClientErrors, b.ServerErrors, b.Estimate = t.requests, t.bytes, t.clientErrors, t.serverErrors, t.estimate
	if t.cacheKnown && b.covered {
		b.CacheServed = &t.cacheServed
	}
	if b.State == "ok" && b.Requests == 0 {
		b.State = "no-traffic"
	}
}

func (b *buildNode) rollup(children map[string]*buildNode) {
	b.cacheKnown = true
	var someStale, someLoading, someUnavailable bool
	for _, id := range b.children {
		c := children[id]
		if c.covered {
			b.covered = true
			b.cacheKnown = b.cacheKnown && c.cacheKnown
			for i, value := range c.points {
				b.add(i, value)
			}
		}
		if c.UpdatedAt != nil && (b.UpdatedAt == nil || c.UpdatedAt.Before(*b.UpdatedAt)) {
			b.UpdatedAt = c.UpdatedAt
		}
		someStale = someStale || c.State == "stale"
		someLoading = someLoading || c.State == "loading"
		someUnavailable = someUnavailable || c.State == "unavailable"
		b.Partial = b.Partial || c.Partial
		if b.Reason == "" && c.Reason != "" {
			b.Reason = c.Reason
		}
	}
	switch {
	case b.covered && someStale:
		b.State = "stale"
	case b.covered:
		b.State = "ok"
	case someLoading:
		b.State = "loading"
	case someUnavailable:
		b.State = "unavailable"
	default:
		b.State = "no-traffic"
	}
	b.Partial = b.Partial || b.covered && (someStale || someUnavailable || someLoading)
	if b.Partial {
		b.cacheKnown = false
	}
	b.summarize()
}

// View is a read-only, published view of a single time window. Tree bytes and
// ETag are immutable and may be served directly. Series serializes only the
// requested node, so blank points don't consume memory for every hostname.
type View struct {
	Tree  []byte
	ETag  string
	from  time.Time
	w     windowSpec
	nodes map[string]series
	rates map[string]counts
}

func (v *View) Series(id string) ([]byte, bool) {
	if v == nil {
		return nil, false
	}
	s, ok := v.nodes[id]
	if !ok {
		return nil, false
	}
	out := make([]bucket, int(v.w.duration/v.w.bucket))
	for i := range out {
		p, ok := s.points[i]
		item := bucket{Start: v.from.Add(time.Duration(i) * v.w.bucket), Requests: p.requests, Bytes: p.bytes, ClientErrors: p.clientErrors, ServerErrors: p.serverErrors, Estimate: p.estimate}
		if s.cacheKnown && (!ok || p.cacheKnown) {
			x := p.cacheServed
			item.CacheServed = &x
		}
		out[i] = item
	}
	b, err := json.Marshal(struct {
		Buckets []bucket `json:"buckets"`
	}{out})
	return b, err == nil
}

func makeView(scopes []Scope, data map[string]zoneData, w windowSpec, now time.Time, rates map[string]counts) *View {
	from, to := w.bounds(now)
	owners := newOwners(scopes)
	tree := map[string]*buildNode{"all": {node: node{ID: "all", Kind: "all", Label: "All tunnels"}}}
	domains := make([]*buildNode, len(scopes))
	hostCount := 0
	add := func(id, parent, kind, label string) *buildNode {
		if n := tree[id]; n != nil {
			return n
		}
		n := &buildNode{node: node{ID: id, ParentID: parent, Kind: kind, Label: label}}
		tree[id] = n
		tree[parent].children = append(tree[parent].children, id)
		if kind == "host" {
			hostCount++
		}
		return n
	}
	for i, s := range scopes {
		p := add("profile/"+s.ProfileID, "all", "profile", s.ProfileLabel)
		d := add(p.ID+"/domain/"+s.Domain, p.ID, "domain", s.Domain)
		z, ok := data[s.ZoneID]
		d.State, d.Reason, d.cacheKnown, d.covered, d.UpdatedAt = domainStatus(s, z, ok, now, w.refresh)
		domains[i] = d
	}
	setHost := func(owner ownership, name string) *buildNode {
		d := domains[owner.scope]
		id := d.ID + "/host/" + name
		if tree[id] == nil && hostCount >= maxTrackedHosts {
			d.Partial = true
			d.Reason = "Hostname limit reached"
			return nil
		}
		h := add(id, d.ID, "host", name)
		h.State, h.Reason, h.cacheKnown, h.covered, h.UpdatedAt = d.State, d.Reason, d.cacheKnown, d.covered, d.UpdatedAt
		return h
	}
	for host, owner := range owners.exact {
		setHost(owner, host)
	}
	forEachScopedRow(scopes, owners, data, from, to, func(owner ownership, zone zoneData, r Row) {
		if !domains[owner.scope].covered {
			return
		}
		h := setHost(owner, r.Host)
		if h == nil {
			return
		}
		p := counts{r.Requests, r.Bytes, r.ClientErrors, r.ServerErrors, r.CacheServed, r.Estimated, zone.cacheAvailable && r.CacheAvailable}
		i := int(r.Start.Sub(from) / w.bucket)
		h.add(i, p)
		domains[owner.scope].add(i, p)
	})
	for _, n := range tree {
		if n.Kind == "host" || n.Kind == "domain" {
			n.summarize()
		}
	}
	for _, id := range tree["all"].children {
		tree[id].rollup(tree)
	}
	tree["all"].rollup(tree)
	out := make([]node, 0, len(tree))
	v := &View{from: from, w: w, nodes: make(map[string]series, len(tree)), rates: rates}
	if w.key == "1h" {
		v.rates = make(map[string]counts, len(tree))
	}
	var visit func(string)
	visit = func(id string) {
		n := tree[id]
		if w.key == "1h" {
			v.rates[id] = n.points[int(w.duration/w.bucket)-1]
		}
		rate := v.rates[id]
		n.RequestsPerMin = rate.requests
		n.Mbps = float64(rate.bytes) * 8 / 60 / 1e6
		out = append(out, n.node)
		entry := n.series
		entry.cacheKnown = n.CacheServed != nil
		v.nodes[id] = entry
		sort.Strings(n.children)
		for _, c := range n.children {
			visit(c)
		}
	}
	visit("all")
	// json.Marshal can't fail here: the value contains only checked numeric
	// counters, finite computed rates, timestamps and strings.
	var err error
	v.Tree, err = json.Marshal(struct {
		Nodes []node `json:"nodes"`
	}{out})
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(v.Tree)
	v.ETag = "\"" + hex.EncodeToString(sum[:16]) + "\""
	return v
}

func domainStatus(s Scope, z zoneData, ok bool, now time.Time, refresh time.Duration) (string, string, bool, bool, *time.Time) {
	switch {
	case s.Reason != "":
		return "unavailable", s.Reason, false, false, nil
	case s.Token == "":
		return "unavailable", "Add an Analytics Read token", false, false, nil
	case s.ZoneID == "":
		return "unavailable", "No Cloudflare zone assigned", false, false, nil
	case !ok || !z.allows(s.Token):
		return "loading", "", false, false, nil
	case z.updated.IsZero():
		return "unavailable", z.reason, false, false, nil
	case z.reason != "" || now.Sub(z.updated) >= 2*refresh:
		reason := z.reason
		if reason == "" {
			reason = "Cloudflare data is stale"
		}
		return "stale", reason, z.cacheAvailable, true, &z.updated
	default:
		return "ok", "", z.cacheAvailable, true, &z.updated
	}
}

// forEachScopedRow performs the ownership/window intersection before callers
// roll records up. Old data can never bypass the newest ownership snapshot.
func forEachScopedRow(scopes []Scope, owners hostOwners, data map[string]zoneData, from, to time.Time, accepted func(ownership, zoneData, Row)) {
	for id, z := range data {
		for _, r := range z.rows {
			if !validHost(r.Host) || r.Start.Before(from) || !r.Start.Before(to) {
				continue
			}
			owner, ok := owners.match(r.Host)
			if !ok {
				continue
			}
			s := scopes[owner.scope]
			if r.Start.Before(owner.since) || s.ZoneID != id || s.Token == "" || s.Reason != "" {
				continue
			}
			accepted(owner, z, r)
		}
	}
}
