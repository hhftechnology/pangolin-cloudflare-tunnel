package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/profiles"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

// ProfileView is the only serializable form returned to the dashboard.
type ProfileView struct {
	ID                string          `json:"id"`
	Label             string          `json:"label"`
	AccountID         string          `json:"accountId"`
	TunnelID          string          `json:"tunnelId"`
	Zones             []profiles.Zone `json:"zones"`
	AccessTeam        string          `json:"accessTeam,omitempty"`
	HasToken          bool            `json:"hasToken"`
	HasAccessToken    bool            `json:"hasAccessToken"`
	HasAnalyticsToken bool            `json:"hasAnalyticsToken"`
	Active            bool            `json:"active"`
	Legacy            bool            `json:"legacy,omitempty"`
}

func ProfileInfo(p profiles.Profile) ProfileView {
	return ProfileView{ID: p.ID, Label: p.Label, AccountID: p.AccountID, TunnelID: p.TunnelID,
		Zones: p.Zones, AccessTeam: p.AccessTeam, HasToken: p.Token != "", HasAccessToken: p.AccessToken != "", HasAnalyticsToken: p.AnalyticsToken != "", Active: p.Active}
}

// ProfileEdit never allows a credential to be read back. A blank token keeps
// the existing value. Replacing Access requires both a team and a token.
type ProfileEdit struct {
	Label          string `json:"label"`
	Token          string `json:"token"`
	AccessTeam     string `json:"accessTeam"`
	AccessToken    string `json:"accessToken"`
	AnalyticsToken string `json:"analyticsToken"`
}

type ProfileScope struct {
	Config *config.Config
	Store  *store.Store
	Engine Engine
	Active bool
}

// ProfileDirectory owns the lifecycle and separately scoped stores/engines.
type ProfileDirectory interface {
	List() []ProfileView
	Create(profiles.Profile) (ProfileView, error)
	Update(string, ProfileEdit) (ProfileView, error)
	SetActive(context.Context, string, bool) (ProfileView, error)
	With(string, func(ProfileScope)) bool
}

func (s *Server) listProfiles(w http.ResponseWriter, _ *http.Request) {
	rows := []ProfileView{}
	if s.opt.Profiles != nil {
		if configured := s.opt.Profiles.List(); configured != nil {
			rows = configured
		}
	} else if s.opt.Config.CloudflareTunnelID != "" {
		zones := make([]profiles.Zone, 0, len(s.opt.Config.Zones))
		for _, z := range s.opt.Config.Zones {
			zones = append(zones, profiles.Zone{ID: z.ID, Domain: z.Domain})
		}
		rows = append(rows, ProfileView{ID: "default", Label: "Environment tunnel", AccountID: s.opt.Config.CloudflareAccountID,
			TunnelID: s.opt.Config.CloudflareTunnelID, Zones: zones, HasToken: s.opt.Config.CloudflareToken != "",
			AccessTeam: s.opt.Config.AccessTeam, HasAccessToken: s.opt.Config.AccessToken != "", HasAnalyticsToken: s.opt.Config.AnalyticsToken != "", Active: true, Legacy: true})
	}
	writeJSON(w, http.StatusOK, struct {
		Enabled  bool          `json:"enabled"`
		Profiles []ProfileView `json:"profiles"`
	}{s.opt.Profiles != nil, rows})
}

func (s *Server) profileWriteAllowed(w http.ResponseWriter, r *http.Request) bool {
	if s.opt.Profiles == nil || s.opt.Config.Dashboard.Auth != config.AuthPassword {
		writeError(w, http.StatusForbidden, "encrypted tunnel profile editing is not enabled")
		return false
	}
	if r.Header.Get("Origin") == "" {
		writeError(w, http.StatusForbidden, "a same-origin dashboard request is required")
		return false
	}
	return true
}

func (s *Server) createProfile(w http.ResponseWriter, r *http.Request) {
	if !s.profileWriteAllowed(w, r) {
		return
	}
	var in struct {
		Label          string          `json:"label"`
		AccountID      string          `json:"accountId"`
		TunnelID       string          `json:"tunnelId"`
		Zones          []profiles.Zone `json:"zones"`
		Token          string          `json:"token"`
		AccessTeam     string          `json:"accessTeam"`
		AccessToken    string          `json:"accessToken"`
		AnalyticsToken string          `json:"analyticsToken"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	row, err := s.opt.Profiles.Create(profiles.Profile{Label: in.Label, AccountID: in.AccountID, TunnelID: in.TunnelID,
		Zones: in.Zones, Token: in.Token, AccessTeam: in.AccessTeam, AccessToken: in.AccessToken, AnalyticsToken: in.AnalyticsToken})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, row)
}

func (s *Server) updateProfile(w http.ResponseWriter, r *http.Request) {
	if !s.profileWriteAllowed(w, r) {
		return
	}
	var in ProfileEdit
	if !readJSON(w, r, &in) {
		return
	}
	row, err := s.opt.Profiles.Update(r.PathValue("id"), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, row)
}

func (s *Server) activateProfile(w http.ResponseWriter, r *http.Request) {
	s.changeProfileActive(w, r, true)
}

func (s *Server) deactivateProfile(w http.ResponseWriter, r *http.Request) {
	s.changeProfileActive(w, r, false)
}

func (s *Server) changeProfileActive(w http.ResponseWriter, r *http.Request, active bool) {
	if !s.profileWriteAllowed(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 75*time.Second)
	defer cancel()
	row, err := s.opt.Profiles.SetActive(ctx, r.PathValue("id"), active)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, row)
}

// Scoped endpoints share the operator's session but never share route
// journals, Access review tokens or engine state between profiles.
func isProfileEndpoint(path string) bool {
	return path == "/api/state" || path == "/api/plan" || path == "/api/sync" || path == "/api/pause" ||
		path == "/api/rules" || path == "/api/hostname-defaults" || strings.HasPrefix(path, "/api/rules/") ||
		strings.HasPrefix(path, "/api/hosts/") || strings.HasPrefix(path, "/api/access/")
}

func (s *Server) serveProfile(w http.ResponseWriter, r *http.Request) bool {
	id := r.Header.Get("X-PCT-Profile")
	if !isProfileEndpoint(r.URL.Path) || id == "" || id == "default" {
		return false
	}
	if _, ok := s.auth.csrfFor(r); !ok {
		writeError(w, http.StatusUnauthorized, "sign in to continue")
		return true
	}
	if len(id) > 64 || s.opt.Profiles == nil {
		writeError(w, http.StatusNotFound, "tunnel profile not found")
		return true
	}
	found := s.opt.Profiles.With(id, func(scope ProfileScope) {
		if !scope.Active && r.Method != http.MethodGet {
			writeError(w, http.StatusConflict, "activate this tunnel before changing its services")
			return
		}
		s.profileMu.Lock()
		child := s.profileHandlers[id]
		if child == nil || child.opt.Engine != scope.Engine {
			child = New(Options{Config: scope.Config, Engine: scope.Engine, Store: scope.Store,
				Log: s.opt.Log, UI: s.opt.UI, Version: s.opt.Version, Now: s.opt.Now})
			child.auth = s.auth
			s.profileHandlers[id] = child
		}
		s.profileMu.Unlock()
		child.mux.ServeHTTP(w, r)
	})
	if !found {
		writeError(w, http.StatusNotFound, "tunnel profile not found")
	}
	return true
}
