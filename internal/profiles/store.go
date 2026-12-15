// Package profiles stores the Cloudflare settings for independent tunnels.
// The registry contains credentials and must never be returned as a UI response.
package profiles

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

const (
	version      = 1
	MaxProfiles  = 16
	maxFileBytes = 512 << 10
)

var (
	ErrNotFound  = errors.New("tunnel profile not found")
	ErrDuplicate = errors.New("the Cloudflare account and tunnel already have a profile")
	ErrOverlap   = errors.New("tunnel profiles cannot share or nest DNS domains")
	ErrCapacity  = errors.New("the tunnel profile limit has been reached")
)

// Zone maps the part of a DNS zone assigned to a profile to its Cloudflare ID.
type Zone struct {
	ID     string `json:"id"`
	Domain string `json:"domain"`
}

// Profile is the full private value, including write-only UI credentials.
// The HTTP layer must use a separate redacted response type.
type Profile struct {
	ID             string `json:"id"`
	Label          string `json:"label"`
	AccountID      string `json:"accountId"`
	TunnelID       string `json:"tunnelId"`
	Zones          []Zone `json:"zones"`
	Token          string `json:"token"`
	AccessTeam     string `json:"accessTeam,omitempty"`
	AccessToken    string `json:"accessToken,omitempty"`
	AnalyticsToken string `json:"analyticsToken,omitempty"`
	Active         bool   `json:"active"`
}

type envelope struct {
	Version    int    `json:"version"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

// Store is an encrypted, single-process registry. All updates are serialized.
type Store struct {
	mu       sync.RWMutex
	path     string
	cipher   cipher.AEAD
	profiles []Profile
}

// Open reads an encrypted registry; only a missing file starts an empty one.
// The caller supplies a persistent 32-byte local key and an existing directory.
func Open(path string, key []byte) (*Store, error) {
	if path == "" {
		return nil, errors.New("profile registry path is required")
	}
	if len(key) != 32 {
		return nil, errors.New("profile registry requires a 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("initialize profile encryption: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("initialize profile authentication: %w", err)
	}
	s := &Store{path: path, cipher: gcm, profiles: []Profile{}}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect profile registry: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("profile registry must be a private regular file")
	}
	if info.Size() > maxFileBytes {
		return nil, errors.New("profile registry exceeds the allowed size")
	}
	raw, err := readFile(path, info)
	if err != nil {
		return nil, err
	}
	var data envelope
	if err := decode(raw, &data); err != nil {
		return nil, errors.New("invalid encrypted profile registry")
	}
	if data.Version != version {
		return nil, errors.New("unsupported profile registry version")
	}
	if len(data.Ciphertext) < gcm.Overhead() || len(data.Nonce) != gcm.NonceSize() {
		return nil, errors.New("invalid profile encryption envelope")
	}
	plain, err := gcm.Open(nil, data.Nonce, data.Ciphertext, additionalData())
	if err != nil {
		return nil, errors.New("profile registry authentication failed; check the key and file")
	}
	defer clear(plain)
	var saved []Profile
	if err := decode(plain, &saved); err != nil || saved == nil || len(saved) > MaxProfiles {
		return nil, errors.New("invalid encrypted profile registry contents")
	}
	for _, p := range saved {
		normalized, err := normalize(p)
		if err != nil {
			return nil, fmt.Errorf("invalid saved profile: %w", err)
		}
		for _, old := range s.profiles {
			if old.ID == normalized.ID {
				return nil, errors.New("duplicate saved profile ID")
			}
			if err := compare(normalized, old); err != nil {
				return nil, err
			}
		}
		s.profiles = append(s.profiles, normalized)
	}
	return s, nil
}

func additionalData() []byte {
	// Bind the envelope version and purpose to this authenticated ciphertext.
	return []byte("pangolin-cloudflare-tunnel profile registry\x00\x01")
}

func readFile(path string, expected os.FileInfo) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open profile registry: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect open profile registry: %w", err)
	}
	if !os.SameFile(info, expected) || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("profile registry changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read profile registry: %w", err)
	}
	if len(raw) > maxFileBytes {
		return nil, errors.New("profile registry exceeds the allowed size")
	}
	return raw, nil
}

func decode(raw []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("unexpected data after profile registry")
	}
	return nil
}

func clone(p Profile) Profile {
	p.Zones = slices.Clone(p.Zones)
	return p
}

// List returns independent copies of every profile in creation order.
func (s *Store) List() []Profile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Profile, 0, len(s.profiles))
	for _, p := range s.profiles {
		out = append(out, clone(p))
	}
	return out
}

// Get returns an independent copy of a profile, if present.
func (s *Store) Get(id string) (Profile, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.profiles {
		if p.ID == id {
			return clone(p), true
		}
	}
	return Profile{}, false
}

// CheckLegacy rejects registry entries overlapping the legacy environment
// configuration. A nil legacy profile means there is no environment tunnel.
func (s *Store) CheckLegacy(legacy *Profile) error {
	if legacy == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.profiles {
		if err := compare(p, *legacy); err != nil {
			return fmt.Errorf("profile conflicts with the environment tunnel: %w", err)
		}
	}
	return nil
}

// Create assigns an ID and persists the profile if its scope is independent
// of every saved profile and the optional legacy environment profile.
func (s *Store) Create(p Profile, legacy *Profile) (Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.profiles) >= MaxProfiles {
		return Profile{}, ErrCapacity
	}
	if p.ID != "" {
		return Profile{}, errors.New("new tunnel profiles cannot supply an ID")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Profile{}, errors.New("could not generate a profile ID")
	}
	p.ID = hex.EncodeToString(id[:])
	p, err := normalize(p)
	if err != nil {
		return Profile{}, err
	}
	for _, old := range s.profiles {
		if old.ID == p.ID {
			return Profile{}, errors.New("could not generate a unique profile ID")
		}
		if err := compare(p, old); err != nil {
			return Profile{}, err
		}
	}
	if legacy != nil {
		if err := compare(p, *legacy); err != nil {
			return Profile{}, fmt.Errorf("profile conflicts with the environment tunnel: %w", err)
		}
	}
	if err := s.save(append(slices.Clone(s.profiles), p)); err != nil {
		return Profile{}, err
	}
	return clone(p), nil
}

// Update permits changing labels and activation state, and replacing
// routing credentials while inactive. The Analytics Read token is independent.
// Tunnel identity and zones never change.
func (s *Store) Update(id string, edit func(*Profile) error) (Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.profiles, func(p Profile) bool { return p.ID == id })
	if i < 0 {
		return Profile{}, ErrNotFound
	}
	if edit == nil {
		return Profile{}, errors.New("profile update is required")
	}
	old := s.profiles[i]
	edited := clone(old)
	if err := edit(&edited); err != nil {
		return Profile{}, err
	}
	next, err := normalize(edited)
	if err != nil {
		return Profile{}, err
	}
	if next.ID != old.ID || next.AccountID != old.AccountID || next.TunnelID != old.TunnelID || !slices.Equal(next.Zones, old.Zones) {
		return Profile{}, errors.New("profile ID, account, tunnel, and DNS domains cannot be changed")
	}
	if old.Active && (next.Token != old.Token || next.AccessTeam != old.AccessTeam || next.AccessToken != old.AccessToken) {
		return Profile{}, errors.New("disable the profile before changing credentials")
	}
	updated := slices.Clone(s.profiles)
	updated[i] = next
	if err := s.save(updated); err != nil {
		return Profile{}, err
	}
	return clone(next), nil
}

func (s *Store) save(next []Profile) error {
	plain, err := json.Marshal(next)
	if err != nil {
		return errors.New("could not encode tunnel profiles")
	}
	defer clear(plain)
	nonce := make([]byte, s.cipher.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return errors.New("could not generate profile encryption nonce")
	}
	raw, err := json.Marshal(envelope{version, nonce, s.cipher.Seal(nil, nonce, plain, additionalData())})
	if err != nil {
		return errors.New("could not encode encrypted profile registry")
	}
	if len(raw) > maxFileBytes {
		return errors.New("profile registry exceeds the allowed size")
	}
	committed, err := atomicWrite(s.path, raw)
	if committed {
		// If directory fsync failed after rename, report uncertain durability
		// but keep readers in this process consistent with the visible file.
		s.profiles = next
	}
	return err
}

func atomicWrite(path string, raw []byte) (committed bool, err error) {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return false, fmt.Errorf("open profile registry directory: %w", err)
	}
	defer func() { _ = dir.Close() }()
	f, err := os.CreateTemp(dir.Name(), ".profiles-*") // created as 0600
	if err != nil {
		return false, fmt.Errorf("create private profile registry: %w", err)
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, writeErr := f.Write(raw)
	var syncErr error
	if writeErr == nil {
		syncErr = f.Sync()
	}
	if err := errors.Join(writeErr, syncErr, f.Close()); err != nil {
		return false, fmt.Errorf("write profile registry: %w", err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return false, fmt.Errorf("replace profile registry: %w", err)
	}
	if err := dir.Sync(); err != nil {
		return true, fmt.Errorf("profile registry replaced but its durability was not confirmed: %w", err)
	}
	return true, nil
}
