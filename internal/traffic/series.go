package traffic

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strings"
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
	RetryAt        *time.Time `json:"retryAt,omitempty"`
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

// pointAt holds one non-empty bucket of a node's series.
type pointAt struct {
	i int32
	c counts
}

// series keeps only the non-empty buckets, sorted by bucket index, so blank
// points don't consume memory for every hostname.
type series struct {
	points     []pointAt
	cacheKnown bool
}

func (s series) at(i int) (counts, bool) {
	k, ok := slices.BinarySearchFunc(s.points, int32(i), func(p pointAt, i int32) int { return int(p.i - i) })
	if !ok {
		return counts{}, false
	}
	return s.points[k].c, true
}

type buildNode struct {
	node
	series
	parent int32
	// name is the node's own ID segment: a profile ID, domain or hostname.
	name string
	// covered indicates at least part of the requested range is measured.
	covered bool
	// cacheServed backs node.CacheServed without a separate allocation.
	cacheServed uint64
}

func (b *buildNode) summarize() {
	t := counts{cacheKnown: b.cacheKnown}
	for _, p := range b.points {
		t.add(p.c)
	}
	b.Requests, b.Bytes, b.ClientErrors, b.ServerErrors, b.Estimate = t.requests, t.bytes, t.clientErrors, t.serverErrors, t.estimate
	if t.cacheKnown && b.covered {
		b.cacheServed = t.cacheServed
		b.CacheServed = &b.cacheServed
	}
	if b.State == "ok" && b.Requests == 0 {
		b.State = "no-traffic"
	}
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
	next := 0
	for i := range out {
		var p counts
		ok := next < len(s.points) && int(s.points[next].i) == i
		if ok {
			p = s.points[next].c
			next++
		}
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

type domainKey struct {
	profile int32
	domain  string
}

type hostKey struct {
	domain int32
	host   string
}

// hostPoint is one accepted provider row, before it is grouped by hostname.
type hostPoint struct {
	node, i int32
	c       counts
}

// treeBuilder holds the nodes of one view in creation order. Parents are
// always created before their children, and nodes refer to each other by
// index, so building the tree costs a handful of allocations, not several
// per hostname.
type treeBuilder struct {
	nodes     []buildNode
	profiles  map[string]int32
	domains   map[domainKey]int32
	hosts     map[hostKey]int32
	hostCount int
}

func (t *treeBuilder) add(parent int32, kind, name, label string) int32 {
	t.nodes = append(t.nodes, buildNode{node: node{Kind: kind, Label: label}, parent: parent, name: name})
	return int32(len(t.nodes) - 1)
}

func (t *treeBuilder) profile(id, label string) int32 {
	if k, ok := t.profiles[id]; ok {
		return k
	}
	k := t.add(0, "profile", id, label)
	t.profiles[id] = k
	return k
}

func (t *treeBuilder) domain(profile int32, domain string) int32 {
	key := domainKey{profile, domain}
	if k, ok := t.domains[key]; ok {
		return k
	}
	k := t.add(profile, "domain", domain, domain)
	t.domains[key] = k
	return k
}

// host returns the node for a hostname under domain d, copying the domain's
// state onto it, or -1 once maxTrackedHosts hostnames are tracked.
func (t *treeBuilder) host(d int32, name string) int32 {
	key := hostKey{d, name}
	k, ok := t.hosts[key]
	if !ok {
		if t.hostCount >= maxTrackedHosts {
			t.nodes[d].Partial = true
			t.nodes[d].Reason = "Hostname limit reached"
			return -1
		}
		k = t.add(d, "host", name, name)
		t.hosts[key] = k
		t.hostCount++
	}
	h, dn := &t.nodes[k], &t.nodes[d]
	h.State, h.Reason, h.RetryAt, h.cacheKnown, h.covered, h.UpdatedAt = dn.State, dn.Reason, dn.RetryAt, dn.cacheKnown, dn.covered, dn.UpdatedAt
	return k
}

// merge folds the points of every covered child into an accumulator indexed by
// bucket and returns the sum as sorted points appended to slab.
func merge(slab []pointAt, acc []counts, seen []bool, nodes []buildNode, children []int32) ([]pointAt, []pointAt) {
	for _, c := range children {
		if !nodes[c].covered {
			continue
		}
		for _, p := range nodes[c].points {
			if !seen[p.i] {
				seen[p.i] = true
				acc[p.i] = counts{cacheKnown: true}
			}
			acc[p.i].add(p.c)
		}
	}
	start := len(slab)
	for i := range acc {
		if seen[i] {
			slab = append(slab, pointAt{int32(i), acc[i]})
			seen[i] = false
		}
	}
	return slab, slab[start:len(slab):len(slab)]
}

func makeView(scopes []Scope, data map[string]zoneData, w windowSpec, now time.Time, rates map[string]counts) *View {
	return buildView(scopes, newOwners(scopes), data, w, now, rates)
}

// buildView builds one window's view. The owners depend only on the scopes,
// so a refresh computes them once for all windows.
func buildView(scopes []Scope, owners hostOwners, data map[string]zoneData, w windowSpec, now time.Time, rates map[string]counts) *View {
	from, to := w.bounds(now)
	buckets := int(w.duration / w.bucket)
	t := treeBuilder{
		nodes:    make([]buildNode, 1, 1+2*len(scopes)+len(owners.exact)),
		profiles: make(map[string]int32, len(scopes)),
		domains:  make(map[domainKey]int32, len(scopes)),
		hosts:    make(map[hostKey]int32, len(owners.exact)),
	}
	t.nodes[0] = buildNode{node: node{ID: "all", Kind: "all", Label: "All tunnels"}, parent: -1}
	domainOf := make([]int32, len(scopes))
	for i, s := range scopes {
		d := t.domain(t.profile(s.ProfileID, s.ProfileLabel), s.Domain)
		z, ok := data[s.ZoneID]
		n := &t.nodes[d]
		n.State, n.Reason, n.cacheKnown, n.covered, n.UpdatedAt = domainStatus(s, z, ok, now, w.refresh)
		if n.Reason == reasonRateLimited && z.retryAt.After(now) {
			n.RetryAt = &z.retryAt
		}
		domainOf[i] = d
	}
	for host, owner := range owners.exact {
		t.host(domainOf[owner.scope], host)
	}

	// Collect accepted rows, then group them by hostname with a counting sort
	// into one slab. Each hostname's points are a sorted, merged window of it.
	rows := 0
	for _, z := range data {
		rows += len(z.rows)
	}
	accepted := make([]hostPoint, 0, rows)
	lastScope, lastHost, last := -1, "", int32(-1)
	forEachScopedRow(scopes, owners, data, from, to, func(owner ownership, zone zoneData, r Row) {
		d := domainOf[owner.scope]
		if !t.nodes[d].covered {
			return
		}
		h := last
		if owner.scope != lastScope || r.Host != lastHost || last < 0 {
			h = t.host(d, r.Host)
			lastScope, lastHost, last = owner.scope, r.Host, h
		} else {
			// Same hostname as the previous row: refresh the copied state as
			// host() would, without the map lookup.
			hn, dn := &t.nodes[h], &t.nodes[d]
			hn.State, hn.Reason, hn.RetryAt, hn.cacheKnown, hn.covered, hn.UpdatedAt = dn.State, dn.Reason, dn.RetryAt, dn.cacheKnown, dn.covered, dn.UpdatedAt
		}
		if h < 0 {
			return
		}
		p := counts{r.Requests, r.Bytes, r.ClientErrors, r.ServerErrors, r.CacheServed, r.Estimated, zone.cacheAvailable && r.CacheAvailable}
		accepted = append(accepted, hostPoint{h, int32(r.Start.Sub(from) / w.bucket), p})
	})
	nodes := t.nodes
	offsets := make([]int32, len(nodes)+1)
	for _, a := range accepted {
		offsets[a.node+1]++
	}
	for k := 1; k < len(offsets); k++ {
		offsets[k] += offsets[k-1]
	}
	hostSlab := make([]pointAt, len(accepted))
	fill := slices.Clone(offsets[:len(nodes)])
	for _, a := range accepted {
		hostSlab[fill[a.node]] = pointAt{a.i, a.c}
		fill[a.node]++
	}
	accepted = nil
	for k := range nodes {
		seg := hostSlab[offsets[k]:offsets[k+1]]
		if len(seg) == 0 {
			continue
		}
		// Rows usually arrive in time order. Equal buckets are added, which
		// doesn't depend on their order, so an unstable sort is enough.
		if byIndex := func(a, b pointAt) int { return int(a.i - b.i) }; !slices.IsSortedFunc(seg, byIndex) {
			slices.SortFunc(seg, byIndex)
		}
		m := 0
		for _, p := range seg {
			if m > 0 && seg[m-1].i == p.i {
				seg[m-1].c.add(p.c)
				continue
			}
			seg[m] = p
			m++
		}
		nodes[k].points = seg[:m:m]
	}
	for k := range nodes {
		if nodes[k].Kind == "host" {
			nodes[k].summarize()
		}
	}

	// Children of each node in creation order, as one flat index.
	childStart := make([]int32, len(nodes)+1)
	for k := 1; k < len(nodes); k++ {
		childStart[nodes[k].parent+1]++
	}
	for k := 1; k < len(childStart); k++ {
		childStart[k] += childStart[k-1]
	}
	children := make([]int32, len(nodes)-1)
	fill = slices.Clone(childStart[:len(nodes)])
	for k := 1; k < len(nodes); k++ {
		p := nodes[k].parent
		children[fill[p]] = int32(k)
		fill[p]++
	}
	kids := func(k int32) []int32 { return children[childStart[k]:childStart[k+1]] }

	acc, seen := make([]counts, buckets), make([]bool, buckets)
	slab := make([]pointAt, 0, (1+len(t.profiles)+len(t.domains))*buckets)
	for k := range nodes {
		if nodes[k].Kind == "domain" {
			slab, nodes[k].points = merge(slab, acc, seen, nodes, kids(int32(k)))
			nodes[k].summarize()
		}
	}
	rollup := func(k int32) {
		b := &nodes[k]
		b.cacheKnown = true
		var someStale, someLoading, someUnavailable bool
		for _, id := range kids(k) {
			c := &nodes[id]
			if c.covered {
				b.covered = true
				b.cacheKnown = b.cacheKnown && c.cacheKnown
			}
			if c.UpdatedAt != nil && (b.UpdatedAt == nil || c.UpdatedAt.Before(*b.UpdatedAt)) {
				b.UpdatedAt = c.UpdatedAt
			}
			someStale = someStale || c.State == "stale"
			someLoading = someLoading || c.State == "loading"
			someUnavailable = someUnavailable || c.State == "unavailable"
			b.Partial = b.Partial || c.Partial
			if b.Reason == "" && c.Reason != "" {
				b.Reason, b.RetryAt = c.Reason, c.RetryAt
			}
		}
		slab, b.points = merge(slab, acc, seen, nodes, kids(k))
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
	for _, p := range kids(0) {
		rollup(p)
	}
	rollup(0)

	// IDs: every ID extends its parent's, so all of them are substrings of
	// one string written in creation order.
	size := 0
	idLen := make([]int, len(nodes))
	idLen[0] = len("all")
	for k := 1; k < len(nodes); k++ {
		n := &nodes[k]
		switch n.Kind {
		case "profile":
			idLen[k] = len("profile/") + len(n.name)
		case "domain":
			idLen[k] = idLen[n.parent] + len("/domain/") + len(n.name)
		default:
			idLen[k] = idLen[n.parent] + len("/host/") + len(n.name)
		}
		size += idLen[k]
	}
	var ids strings.Builder
	ids.Grow(size)
	for k := 1; k < len(nodes); k++ {
		n := &nodes[k]
		start := ids.Len()
		switch n.Kind {
		case "profile":
			ids.WriteString("profile/")
		case "domain":
			ids.WriteString(nodes[n.parent].ID)
			ids.WriteString("/domain/")
		default:
			ids.WriteString(nodes[n.parent].ID)
			ids.WriteString("/host/")
		}
		ids.WriteString(n.name)
		n.ID = ids.String()[start:]
		n.ParentID = nodes[n.parent].ID
	}

	v := &View{from: from, w: w, nodes: make(map[string]series, len(nodes)), rates: rates}
	if w.key == "1h" {
		v.rates = make(map[string]counts, len(nodes))
	}
	buf := make([]byte, 0, 64+len(nodes)*(260+len(nodes[len(nodes)-1].ID)))
	buf = append(buf, `{"nodes":[`...)
	var err error
	var visit func(int32)
	visit = func(k int32) {
		n := &nodes[k]
		if w.key == "1h" {
			v.rates[n.ID], _ = n.at(buckets - 1)
		}
		rate := v.rates[n.ID]
		n.RequestsPerMin = rate.requests
		n.Mbps = float64(rate.bytes) * 8 / 60 / 1e6
		if k != 0 {
			buf = append(buf, ',')
		}
		if buf, err = appendNodeJSON(buf, &n.node); err != nil {
			return
		}
		entry := n.series
		entry.cacheKnown = n.CacheServed != nil
		v.nodes[n.ID] = entry
		c := kids(k)
		slices.SortFunc(c, func(a, b int32) int { return strings.Compare(nodes[a].ID, nodes[b].ID) })
		for _, c := range c {
			if err == nil {
				visit(c)
			}
		}
	}
	visit(0)
	if err != nil {
		return nil
	}
	v.Tree = append(buf, "]}"...)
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
		return "ok", z.note, z.cacheAvailable, true, &z.updated
	}
}

// forEachScopedRow performs the ownership/window intersection before callers
// roll records up. Old data can never bypass the newest ownership snapshot.
func forEachScopedRow(scopes []Scope, owners hostOwners, data map[string]zoneData, from, to time.Time, accepted func(ownership, zoneData, Row)) {
	for id, z := range data {
		// Rows usually arrive grouped by hostname, so the hostname check and
		// owner lookup are reused while the hostname repeats.
		var last string
		var owner ownership
		ok, seen := false, false
		for _, r := range z.rows {
			if r.Start.Before(from) || !r.Start.Before(to) {
				continue
			}
			if !seen || r.Host != last {
				last, seen = r.Host, true
				owner, ok = ownership{}, false
				if validHost(r.Host) {
					owner, ok = owners.match(r.Host)
				}
			}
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
