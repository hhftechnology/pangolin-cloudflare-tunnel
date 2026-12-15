// Package store keeps the settings made in the dashboard and the recent sync
// history in one JSON file. Writes are atomic, so a crash never leaves a
// half-written file behind.
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
)

// FileName is the state file's name inside the data directory.
const FileName = "state.json"

// MaxHistory is how many sync runs are kept.
const MaxHistory = 50

// HostOverride changes how one hostname from Traefik is published.
type HostOverride struct {
	Disabled      bool                     `json:"disabled,omitempty"`
	NoTLSVerify   *bool                    `json:"noTLSVerify,omitempty"`
	HTTP2Origin   bool                     `json:"http2Origin,omitempty"`
	OriginOptions cloudflare.OriginOptions `json:"originOptions,omitzero"`
}

// Empty reports whether the override changes nothing.
func (o HostOverride) Empty() bool {
	return !o.Disabled && o.NoTLSVerify == nil && !o.HTTP2Origin && o.OriginOptions.Empty()
}

// Rule is a hostname added in the dashboard that Traefik does not know about.
type Rule struct {
	ID            string                   `json:"id"`
	Hostname      string                   `json:"hostname"`
	Service       string                   `json:"service"`
	NoTLSVerify   bool                     `json:"noTLSVerify,omitempty"`
	HTTP2Origin   bool                     `json:"http2Origin,omitempty"`
	Disabled      bool                     `json:"disabled,omitempty"`
	CreatedAt     time.Time                `json:"createdAt"`
	Path          string                   `json:"path,omitempty"`
	OriginOptions cloudflare.OriginOptions `json:"originOptions,omitzero"`
}

// AccessDefault holds the reviewed reusable Allow policy for this profile.
// An empty policy disables new automatic enrollments, not existing protection.
type AccessDefault struct {
	PolicyID     string `json:"policyId,omitempty"`
	PolicyDigest string `json:"policyDigest,omitempty"`
}

// AccessEnrollment reserves a hostname before making provider changes.
type AccessEnrollment struct {
	Hostname                     string `json:"hostname"`
	Service                      string `json:"service"`
	PolicyID                     string `json:"policyId"`
	PolicyDigest                 string `json:"policyDigest"`
	Marker                       string `json:"marker"`
	Team                         string `json:"team"`
	ZoneID                       string `json:"zoneId"`
	TunnelID                     string `json:"tunnelId"`
	AccountID                    string `json:"accountId"`
	Attempted                    bool   `json:"attempted"`
	Published                    bool   `json:"published"`
	AppID                        string `json:"appId,omitempty"`
	Audience                     string `json:"audience,omitempty"`
	Automatic                    bool   `json:"automatic,omitempty"`
	SourceBound                  bool   `json:"sourceBound,omitempty"`
	CustomOriginJSON             string `json:"customOriginJson,omitempty"`
	OriginSnapshotJSON           string `json:"originSnapshotJson,omitempty"`
	BaseOriginJSON               string `json:"baseOriginJson,omitempty"`
	OwnedDNSID                   string `json:"ownedDnsId,omitempty"`
	ReplacesIngress              string `json:"replacesIngress,omitempty"`
	Retirement                   string `json:"retirement,omitempty"`
	RetirementDNSDigest          string `json:"retirementDnsDigest,omitempty"`
	RetirementDNSID              string `json:"retirementDnsId,omitempty"`
	RetirementIngressDigest      string `json:"retirementIngressDigest,omitempty"`
	RetirementAppDeleteAttempted bool   `json:"retirementAppDeleteAttempted,omitempty"`
}

func (a AccessEnrollment) usesAccessControls() bool {
	return a.Automatic || a.SourceBound || a.CustomOriginJSON != "" || a.OriginSnapshotJSON != "" || a.BaseOriginJSON != "" || a.OwnedDNSID != "" || a.ReplacesIngress != "" ||
		a.Retirement != "" || a.RetirementDNSID != "" || a.RetirementDNSDigest != "" || a.RetirementIngressDigest != "" || a.RetirementAppDeleteAttempted
}

func (a AccessEnrollment) Ready() bool { return a.AppID != "" && a.Audience != "" }

// Operation is one change made during a sync run.
type Operation struct {
	Kind   string `json:"kind"`   // ingress or dns
	Action string `json:"action"` // update, create, delete, skip
	Target string `json:"target"`
	Detail string `json:"detail,omitempty"`
	Result string `json:"result"` // success, failed, skipped, planned
	Error  string `json:"error,omitempty"`
}

// Run is one sync attempt.
type Run struct {
	ID         string      `json:"id"`
	Trigger    string      `json:"trigger"` // startup, change, schedule, manual, settings
	StartedAt  time.Time   `json:"startedAt"`
	FinishedAt time.Time   `json:"finishedAt"`
	Result     string      `json:"result"` // success, unchanged, partial, failed
	Published  int         `json:"published"`
	Error      string      `json:"error,omitempty"`
	Operations []Operation `json:"operations"`
}

// RouteReceipt is the exact path/configuration this manager last staged or
// verified in the tunnel. The digest is not a host-wide ownership grant.
type RouteReceipt struct {
	Path       string   `json:"path,omitempty"`
	Digest     string   `json:"digest"`
	OriginKeys []string `json:"originKeys,omitempty"`
}

// State is everything the store persists.
type State struct {
	Version       int                         `json:"version"`
	Paused        bool                        `json:"paused"`
	Overrides     map[string]HostOverride     `json:"overrides"`
	Rules         []Rule                      `json:"rules"`
	Access        map[string]AccessEnrollment `json:"access,omitempty"`
	AccessDefault AccessDefault               `json:"accessDefault,omitzero"`
	// AccessModes stores explicit exclusions and persistent unpublished holds.
	AccessModes map[string]string `json:"accessModes,omitempty"`
	// AccessPublicRoutes records the reviewed route identity before public publication.
	AccessPublicRoutes     map[string]string                   `json:"accessPublicRoutes,omitempty"`
	OriginDefaults         cloudflare.OriginOptions            `json:"originDefaults,omitzero"`
	OriginDefaultSnapshots map[string]cloudflare.OriginOptions `json:"originDefaultSnapshots,omitempty"`
	ManagedRouteReceipts   map[string]RouteReceipt             `json:"managedRouteReceipts,omitempty"`
	PendingRouteReceipts   map[string]RouteReceipt             `json:"pendingRouteReceipts,omitempty"`
	// Managed lists the hostnames the last successful sync put on the
	// tunnel. A route for any other hostname that does not point at
	// Traefik was added outside this service and is left alone.
	Managed []string `json:"managed"`
	// ManagedSince starts at confirmed ownership, never before an upgrade
	// whose older state did not track ownership dates.
	ManagedSince map[string]time.Time `json:"managedSince,omitempty"`
	History      []Run                `json:"history"`
}

// Store is safe for concurrent use.
type Store struct {
	mu    sync.RWMutex
	path  string
	state State
	// persistent is false when the data directory is not writable. Changes
	// then last until the process stops.
	persistent     bool
	managedChanged func()
}

// Open loads the state from dir. A missing file starts empty. An invalid
// or unsupported file stops startup and stays in place for recovery, so a
// later restart cannot silently publish from an empty state.
// An empty dir keeps the state in memory only.
func Open(dir string) (*Store, []string, error) {
	s := &Store{state: empty()}
	var notes []string
	if dir == "" {
		return s, []string{"no data directory set, dashboard changes are kept in memory only"}, nil
	}
	s.path = filepath.Join(dir, FileName)
	b, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, nil, fmt.Errorf("read state: %w", err)
	default:
		var st State
		if err := json.Unmarshal(b, &st); err != nil {
			return nil, nil, fmt.Errorf("read state: invalid JSON; restore the state file before restarting: %w", err)
		}
		if st.Version < 1 || st.Version > 4 {
			return nil, nil, fmt.Errorf("read state: unsupported version %d; restore a compatible state file before restarting", st.Version)
		}
		if st.Version == 2 && len(st.Access) == 0 {
			return nil, nil, errors.New("read state: missing Access safety journal; restore the state file before restarting")
		}
		if (st.AccessDefault.PolicyID == "") != (st.AccessDefault.PolicyDigest == "") ||
			(st.Version == 3 && !hasAccessControls(st)) || (st.Version < 3 && hasAccessControls(st)) {
			return nil, nil, errors.New("read state: incomplete Access controls; restore the state file before restarting")
		}
		for name, mode := range st.AccessModes {
			if name == "" || (mode != "exclude" && mode != "unpublished" && mode != "public") ||
				(mode == "public" && st.AccessPublicRoutes[name] == "") {
				return nil, nil, errors.New("read state: invalid Access host control; restore the state file before restarting")
			}
		}
		for name, digest := range st.AccessPublicRoutes {
			if st.AccessModes[name] != "public" || len(digest) != 64 {
				return nil, nil, errors.New("read state: invalid public Access review; restore the state file before restarting")
			}
		}
		for name, access := range st.Access {
			if access.CustomOriginJSON != "" {
				var custom cloudflare.OriginOptions
				if json.Unmarshal([]byte(access.CustomOriginJSON), &custom) != nil || custom.Empty() || access.BaseOriginJSON == "" {
					return nil, nil, errors.New("read state: invalid reviewed Access origin overrides; restore before restarting")
				}
			}

			if access.OriginSnapshotJSON != "" {
				snapshot, ok := st.OriginDefaultSnapshots[name]
				b, err := json.Marshal(snapshot)
				if err != nil || !ok || snapshot.Empty() || string(b) != access.OriginSnapshotJSON {
					return nil, nil, errors.New("read state: missing reviewed Access origin defaults; restore before restarting")
				}
			}
			if name == "" || name != access.Hostname || access.Marker == "" || access.Service == "" ||
				access.PolicyID == "" || access.PolicyDigest == "" || access.Team == "" || access.ZoneID == "" ||
				access.TunnelID == "" || access.AccountID == "" ||
				(access.AppID == "") != (access.Audience == "") ||
				(access.Published && (!access.Ready() || !access.Attempted)) ||
				(access.Retirement != "" && access.Retirement != "unpublish" && access.Retirement != "make-public") ||
				(access.Retirement == "" && (access.RetirementDNSID != "" || access.RetirementDNSDigest != "" || access.RetirementIngressDigest != "" || access.RetirementAppDeleteAttempted)) {
				return nil, nil, errors.New("read state: incomplete Access safety journal; restore the state file before restarting")
			}
		}
		if (st.Version == 4) != hasOriginFeatures(st) {
			return nil, nil, errors.New("read state: incomplete origin settings or path ownership journal; restore before restarting")
		}
		for _, receipts := range []map[string]RouteReceipt{st.ManagedRouteReceipts, st.PendingRouteReceipts} {
			for host, r := range receipts {
				if host == "" || len(r.Digest) != sha256.Size*2 || len(r.Path) > 512 || len(r.OriginKeys) > 14 {
					return nil, nil, errors.New("read state: invalid managed route receipt; restore before restarting")
				}
				if _, err := hex.DecodeString(r.Digest); err != nil {
					return nil, nil, errors.New("read state: invalid managed route receipt digest; restore before restarting")
				}
			}
		}
		s.state = normalize(st)
	}
	if err := s.probe(dir); err != nil {
		notes = append(notes, "data directory is not writable, dashboard changes are kept in memory only")
	} else {
		s.persistent = true
	}
	return s, notes, nil
}

func (s *Store) probe(dir string) error {
	f, err := os.CreateTemp(dir, ".probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

func empty() State {
	return State{Version: 1, Overrides: map[string]HostOverride{}, Rules: []Rule{}, Managed: []string{}, History: []Run{}}
}

func hasAccessControls(st State) bool {
	if len(st.AccessModes) != 0 || len(st.AccessPublicRoutes) != 0 || st.AccessDefault != (AccessDefault{}) {
		return true
	}
	for _, a := range st.Access {
		if a.usesAccessControls() {
			return true
		}
	}
	return false
}

func hasOriginFeatures(st State) bool {
	if !st.OriginDefaults.Empty() || len(st.OriginDefaultSnapshots) != 0 ||
		len(st.ManagedRouteReceipts) != 0 || len(st.PendingRouteReceipts) != 0 ||
		slices.ContainsFunc(st.Rules, func(r Rule) bool { return r.Path != "" || !r.OriginOptions.Empty() }) {
		return true
	}
	for _, a := range st.Access {
		if a.CustomOriginJSON != "" {
			return true
		}
	}
	for _, o := range st.Overrides {
		if !o.OriginOptions.Empty() {
			return true
		}
	}
	return false
}

func normalize(st State) State {
	if hasOriginFeatures(st) {
		st.Version = 4 // older builds must not broaden a path to a whole host
	} else if hasAccessControls(st) {
		st.Version = 3 // older builds must not republish an unpublished hostname
	} else if len(st.Access) != 0 {
		st.Version = 2 // older builds must refuse to start with protected hostnames
	} else {
		st.Version = 1
	}
	if st.OriginDefaultSnapshots == nil {
		st.OriginDefaultSnapshots = map[string]cloudflare.OriginOptions{}
	}
	if st.ManagedRouteReceipts == nil {
		st.ManagedRouteReceipts = map[string]RouteReceipt{}
	}
	if st.PendingRouteReceipts == nil {
		st.PendingRouteReceipts = map[string]RouteReceipt{}
	}
	if st.Access == nil {
		st.Access = map[string]AccessEnrollment{}
	}
	if st.AccessModes == nil {
		st.AccessModes = map[string]string{}
	}
	if st.AccessPublicRoutes == nil {
		st.AccessPublicRoutes = map[string]string{}
	}
	if st.Overrides == nil {
		st.Overrides = map[string]HostOverride{}
	}
	for host, o := range st.Overrides {
		if o.Empty() {
			delete(st.Overrides, host)
		}
	}
	if st.Rules == nil {
		st.Rules = []Rule{}
	}
	if st.Managed == nil {
		st.Managed = []string{}
	}
	if st.History == nil {
		st.History = []Run{}
	}
	if len(st.History) > MaxHistory {
		st.History = st.History[:MaxHistory]
	}
	return st
}

// TrackManaged records confirmed ownership, preserving uninterrupted dates.
func (st *State) TrackManaged(hosts []string, now time.Time) {
	next := make(map[string]time.Time, len(hosts))
	for _, host := range hosts {
		prior := st.ManagedSince[host]
		if prior.IsZero() {
			prior = now.UTC()
		}
		next[host] = prior
	}
	st.Managed = slices.Clone(hosts)
	st.ManagedSince = next
}

// ManagedOwnership returns only the attribution ledger, without cloning history.
func (s *Store) ManagedOwnership() map[string]time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return maps.Clone(s.state.ManagedSince)
}

// SetManagedChangeHook registers a nonblocking snapshot invalidation callback.
// The callback must not call any store method.
func (s *Store) SetManagedChangeHook(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.managedChanged = fn
}

// Persistent reports whether changes are written to disk.
func (s *Store) Persistent() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.persistent
}

// Snapshot returns a deep copy of the state.
func (s *Store) Snapshot() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.state)
}

func clone(st State) State {
	b, _ := json.Marshal(st)
	var out State
	_ = json.Unmarshal(b, &out)
	return normalize(out)
}

// Update applies fn to a copy of the state and saves the result. If fn or
// the save fails, the state is unchanged.
func (s *Store) Update(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.state)
	if err := fn(&next); err != nil {
		return err
	}
	next = normalize(next)
	if !slices.Equal(next.Managed, s.state.Managed) {
		known := make(map[string]bool, len(next.Managed))
		for _, host := range next.Managed {
			known[host] = true
		}
		maps.DeleteFunc(next.ManagedSince, func(host string, _ time.Time) bool { return !known[host] })
	}
	if s.persistent {
		if err := write(s.path, next); err != nil {
			return err
		}
	}
	changed := !maps.Equal(next.ManagedSince, s.state.ManagedSince)
	s.state = next
	if changed && s.managedChanged != nil {
		s.managedChanged()
	}
	return nil
}

func write(path string, st State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	// After a successful rename the file is gone and this fails harmlessly.
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("save state: %w", err)
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("save state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("save state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	// Sync the directory too, or a power loss right after the rename can
	// bring back the old state, including old ownership of hostnames.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return fmt.Errorf("state saved but its durability was not confirmed: %w", err)
	}
	return nil
}

// AddRun records a run at the front of the history.
func (s *Store) AddRun(run Run) error {
	return s.Update(func(st *State) error {
		st.History = slices.Insert(st.History, 0, run)
		if len(st.History) > MaxHistory {
			st.History = st.History[:MaxHistory]
		}
		return nil
	})
}

// NewID returns a random identifier.
func NewID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
