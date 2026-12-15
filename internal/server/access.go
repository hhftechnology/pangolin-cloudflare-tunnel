package server

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

type accessEngine interface {
	AccessAvailable() bool
	AccessPolicies(context.Context) ([]cloudflare.AllowPolicy, error)
	PreviewAccess(context.Context, string, string, string) (store.AccessEnrollment, cloudflare.AllowPolicy, error)
	ApplyAccess(context.Context, store.AccessEnrollment) error
}

type accessReviews struct {
	mu   sync.Mutex
	open map[string]accessReview
}
type accessReview struct {
	preview store.AccessEnrollment
	session string
	until   time.Time
}

const accessReviewTTL = 3 * time.Minute

func (r *accessReviews) add(v accessReview, now time.Time) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.open == nil {
		r.open = make(map[string]accessReview)
	}
	for id, candidate := range r.open {
		if !now.Before(candidate.until) || tokensEqual(candidate.session, v.session) {
			delete(r.open, id)
		}
	}
	if len(r.open) >= 64 {
		return "", false
	}
	id := rand.Text()
	r.open[id] = v
	return id, true
}
func (r *accessReviews) take(id, session string, now time.Time) (store.AccessEnrollment, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.open[id]
	if !ok || id == "" || !tokensEqual(v.session, session) || !now.Before(v.until) {
		return store.AccessEnrollment{}, false
	}
	delete(r.open, id)
	return v.preview, true
}

func (s *Server) accessEngine() accessEngine {
	e, ok := s.opt.Engine.(accessEngine)
	if !ok || s.opt.Config.Dashboard.Auth != config.AuthPassword || s.opt.Config.Dashboard.Password == "" ||
		s.opt.Config.DryRun || !e.AccessAvailable() {
		return nil
	}
	return e
}

func (s *Server) accessPolicies(w http.ResponseWriter, r *http.Request) {
	e := s.accessEngine()
	if e == nil {
		writeError(w, http.StatusForbidden, "Cloudflare Access setup is not enabled")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	p, err := e.AccessPolicies(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) accessPreview(w http.ResponseWriter, r *http.Request) {
	e := s.accessEngine()
	if e == nil || r.Header.Get("Origin") == "" {
		writeError(w, http.StatusForbidden, "a signed-in dashboard session is required to review Access")
		return
	}
	var in struct {
		Hostname      string                   `json:"hostname"`
		Service       string                   `json:"service"`
		PolicyID      string                   `json:"policyId"`
		OriginOptions cloudflare.OriginOptions `json:"originOptions"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Hostname = config.NormalizeHost(strings.TrimSpace(in.Hostname))
	in.Service = strings.TrimSpace(in.Service)
	if !config.ValidPublicName(in.Hostname) || strings.Contains(in.Hostname, "*") || len(in.PolicyID) > 128 ||
		validService(in.Service) != nil || (!strings.HasPrefix(in.Service, "https://") && !strings.HasPrefix(in.Service, "http://")) {
		writeError(w, http.StatusBadRequest, "choose a new exact hostname and an HTTP(S) origin")
		return
	}
	if err := validOriginOptions(in.OriginOptions); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	var v store.AccessEnrollment
	var p cloudflare.AllowPolicy
	var err error
	s.opt.Engine.Exclusive(func() {
		if advanced, ok := e.(interface {
			PreviewAccessWithOrigin(context.Context, string, string, string, cloudflare.OriginOptions) (store.AccessEnrollment, cloudflare.AllowPolicy, error)
		}); ok {
			v, p, err = advanced.PreviewAccessWithOrigin(ctx, in.Hostname, in.Service, in.PolicyID, in.OriginOptions)
		} else if in.OriginOptions.Empty() {
			v, p, err = e.PreviewAccess(ctx, in.Hostname, in.Service, in.PolicyID)
		} else {
			err = errors.New("protected origin customization is not supported by this engine")
		}
	})
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	now := s.opt.Now()
	session, _ := s.auth.csrfFor(r) // private middleware already authenticated the session
	reviewID, ok := s.accessReviews.add(accessReview{v, session, now.Add(accessReviewTTL)}, now)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "too many Access previews are open; try again shortly")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		ID          string    `json:"id"`
		Hostname    string    `json:"hostname"`
		Service     string    `json:"service"`
		Policy      string    `json:"policy"`
		Expires     time.Time `json:"expires"`
		TunedOrigin bool      `json:"tunedOrigin,omitempty"`
	}{reviewID, v.Hostname, v.Service, p.Name, now.Add(accessReviewTTL), v.BaseOriginJSON != ""})
}

func (s *Server) accessApply(w http.ResponseWriter, r *http.Request) {
	e := s.accessEngine()
	if e == nil || r.Header.Get("Origin") == "" {
		writeError(w, http.StatusForbidden, "a signed-in dashboard session is required to apply Access")
		return
	}
	var in struct {
		ReviewID string `json:"reviewId"`
		Confirm  bool   `json:"confirm"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	session, _ := s.auth.csrfFor(r)
	if !in.Confirm {
		writeError(w, http.StatusBadRequest, "confirm the reviewed Cloudflare Access change")
		return
	}
	v, ok := s.accessReviews.take(in.ReviewID, session, s.opt.Now())
	if !ok {
		writeError(w, http.StatusConflict, "the Access preview expired or changed; review again")
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), syncTimeout)
	defer cancel()
	var err error
	s.opt.Engine.Exclusive(func() { err = e.ApplyAccess(ctx, v) })
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, reconcile.ErrPaused) {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Hostname string `json:"hostname"`
		Status   string `json:"status"`
	}{v.Hostname, "access_and_publication_verified"})
}

func reservedByAccess(s *store.State, host string) bool {
	for name := range s.Access {
		if cloudflare.AccessOverlap(host, name) || cloudflare.AccessOverlap(name, host) {
			return true
		}
	}
	return false
}
