// Package store keeps the settings made in the dashboard and the recent sync
// history in one JSON file. Writes are atomic, so a crash never leaves a
// half-written file behind.
package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// FileName is the state file's name inside the data directory.
const FileName = "state.json"

// MaxHistory is how many sync runs are kept.
const MaxHistory = 50

// HostOverride changes how one hostname from Traefik is published.
type HostOverride struct {
	Disabled    bool  `json:"disabled,omitempty"`
	NoTLSVerify *bool `json:"noTLSVerify,omitempty"`
	HTTP2Origin bool  `json:"http2Origin,omitempty"`
}

// Empty reports whether the override changes nothing.
func (o HostOverride) Empty() bool {
	return !o.Disabled && o.NoTLSVerify == nil && !o.HTTP2Origin
}

// Rule is a hostname added in the dashboard that Traefik does not know about.
type Rule struct {
	ID          string    `json:"id"`
	Hostname    string    `json:"hostname"`
	Service     string    `json:"service"`
	NoTLSVerify bool      `json:"noTLSVerify,omitempty"`
	HTTP2Origin bool      `json:"http2Origin,omitempty"`
	Disabled    bool      `json:"disabled,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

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

// State is everything the store persists.
type State struct {
	Version   int                     `json:"version"`
	Paused    bool                    `json:"paused"`
	Overrides map[string]HostOverride `json:"overrides"`
	Rules     []Rule                  `json:"rules"`
	// Managed lists the hostnames the last successful sync put on the
	// tunnel. A route for any other hostname that does not point at
	// Traefik was added outside this service and is left alone.
	Managed []string `json:"managed"`
	History []Run    `json:"history"`
}

// Store is safe for concurrent use.
type Store struct {
	mu    sync.RWMutex
	path  string
	state State
	// persistent is false when the data directory is not writable. Changes
	// then last until the process stops.
	persistent bool
}

// Open loads the state from dir. A missing file starts empty. A corrupt
// file is renamed so it can be inspected, and the store starts empty.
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
		if err := json.Unmarshal(b, &st); err != nil || st.Version > 1 {
			aside := fmt.Sprintf("%s.invalid-%d", s.path, time.Now().Unix())
			if err := os.Rename(s.path, aside); err != nil {
				return nil, nil, fmt.Errorf("state file is unreadable and could not be moved aside: %w", err)
			}
			notes = append(notes, "state file was unreadable and was moved to "+filepath.Base(aside))
		} else {
			s.state = normalize(st)
		}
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
	f.Close()
	return os.Remove(name)
}

func empty() State {
	return State{Version: 1, Overrides: map[string]HostOverride{}, Rules: []Rule{}, Managed: []string{}, History: []Run{}}
}

func normalize(st State) State {
	st.Version = 1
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
	if s.persistent {
		if err := write(s.path, next); err != nil {
			return err
		}
	}
	s.state = next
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
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("save state: %w", err)
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("save state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("save state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("save state: %w", err)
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
