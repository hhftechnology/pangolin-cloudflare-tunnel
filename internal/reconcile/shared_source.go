package reconcile

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

// SharedSource coalesces simultaneous profile reads of one router source.
// It caches whole snapshots briefly, including errors, and never falls back
// to a previously successful snapshot after a read error.
type SharedSource struct {
	src    RouterSource
	window time.Duration
	now    func() time.Time

	mu      sync.Mutex
	done    chan struct{}
	expires time.Time
	routers []traefik.Router
	err     error
}

func NewSharedSource(src RouterSource, window time.Duration) *SharedSource {
	return &SharedSource{src: src, window: window, now: time.Now}
}

func (s *SharedSource) Routers(ctx context.Context) ([]traefik.Router, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		if s.now().Before(s.expires) {
			rows, err := cloneRouters(s.routers), s.err
			s.mu.Unlock()
			return rows, err
		}
		if done := s.done; done != nil {
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-done:
				continue
			}
		}
		s.done = make(chan struct{})
		s.mu.Unlock()

		rows, err := s.src.Routers(ctx)
		if err != nil {
			rows = nil
		}
		s.mu.Lock()
		// A caller canceling its own request must not poison the shared cache.
		if ctx.Err() == nil {
			s.routers, s.err = cloneRouters(rows), err
			s.expires = s.now().Add(s.window)
		}
		close(s.done)
		s.done = nil
		s.mu.Unlock()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return rows, err
	}
}

func cloneRouters(rows []traefik.Router) []traefik.Router {
	out := slices.Clone(rows)
	for i := range out {
		r := &out[i]
		r.EntryPoints = slices.Clone(r.EntryPoints)
		r.Middlewares = slices.Clone(r.Middlewares)
		if r.TLS != nil {
			copied := *r.TLS
			copied.Domains = slices.Clone(copied.Domains)
			for i := range copied.Domains {
				copied.Domains[i].SANs = slices.Clone(copied.Domains[i].SANs)
			}
			r.TLS = &copied
		}
	}
	return out
}
