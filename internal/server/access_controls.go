package server

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

const maxAccessBatch = 10

type accessControlEngine interface {
	accessEngine
	SetDefaultAccess(context.Context, string) error
	PreviewManagedAccess(context.Context, string, string) (store.AccessEnrollment, cloudflare.AllowPolicy, error)
	PreviewAccessRetirement(context.Context, string, string) (reconcile.AccessRetirement, error)
	ApplyAccessRetirement(context.Context, reconcile.AccessRetirement) error
}

type accessControlView struct {
	DefaultPolicyID string            `json:"defaultPolicyId,omitempty"`
	HostModes       map[string]string `json:"hostModes"`
}

func (s *Server) accessControl(w http.ResponseWriter, r *http.Request) accessControlEngine {
	e, ok := s.accessEngine().(accessControlEngine)
	if !ok || (r.Method != http.MethodGet && r.Header.Get("Origin") == "") {
		writeError(w, http.StatusForbidden, "configured Cloudflare Access and a signed-in dashboard session are required")
		return nil
	}
	return e
}

func (s *Server) writeAccessControls(w http.ResponseWriter) {
	st := s.opt.Store.Snapshot()
	writeJSON(w, http.StatusOK, accessControlView{DefaultPolicyID: st.AccessDefault.PolicyID, HostModes: st.AccessModes})
}

func (s *Server) accessControls(w http.ResponseWriter, r *http.Request) {
	if s.accessControl(w, r) != nil {
		s.writeAccessControls(w)
	}
}

func (s *Server) accessDefault(w http.ResponseWriter, r *http.Request) {
	e := s.accessControl(w, r)
	if e == nil {
		return
	}
	var in struct {
		PolicyID *string `json:"policyId"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.PolicyID == nil || len(*in.PolicyID) > 128 {
		writeError(w, http.StatusBadRequest, "choose an eligible profile policy or turn the default off")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var err error
	s.opt.Engine.Exclusive(func() {
		if err = ctx.Err(); err != nil {
			return
		}
		if s.opt.Store.Snapshot().Paused {
			err = reconcile.ErrPaused
			return
		}
		err = e.SetDefaultAccess(ctx, *in.PolicyID)
	})
	if err != nil {
		writeError(w, http.StatusConflict, safeAccessIssue(err))
		return
	}
	s.opt.Engine.Trigger(reconcile.TriggerSettings)
	s.writeAccessControls(w)
}

func (s *Server) accessExclusion(w http.ResponseWriter, r *http.Request) {
	if s.accessControl(w, r) == nil {
		return
	}
	var in struct {
		Hostname string `json:"hostname"`
		Excluded *bool  `json:"excluded"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name, ok := accessHost(in.Hostname)
	if _, inZone := s.opt.Config.ZoneFor(name); !ok || !inZone || in.Excluded == nil {
		writeError(w, http.StatusBadRequest, "choose an exact hostname in the selected tunnel profile")
		return
	}
	var okWrite bool
	s.opt.Engine.Exclusive(func() {
		if r.Context().Err() != nil {
			return
		}
		// Status takes its own state snapshot. Read it before entering the
		// Store.Update lock, while Exclusive keeps reconciliation stable.
		status := s.opt.Engine.Status()
		okWrite = s.update(w, func(st *store.State) error {
			enrollment, enrolled := st.Access[name]
			mode := st.AccessModes[name]
			if st.Paused {
				return accessConflict("resume syncing before changing Access settings")
			}
			if mode == "public" || mode == "unpublished" || enrollment.Retirement != "" {
				return accessConflict("a reviewed publication or removal cannot be cleared by an exclusion")
			}
			if *in.Excluded {
				if mode == "exclude" {
					return nil
				}
				// An exclusion on a never-published host must not let a pending
				// unsecured route escape the default Access gate.
				publicRoute := slices.Contains(st.Managed, name) && slices.ContainsFunc(status.Hosts, func(h reconcile.Host) bool {
					return h.Hostname == name && h.Status == reconcile.StatusPublished && h.Route == reconcile.RouteLive
				})
				if !(enrolled && enrollment.Published) && !publicRoute {
					return accessConflict("only a managed published or protected hostname may be excluded")
				}
				st.AccessModes[name] = "exclude"
			} else {
				delete(st.AccessModes, name)
			}
			return nil
		})
	})
	if okWrite {
		s.opt.Engine.Trigger(reconcile.TriggerSettings)
		s.writeAccessControls(w)
	}
}

func accessConflict(message string) error { return errors.Join(errConflict, errors.New(message)) }

func accessHost(raw string) (string, bool) {
	if len(raw) > 253 {
		return "", false
	}
	name := config.NormalizeHost(strings.TrimSpace(raw))
	return name, config.ValidPublicName(name) && !strings.Contains(name, "*")
}

type accessChangeTarget struct {
	host       string
	protect    store.AccessEnrollment
	retirement reconcile.AccessRetirement
}

type accessChangeReview struct {
	action  string
	session string
	until   time.Time
	targets []accessChangeTarget
}

// Each profile handler has its own bounded, single-use review store.
type accessChangeReviews struct {
	mu   sync.Mutex
	open map[string]accessChangeReview
}

func (r *accessChangeReviews) add(v accessChangeReview, now time.Time) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.open == nil {
		r.open = make(map[string]accessChangeReview)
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

func (r *accessChangeReviews) take(id, session, typed string, now time.Time) (accessChangeReview, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.open[id]
	if !ok || !tokensEqual(v.session, session) || !now.Before(v.until) {
		return accessChangeReview{}, false
	}
	if v.action == "make-public" && (len(v.targets) != 1 || typed != v.targets[0].host) {
		return accessChangeReview{}, false
	}
	delete(r.open, id)
	return v, true
}

type accessChangeInput struct {
	Action    string   `json:"action"`
	Hostname  string   `json:"hostname"`
	Hostnames []string `json:"hostnames"`
	PolicyID  string   `json:"policyId"`
}

func (in accessChangeInput) names() ([]string, bool) {
	list := in.Hostnames
	if len(in.PolicyID) > 128 {
		return nil, false
	}
	switch in.Action {
	case "bulk-protect":
		if in.Hostname != "" || len(list) == 0 || len(list) > maxAccessBatch {
			return nil, false
		}
	case "protect", "unpublish", "make-public":
		if len(list) != 0 || (in.Action != "protect" && in.PolicyID != "") {
			return nil, false
		}
		list = []string{in.Hostname}
	default:
		return nil, false
	}
	names := make([]string, 0, len(list))
	for _, raw := range list {
		name, ok := accessHost(raw)
		if !ok || slices.Contains(names, name) {
			return nil, false
		}
		names = append(names, name)
	}
	return names, true
}

type accessChangeEntry struct {
	Hostname string `json:"hostname"`
	Policy   string `json:"policy,omitempty"`
	Status   string `json:"status,omitempty"`
	Issue    string `json:"issue,omitempty"`
}

func (s *Server) accessChangePreview(w http.ResponseWriter, r *http.Request) {
	e := s.accessControl(w, r)
	if e == nil {
		return
	}
	var in accessChangeInput
	if !readJSON(w, r, &in) {
		return
	}
	names, ok := in.names()
	if !ok {
		writeError(w, http.StatusBadRequest, "choose unique exact hostnames and a supported Access action (at most 10 hosts per bulk review)")
		return
	}
	var out struct {
		ID      string              `json:"id,omitempty"`
		Action  string              `json:"action"`
		Entries []accessChangeEntry `json:"entries"`
		Expires *time.Time          `json:"expires,omitempty"`
	}
	out.Action = in.Action
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	var targets []accessChangeTarget
	s.opt.Engine.Exclusive(func() {
		for _, name := range names {
			entry := accessChangeEntry{Hostname: name}
			target := accessChangeTarget{host: name}
			var err error
			if ctx.Err() != nil {
				err = ctx.Err()
			} else if in.Action == "protect" || in.Action == "bulk-protect" {
				var policy cloudflare.AllowPolicy
				policyID := in.PolicyID
				defaultPolicy := s.opt.Store.Snapshot().AccessDefault
				if policyID == "" {
					policyID = defaultPolicy.PolicyID
				}
				target.protect, policy, err = e.PreviewManagedAccess(ctx, name, policyID)
				if err == nil && in.PolicyID == "" && target.protect.PolicyDigest != defaultPolicy.PolicyDigest {
					err = errors.New("profile default policy changed")
				}
				entry.Policy = policy.Name
			} else {
				target.retirement, err = e.PreviewAccessRetirement(ctx, name, in.Action)
			}
			if err != nil {
				entry.Issue = safeAccessIssue(err)
			} else {
				targets = append(targets, target)
			}
			out.Entries = append(out.Entries, entry)
		}
	})
	if len(targets) > 0 {
		now := s.opt.Now()
		expires := now.Add(accessReviewTTL)
		session, _ := s.auth.csrfFor(r)
		id, ok := s.accessChanges.add(accessChangeReview{in.Action, session, expires, targets}, now)
		if !ok {
			writeError(w, http.StatusTooManyRequests, "too many Access previews are open")
			return
		}
		out.ID, out.Expires = id, &expires
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) accessChangeApply(w http.ResponseWriter, r *http.Request) {
	e := s.accessControl(w, r)
	if e == nil {
		return
	}
	var in struct {
		ID              string `json:"reviewId"`
		Confirm         bool   `json:"confirm"`
		ConfirmHostname string `json:"confirmHostname"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !in.Confirm || in.ID == "" || len(in.ID) > 64 || len(in.ConfirmHostname) > 253 {
		writeError(w, http.StatusBadRequest, "confirm the exact reviewed Cloudflare Access change")
		return
	}
	session, _ := s.auth.csrfFor(r)
	review, valid := s.accessChanges.take(in.ID, session, in.ConfirmHostname, s.opt.Now())
	if !valid {
		writeError(w, http.StatusConflict, "the review expired, changed, or did not match the typed hostname")
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), syncTimeout)
	defer cancel()
	run := store.Run{ID: store.NewID(), Trigger: "access", StartedAt: s.opt.Now().UTC()}
	entries := make([]accessChangeEntry, 0, len(review.targets))
	success := 0
	s.opt.Engine.Exclusive(func() {
		for _, target := range review.targets {
			item := accessChangeEntry{Hostname: target.host, Status: "success"}
			detail := "Verified Access promotion"
			var err error
			switch {
			case ctx.Err() != nil:
				err = ctx.Err()
			case !s.opt.Now().Before(review.until):
				err = context.DeadlineExceeded
			case review.action == "protect" || review.action == "bulk-protect":
				err = e.ApplyAccess(ctx, target.protect)
			default:
				err = e.ApplyAccessRetirement(ctx, target.retirement)
				detail = "Hostname unpublished and owned Access removed"
				if review.action == "make-public" {
					detail = "Public publication queued; reachability not yet verified"
				}
			}
			if err != nil {
				item.Status, item.Issue, detail = "failed", safeAccessIssue(err), ""
			} else {
				success++
			}
			run.Operations = append(run.Operations, store.Operation{
				Kind: "access", Action: review.action, Target: target.host,
				Result: item.Status, Detail: detail, Error: item.Issue,
			})
			entries = append(entries, item)
		}
		run.FinishedAt = s.opt.Now().UTC()
		run.Result = "success"
		if success == 0 {
			run.Result = "failed"
		} else if success < len(entries) {
			run.Result = "partial"
		}
		if err := s.opt.Store.AddRun(run); err != nil {
			s.opt.Log.Error("could not save Cloudflare Access operation history")
		}
	})
	s.opt.Engine.Trigger(reconcile.TriggerSettings)
	writeJSON(w, http.StatusOK, struct {
		Entries []accessChangeEntry `json:"entries"`
	}{entries})
}

// Do not serialize arbitrary upstream responses, URLs, or credential errors.
func safeAccessIssue(err error) string {
	if errors.Is(err, reconcile.ErrPaused) {
		return "Syncing is paused. Resume it before changing Access."
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "Verification did not finish. Review this hostname again."
	}
	var api *cloudflare.APIError
	if errors.As(err, &api) {
		switch api.Status {
		case 401, 403:
			return "Cloudflare refused the request. Check this profile’s Access permissions."
		case 429:
			return "Cloudflare rate limited the request. Wait and preview again."
		}
	}
	return "The host’s ownership, route, or Access policy could not be verified. Review the current settings and retry."
}
