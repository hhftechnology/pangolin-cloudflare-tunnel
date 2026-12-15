package profiles

import (
	"errors"
	"net/netip"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxLabelBytes = 96
	maxTokenBytes = 4096
	maxZones      = 16
)

var (
	hexID   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	tunnel  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	dnsPart = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

func normalize(p Profile) (Profile, error) {
	p = clone(p)
	if !hexID.MatchString(p.ID) {
		return Profile{}, errors.New("invalid profile ID")
	}
	p.Label = strings.TrimSpace(p.Label)
	if p.Label == "" || len(p.Label) > maxLabelBytes || !utf8.ValidString(p.Label) || strings.ContainsFunc(p.Label, unicode.IsControl) {
		return Profile{}, errors.New("profile label is missing or invalid")
	}
	p.AccountID = normalizeID(p.AccountID)
	if !hexID.MatchString(p.AccountID) {
		return Profile{}, errors.New("invalid Cloudflare account ID")
	}
	p.TunnelID = normalizeID(p.TunnelID)
	if !tunnel.MatchString(p.TunnelID) {
		return Profile{}, errors.New("invalid Cloudflare tunnel ID")
	}
	if !validToken(p.Token) {
		return Profile{}, errors.New("the Cloudflare API token is missing or invalid")
	}
	p.AccessTeam = strings.TrimSuffix(normalizeDomain(p.AccessTeam), ".cloudflareaccess.com")
	if p.AccessTeam != "" || p.AccessToken != "" {
		if !dnsPart.MatchString(p.AccessTeam) || !validToken(p.AccessToken) {
			return Profile{}, errors.New("configuration for Cloudflare Access requires both a valid team name and API token")
		}
		if p.Token == p.AccessToken {
			return Profile{}, errors.New("configuration for Cloudflare Access requires a separate API token")
		}
	}
	if p.AnalyticsToken != "" && (!validToken(p.AnalyticsToken) || p.AnalyticsToken == p.Token || p.AnalyticsToken == p.AccessToken) {
		return Profile{}, errors.New("configuration for analytics requires a separate valid Analytics Read token")
	}
	if len(p.Zones) == 0 || len(p.Zones) > maxZones {
		return Profile{}, errors.New("invalid number of DNS domains")
	}
	for i := range p.Zones {
		zone := &p.Zones[i]
		zone.ID, zone.Domain = normalizeID(zone.ID), normalizeDomain(zone.Domain)
		if !hexID.MatchString(zone.ID) || !validDomain(zone.Domain) {
			return Profile{}, errors.New("invalid Cloudflare zone ID or DNS domain")
		}
		for _, prior := range p.Zones[:i] {
			if overlap(zone.Domain, prior.Domain) {
				return Profile{}, ErrOverlap
			}
		}
	}
	return p, nil
}

func validToken(s string) bool {
	if s == "" || len(s) > maxTokenBytes {
		return false
	}
	for i := range len(s) {
		if s[i] < '!' || s[i] > '~' {
			return false
		}
	}
	return true
}

func normalizeID(id string) string { return strings.ToLower(strings.TrimSpace(id)) }
func normalizeDomain(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}
func validDomain(s string) bool {
	if len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return false
	}
	for part := range strings.SplitSeq(s, ".") {
		if !dnsPart.MatchString(part) {
			return false
		}
	}
	return true
}

func compare(a, b Profile) error {
	if a.AccountID == normalizeID(b.AccountID) && a.TunnelID == normalizeID(b.TunnelID) {
		return ErrDuplicate
	}
	for _, az := range a.Zones {
		for _, bz := range b.Zones {
			domain := normalizeDomain(bz.Domain)
			// A sole legacy zone lacking DOMAIN_NAME is a catch-all.
			// A new profile cannot safely claim an independent scope.
			if domain == "" || overlap(az.Domain, domain) {
				return ErrOverlap
			}
		}
	}
	return nil
}

func overlap(a, b string) bool {
	return a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a)
}
