package traffic

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Provider is the read-only Cloudflare analytics surface used by the collector.
type Provider interface {
	Settings(context.Context, string, string) (Limits, error)
	Fetch(context.Context, string, []QuerySpec) (map[string]ZoneRows, error)
}

const (
	demandTTL          = 10 * time.Minute
	settingsTTL        = 24 * time.Hour
	budgetPeriod       = 5 * time.Minute
	requestBudget      = 200
	maxPointsPerWindow = 65536
	maxPointsPerZone   = 8192
	maxZonesInBatch    = 10
	maxQueriesPerZone  = 32
)

type zoneData struct {
	rows           []Row
	keys           map[[32]byte]bool
	cacheAvailable bool
	updated        time.Time
	reason         string
	// retryAt is when a rate-limited zone may be read again; zero otherwise.
	retryAt time.Time
	note    string // why fresh data covers only part of the window
}

// reasonRateLimited is the reason a zone shows while its read tokens wait out
// Cloudflare's rate limit or this dashboard's own query budget.
const reasonRateLimited = "Cloudflare analytics rate limited"

func (z zoneData) allows(token string) bool { return z.keys[sha256.Sum256([]byte(token))] }

type budget struct {
	since, until time.Time
	count        int
}

type cachedLimits struct {
	limits  Limits
	expires time.Time
}
type cooldown struct {
	until   time.Time
	strikes int
}

type snapshot struct{ views map[string]*View }

// Collector owns query state in its single Run loop. Handlers share only its
// published snapshot. The small budget/settings lock coordinates the workers.
type Collector struct {
	provider     Provider
	scopes       func() []Scope
	now          func() time.Time
	current      atomic.Pointer[snapshot]
	wake         chan struct{}
	lastDemand   atomic.Pointer[time.Time]
	pubMu        sync.Mutex
	revision     uint64
	seenRevision uint64
	budgetMu     sync.Mutex
	budgets      map[[32]byte]budget
	settings     map[string]cachedLimits
	cooldowns    map[string]cooldown
	results      map[string]map[string]zoneData
	due          map[string]time.Time
	// retryPause is the wait before the one retry of a read that failed with
	// a network error or a Cloudflare server error.
	retryPause time.Duration
}

func New(provider Provider, scopes func() []Scope) *Collector {
	return &Collector{provider: provider, scopes: scopes, now: time.Now, retryPause: time.Second, wake: make(chan struct{}, 1), budgets: make(map[[32]byte]budget), settings: make(map[string]cachedLimits), cooldowns: make(map[string]cooldown), results: make(map[string]map[string]zoneData), due: make(map[string]time.Time)}
}

func (c *Collector) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Demand marks an authenticated Traffic tab view without waiting on the provider.
func (c *Collector) Demand() {
	now := c.now()
	prior := c.lastDemand.Swap(&now)
	if prior == nil || now.Sub(*prior) >= demandTTL {
		c.signal()
	}
}

func (c *Collector) demanded(now time.Time) bool {
	last := c.lastDemand.Load()
	return last != nil && now.Sub(*last) < demandTTL
}

// Invalidate drops every view at once when profile scopes or ownership change.
// It does not call the scope reader, which may hold the caller's lock.
func (c *Collector) Invalidate() {
	c.pubMu.Lock()
	c.revision++
	c.current.Store(nil)
	c.pubMu.Unlock()
	if c.demanded(c.now()) {
		c.signal()
	}
}

func (c *Collector) View(key string) *View {
	if p := c.current.Load(); p != nil {
		return p.views[key]
	}
	return nil
}

func (c *Collector) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
			c.refresh(ctx)
		case <-t.C:
			c.refresh(ctx)
		}
	}
}

func (c *Collector) refresh(ctx context.Context) {
	now := c.now()
	if ctx.Err() != nil || !c.demanded(now) {
		return
	}
	c.pubMu.Lock()
	version := c.revision
	c.pubMu.Unlock()
	if c.seenRevision != version {
		clear(c.due)
		c.seenRevision = version
	}
	scopes := orderedScopes(c.scopes())
	jobs := zonesFor(scopes)
	// Keep only results for scopes that can still use their previous zone
	// credentials. Published views always rematch rows to current ownership.
	c.trim(now, jobs)
	if c.current.Load() == nil {
		c.publish(scopes, now, version)
	}
	for _, w := range windows {
		if ctx.Err() != nil || !c.demanded(c.now()) {
			break
		}
		if c.now().Before(c.due[w.key]) {
			continue
		}
		c.due[w.key] = c.now().Add(w.refresh)
		// Guard a full refresh independently of per-query transport deadlines.
		step, cancel := context.WithTimeout(ctx, min(w.refresh, 45*time.Second))
		current := c.refreshWindow(step, now, w, jobs, c.results[w.key])
		cancel()
		c.results[w.key] = current
		c.publish(scopes, c.now(), version)
	}
}

func (c *Collector) publish(scopes []Scope, now time.Time, version uint64) {
	c.pubMu.Lock()
	if c.revision != version {
		c.pubMu.Unlock()
		return
	}
	c.pubMu.Unlock()
	s := &snapshot{views: make(map[string]*View, len(windows))}
	var rates map[string]counts
	owners := newOwners(scopes)
	for _, w := range windows {
		v := buildView(scopes, owners, c.results[w.key], w, now, rates)
		if v == nil {
			return
		}
		s.views[w.key] = v
		if w.key == "1h" {
			rates = v.rates
		}
	}
	c.pubMu.Lock()
	defer c.pubMu.Unlock()
	if c.revision == version {
		c.current.Store(s)
	}
}

type zoneWork struct {
	id          string
	tokens      []string
	exact, wild []string
	keys        map[[32]byte]bool
}

func zonesFor(scopes []Scope) []zoneWork {
	owners := newOwners(scopes)
	m := make(map[string]*zoneWork)
	for _, s := range scopes {
		if s.Token == "" || s.ZoneID == "" || s.Reason != "" {
			continue
		}
		z := m[s.ZoneID]
		if z == nil {
			z = &zoneWork{id: s.ZoneID, keys: make(map[[32]byte]bool)}
			m[s.ZoneID] = z
		}
		k := sha256.Sum256([]byte(s.Token))
		if !z.keys[k] {
			z.tokens = append(z.tokens, s.Token)
			z.keys[k] = true
		}
	}
	for host, o := range owners.exact {
		s := scopes[o.scope]
		if z := m[s.ZoneID]; s.Token != "" && s.Reason == "" && z != nil {
			z.exact = append(z.exact, host)
		}
	}
	for _, o := range owners.wild {
		s := scopes[o.scope]
		if z := m[s.ZoneID]; s.Token != "" && s.Reason == "" && z != nil {
			z.wild = append(z.wild, o.name)
		}
	}
	out := make([]zoneWork, 0, len(m))
	for _, z := range m {
		sort.Strings(z.exact)
		sort.Strings(z.wild)
		out = append(out, *z)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

func (c *Collector) trim(now time.Time, zones []zoneWork) {
	current := make(map[string]zoneWork, len(zones))
	active := make(map[[32]byte]bool)
	for _, z := range zones {
		current[z.id] = z
		for k := range z.keys {
			active[k] = true
		}
	}
	changed := false
	for _, byZone := range c.results {
		for id, x := range byZone {
			w, ok := current[id]
			if !ok {
				delete(byZone, id)
				changed = true
				continue
			}
			// A changed token set invalidates this zone's cached authorization.
			if len(x.keys) != len(w.keys) {
				delete(byZone, id)
				changed = true
				continue
			}
			for k := range x.keys {
				if !w.keys[k] {
					delete(byZone, id)
					changed = true
					break
				}
			}
		}
	}
	for _, z := range zones {
		if _, ok := c.results["1h"][z.id]; !ok {
			changed = true
			break
		}
	}
	if changed {
		clear(c.due)
	}
	c.budgetMu.Lock()
	defer c.budgetMu.Unlock()
	for id, b := range c.budgets {
		if !active[id] && !now.Before(b.until) && now.Sub(b.since) >= budgetPeriod {
			delete(c.budgets, id)
		}
	}
	for id, limit := range c.settings {
		if _, ok := current[id]; !ok || !now.Before(limit.expires) {
			delete(c.settings, id)
		}
	}
	for key := range c.cooldowns {
		_, id, _ := strings.Cut(key, "/")
		if _, ok := current[id]; !ok {
			delete(c.cooldowns, key)
		}
	}
}

// permit charges both settings and data queries, including every split/retry.
func (c *Collector) permit(token string) bool {
	k := sha256.Sum256([]byte(token))
	now := c.now()
	c.budgetMu.Lock()
	defer c.budgetMu.Unlock()
	b := c.budgets[k]
	if now.Before(b.until) {
		return false
	}
	if now.Sub(b.since) >= budgetPeriod {
		b.since = now
		b.count = 0
	}
	if b.count >= requestBudget {
		return false
	}
	b.count++
	c.budgets[k] = b
	return true
}

// retryAt reports when a rate-limited zone will next be read: once one of its
// tokens is out of Cloudflare's backoff and has budget left, and the zone's
// own cooldown has passed.
func (c *Collector) retryAt(key string, tokens []string, now time.Time) time.Time {
	c.budgetMu.Lock()
	defer c.budgetMu.Unlock()
	var at time.Time
	for _, token := range tokens {
		b := c.budgets[sha256.Sum256([]byte(token))]
		free := now
		if now.Before(b.until) {
			free = b.until
		}
		if b.count >= requestBudget && now.Sub(b.since) < budgetPeriod {
			free = maxTime(free, b.since.Add(budgetPeriod))
		}
		if at.IsZero() || free.Before(at) {
			at = free
		}
	}
	at = maxTime(at, c.cooldowns[key].until)
	if !at.After(now) {
		return time.Time{}
	}
	return at
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (c *Collector) rateLimited(token string, wait time.Duration) {
	k := sha256.Sum256([]byte(token))
	now := c.now()
	// Stable per-token jitter avoids pulling another dependency or exposing
	// credentials. Honor a longer provider Retry-After with an upper bound.
	wait = min(max(wait, 5*time.Minute+time.Duration(k[0]%31)*time.Second), 30*time.Minute)
	c.budgetMu.Lock()
	defer c.budgetMu.Unlock()
	b := c.budgets[k]
	b.until = now.Add(wait)
	c.budgets[k] = b
}

func (c *Collector) limits(ctx context.Context, z zoneWork, token string) (Limits, string) {
	c.budgetMu.Lock()
	cached, ok := c.settings[z.id]
	c.budgetMu.Unlock()
	if ok && c.now().Before(cached.expires) {
		return cached.limits, ""
	}
	if !c.permit(token) {
		return Limits{}, reasonRateLimited
	}
	got, err := c.provider.Settings(ctx, token, z.id)
	if ErrorKind(err) == ErrUnavailable && c.pauseBeforeRetry(ctx) && c.permit(token) {
		got, err = c.provider.Settings(ctx, token, z.id)
	}
	if err != nil {
		if ErrorKind(err) == ErrRateLimited {
			c.rateLimited(token, RetryAfter(err))
		}
		return Limits{}, failure(err)
	}
	if got.MaxPageSize < 2 || got.MaxDuration <= 0 || got.Retention <= 0 {
		return Limits{}, "Cloudflare analytics limits unavailable"
	}
	c.budgetMu.Lock()
	c.settings[z.id] = cachedLimits{got, c.now().Add(settingsTTL)}
	c.budgetMu.Unlock()
	return got, ""
}

type zonePlan struct {
	zone   zoneWork
	specs  []QuerySpec
	token  int
	rows   []Row
	cache  bool
	reason string
	note   string
}

func planQueries(z zoneWork, w windowSpec, now time.Time, limits Limits) (specs []QuerySpec, reason, note string) {
	from, to := w.bounds(now)
	if edge := now.Add(-limits.Retention); from.Before(edge) {
		// Clip a window that reaches past retention to the first whole
		// bucket Cloudflare still has, and say so; drop it only when none
		// of it is left.
		clipped := edge.Truncate(w.bucket)
		if clipped.Before(edge) {
			clipped = clipped.Add(w.bucket)
		}
		if !to.After(clipped) {
			return nil, "Requested window exceeds Cloudflare analytics retention", ""
		}
		from = clipped
		note = "Cloudflare keeps analytics for this zone for " + retentionText(limits.Retention) + ", so totals cover only that part of the window"
	}
	if limits.MaxDuration < w.bucket {
		return nil, "Cloudflare analytics window unavailable", ""
	}
	all := append(append([]string(nil), z.exact...), z.wild...)
	if len(all) == 0 {
		return nil, "", ""
	}
	capacity := min(limits.MaxPageSize, 4096)
	// Exact hostnames may yield one point per bucket; wildcard cardinality is
	// unknown. Keep patterns separate and detect provider truncation explicitly.
	timeBuckets := min(int(limits.MaxDuration/w.bucket), max(1, capacity/2))
	var out []QuerySpec
	for a := from; a.Before(to); {
		b := minTime(to, a.Add(time.Duration(timeBuckets)*w.bucket))
		bins := int(b.Sub(a) / w.bucket)
		per := max(1, (capacity-1)/max(1, bins))
		for i := 0; i < len(all); i += per {
			if len(out) >= maxQueriesPerZone {
				return nil, "Cloudflare analytics query limit reached", ""
			}
			chunk := all[i:min(i+per, len(all))]
			s := QuerySpec{ZoneID: z.id, From: a, To: b, Bucket: w.bucket, Limit: capacity}
			hasWild := false
			for _, host := range chunk {
				if len(host) > 2 && host[:2] == "*." {
					s.Wildcard = append(s.Wildcard, host)
					hasWild = true
				} else {
					s.Exact = append(s.Exact, host)
				}
			}
			if !hasWild {
				s.Limit = min(capacity, bins*len(chunk)+1)
			}
			out = append(out, s)
		}
		a = b
	}
	return out, "", note
}

func retentionText(d time.Duration) string {
	if d >= 48*time.Hour && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%d days", d/(24*time.Hour))
	}
	if d >= 2*time.Hour {
		return fmt.Sprintf("%d hours", d/time.Hour)
	}
	return d.String()
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func failure(err error) string {
	switch ErrorKind(err) {
	case ErrUnauthorized:
		return "Cloudflare refused this Analytics Read token"
	case ErrRateLimited:
		return reasonRateLimited
	case ErrTooComplex, ErrTruncated:
		return "Cloudflare analytics returned an incomplete dataset"
	case ErrUnknownField:
		return "Cloudflare analytics dataset unavailable"
	default:
		return "Cloudflare analytics unreachable"
	}
}

// runWorkers caps simultaneous provider calls, even for 16 distinct tokens.
func runWorkers[T any](ctx context.Context, work []T, run func(T)) {
	var wg sync.WaitGroup
	queue := make(chan T)
	for range min(4, len(work)) {
		wg.Go(func() {
			for task := range queue {
				run(task)
			}
		})
	}
	for _, task := range work {
		select {
		case <-ctx.Done():
			close(queue)
			wg.Wait()
			return
		case queue <- task:
		}
	}
	close(queue)
	wg.Wait()
}

func (c *Collector) refreshWindow(ctx context.Context, now time.Time, w windowSpec, zones []zoneWork, old map[string]zoneData) map[string]zoneData {
	plans := make([]*zonePlan, 0, len(zones))
	for _, z := range zones {
		plans = append(plans, &zonePlan{zone: z, cache: true, reason: "Cloudflare analytics unavailable"})
	}
	runWorkers(ctx, plans, func(p *zonePlan) {
		if len(p.zone.exact)+len(p.zone.wild) == 0 {
			p.reason = ""
			return
		}
		key := w.key + "/" + p.zone.id
		cd := c.cooldownFor(key)
		if now.Before(cd.until) {
			if previous, ok := old[p.zone.id]; ok {
				p.reason = previous.reason
			}
			if p.reason == "" {
				p.reason = "Cloudflare analytics temporarily unavailable"
			}
			return
		}
		for i, token := range p.zone.tokens {
			limits, reason := c.limits(ctx, p.zone, token)
			if reason != "" {
				p.reason = reason
				continue
			}
			p.token = i
			p.specs, p.reason, p.note = planQueries(p.zone, w, now, limits)
			break
		}
	})
	// Batch distinct zones that can use the same read token. More than one
	// slice for a zone goes in later rounds to preserve unique alias routing.
	var observed atomic.Uint64
	for ctx.Err() == nil {
		groups := make(map[string][]*zonePlan)
		for _, p := range plans {
			if p.reason == "" && len(p.specs) > 0 {
				token := p.zone.tokens[p.token]
				groups[token] = append(groups[token], p)
			}
		}
		if len(groups) == 0 {
			break
		}
		type batch struct {
			token string
			plans []*zonePlan
		}
		batches := make([]batch, 0, len(groups))
		for token, list := range groups {
			var joined []*zonePlan
			for _, p := range list {
				if c.cooldownFor(w.key+"/"+p.zone.id).strikes != 0 {
					// Do not keep a formerly failing zone grouped with healthy peers.
					batches = append(batches, batch{token, []*zonePlan{p}})
					continue
				}
				joined = append(joined, p)
			}
			for i := 0; i < len(joined); i += maxZonesInBatch {
				batches = append(batches, batch{token, joined[i:min(i+maxZonesInBatch, len(joined))]})
			}
		}
		runWorkers(ctx, batches, func(b batch) { split, retry := 4, 1; c.fetch(ctx, b.token, b.plans, &split, &retry, &observed) })
	}
	next := make(map[string]zoneData, len(plans))
	remaining := maxPointsPerWindow
	for _, p := range plans {
		if ctx.Err() != nil && len(p.specs) > 0 && p.reason == "" {
			p.reason = "Cloudflare analytics refresh timed out"
		}
		if p.reason == "" && len(p.rows) > remaining {
			p.reason = "Cloudflare analytics memory limit reached"
		}
		key := w.key + "/" + p.zone.id
		if p.reason != "" {
			prev, ok := old[p.zone.id]
			if !ok || len(prev.rows) > remaining {
				prev = zoneData{keys: p.zone.keys}
			}
			prev.reason, prev.retryAt = p.reason, time.Time{}
			remaining -= len(prev.rows)
			c.deferZone(key, now)
			if p.reason == reasonRateLimited {
				prev.retryAt = c.retryAt(key, p.zone.tokens, now)
			}
			next[p.zone.id] = prev
			continue
		}
		remaining -= len(p.rows)
		next[p.zone.id] = zoneData{rows: dedupeRows(p.rows), keys: p.zone.keys, cacheAvailable: p.cache, updated: now, note: p.note}
		c.budgetMu.Lock()
		delete(c.cooldowns, key)
		c.budgetMu.Unlock()
	}
	return next
}

func (c *Collector) cooldownFor(key string) cooldown {
	c.budgetMu.Lock()
	defer c.budgetMu.Unlock()
	return c.cooldowns[key]
}

func (c *Collector) deferZone(key string, now time.Time) {
	c.budgetMu.Lock()
	defer c.budgetMu.Unlock()
	x := c.cooldowns[key]
	if now.Before(x.until) {
		return
	}
	x.strikes = min(x.strikes+1, 6)
	x.until = now.Add(min(30*time.Minute, time.Minute<<uint(x.strikes-1)))
	c.cooldowns[key] = x
}

// pauseBeforeRetry waits retryPause and reports whether a retry may run.
func (c *Collector) pauseBeforeRetry(ctx context.Context) bool {
	if c.retryPause <= 0 || ctx.Err() != nil {
		return ctx.Err() == nil
	}
	t := time.NewTimer(c.retryPause)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// fetch reads one batch. A network or server error is retried once per batch
// before the batch is split; refusals, rate limits and bad queries are not.
func (c *Collector) fetch(ctx context.Context, token string, plans []*zonePlan, split, retry *int, observed *atomic.Uint64) {
	if ctx.Err() != nil {
		for _, p := range plans {
			p.reason = "Cloudflare analytics refresh timed out"
		}
		return
	}
	if !c.permit(token) {
		for _, p := range plans {
			p.reason = reasonRateLimited
		}
		return
	}
	specs := make([]QuerySpec, len(plans))
	withCache := false
	for i, p := range plans {
		specs[i] = p.specs[0]
		withCache = withCache || !specs[i].OmitCache
	}
	res, err := c.provider.Fetch(ctx, token, specs)
	if ErrorKind(err) == ErrUnavailable && *retry > 0 {
		*retry--
		if c.pauseBeforeRetry(ctx) {
			c.fetch(ctx, token, plans, split, retry, observed)
			return
		}
	}
	if err != nil {
		switch ErrorKind(err) {
		case ErrRateLimited:
			c.rateLimited(token, RetryAfter(err))
		case ErrUnknownCacheField:
			if withCache {
				for _, p := range plans {
					for i := range p.specs {
						p.specs[i].OmitCache = true
					}
					p.cache = false
				}
				c.fetch(ctx, token, plans, split, retry, observed)
				return
			}
		case ErrUnauthorized, ErrTooComplex, ErrUnavailable, ErrTruncated:
			if ErrorKind(err) == ErrUnauthorized {
				// Move shared zones with another eligible credential to the
				// next sweep, independently of this batch's split budget.
				remaining := make([]*zonePlan, 0, len(plans))
				for _, p := range plans {
					if p.token+1 < len(p.zone.tokens) {
						p.token++
					} else {
						remaining = append(remaining, p)
					}
				}
				plans = remaining
				if len(plans) == 0 {
					return
				}
			}
			if len(plans) > 1 && *split >= 2 {
				m := len(plans) / 2
				*split -= 2
				c.fetch(ctx, token, plans[:m], split, retry, observed)
				c.fetch(ctx, token, plans[m:], split, retry, observed)
				return
			}
			if (ErrorKind(err) == ErrTruncated || ErrorKind(err) == ErrTooComplex) && len(plans) == 1 {
				p := plans[0]
				s := p.specs[0]
				if s.To.Sub(s.From) > s.Bucket && len(p.specs) < maxQueriesPerZone {
					m := s.From.Add(time.Duration(int(s.To.Sub(s.From)/s.Bucket)/2) * s.Bucket)
					a, b := s, s
					a.To, b.From = m, m
					p.specs = append([]QuerySpec{a, b}, p.specs[1:]...)
					return
				}
			}
		}
		for _, p := range plans {
			p.reason = failure(err)
		}
		return
	}
	for _, p := range plans {
		part, ok := res[p.zone.id]
		if !ok {
			p.reason = "Cloudflare analytics returned an incomplete dataset"
			continue
		}
		if len(p.rows)+len(part.Rows) > maxPointsPerZone || observed.Add(uint64(len(part.Rows))) > maxPointsPerWindow {
			p.reason = "Cloudflare analytics memory limit reached"
			continue
		}
		p.rows = append(p.rows, part.Rows...)
		p.cache = p.cache && part.CacheAvailable
		p.specs = p.specs[1:]
	}
}

func dedupeRows(in []Row) []Row {
	type key struct {
		host  string
		start time.Time
	}
	seen := make(map[key]bool, len(in))
	out := in[:0]
	for _, r := range in {
		r.Host = canonicalName(r.Host)
		k := key{r.Host, r.Start.UTC()}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, r)
	}
	return out
}
