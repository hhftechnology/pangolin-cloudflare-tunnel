package traffic

import (
	"slices"
	"sort"
	"strings"
	"time"
)

// Scope is one domain of an existing tunnel profile. Hosts are names actually
// published by the reconciler, with the first trusted time of ownership.
type Scope struct {
	ProfileID, ProfileLabel, ZoneID, Domain, Token, Reason string
	Hosts                                                  map[string]time.Time
}

const maxTrackedHosts = 4096
const maxScopes = 512

type ownership struct {
	scope int
	name  string
	since time.Time
}

type hostOwners struct {
	exact, wild map[string]ownership
}

func canonicalName(s string) string {
	return strings.TrimSuffix(strings.ToLower(s), ".")
}

func beneath(host, suffix string) bool {
	return host == suffix || strings.HasSuffix(host, "."+suffix)
}

func validHost(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}

func newOwners(scopes []Scope) hostOwners {
	total := 0
	for _, s := range scopes {
		total += len(s.Hosts)
	}
	o := hostOwners{make(map[string]ownership, min(total, maxTrackedHosts)), map[string]ownership{}}
	remaining := maxTrackedHosts
	var keys []string
	for i, s := range scopes {
		if remaining == 0 {
			break
		}
		keys = keys[:0]
		for h := range s.Hosts {
			keys = append(keys, h)
		}
		slices.Sort(keys)
		for _, raw := range keys {
			name := canonicalName(raw)
			since := s.Hosts[raw]
			if since.IsZero() {
				continue
			} // pre-migration ownership is unproved
			host, dest := name, o.exact
			if suffix, ok := strings.CutPrefix(name, "*."); ok {
				dest = o.wild
				host = suffix
			}
			if !validHost(host) || !beneath(host, s.Domain) {
				continue
			}
			other, exists := dest[host]
			if exists && !since.After(other.since) {
				continue
			}
			dest[host] = ownership{i, name, since}
			if !exists {
				remaining--
			}
			if remaining == 0 {
				break
			}
		}
	}
	return o
}

func (o hostOwners) match(host string) (ownership, bool) {
	if owner, ok := o.exact[host]; ok {
		return owner, true
	}
	if _, suffix, ok := strings.Cut(host, "."); ok {
		owner, found := o.wild[suffix]
		return owner, found
	}
	return ownership{}, false
}

func orderedScopes(in []Scope) []Scope {
	out := make([]Scope, 0, min(len(in), maxScopes))
	for _, s := range in {
		if len(out) >= maxScopes {
			break
		}
		if s.ProfileID == "" {
			continue
		}
		s.Domain = canonicalName(s.Domain)
		if s.Domain != "" && !validHost(s.Domain) {
			continue
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ProfileID != out[j].ProfileID {
			return out[i].ProfileID < out[j].ProfileID
		}
		if out[i].Domain != out[j].Domain {
			return out[i].Domain < out[j].Domain
		}
		return out[i].ZoneID < out[j].ZoneID
	})
	return out
}
