package cloudflare

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type AllowPolicy struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type accessPolicy struct {
	AllowPolicy
	Decision string                       `json:"decision"`
	Reusable *bool                        `json:"reusable"`
	Include  []map[string]json.RawMessage `json:"include"`
	Require  []json.RawMessage            `json:"require"`
	Exclude  []json.RawMessage            `json:"exclude"`
}

var policyName = regexp.MustCompile(`^[^\x00-\x1f\x7f]{1,160}$`)
var selectorDomain = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?\.[A-Za-z]{2,63}$`)
var accessAudience = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (p accessPolicy) eligible() bool {
	if !validID.MatchString(p.ID) || !policyName.MatchString(p.Name) || p.Decision != "allow" ||
		(p.Reusable != nil && !*p.Reusable) || len(p.Include) == 0 || len(p.Include) > 200 {
		return false
	}
	for _, clause := range p.Include {
		if len(clause) != 1 {
			return false
		}
		if b, ok := clause["email"]; ok {
			var rule struct {
				Email string `json:"email"`
			}
			if json.Unmarshal(b, &rule) != nil || strings.Count(rule.Email, "@") != 1 || strings.ContainsAny(rule.Email, " *?\t\r\n") {
				return false
			}
			local, domain, _ := strings.Cut(rule.Email, "@")
			if local == "" || len(rule.Email) > 254 || !selectorDomain.MatchString(domain) {
				return false
			}
			continue
		}
		if b, ok := clause["email_domain"]; ok {
			var rule struct {
				Domain string `json:"domain"`
			}
			if json.Unmarshal(b, &rule) != nil || len(rule.Domain) > 253 || !selectorDomain.MatchString(rule.Domain) {
				return false
			}
			continue
		}
		// V1 cannot prove the membership of groups, everyone or dynamic selectors.
		return false
	}
	return true
}

type AccessDestination struct {
	Type string `json:"type"`
	URI  string `json:"uri"`
	// A destination override can make a path public without a Bypass policy.
	// Keep any override, including an unknown behavior, so exact-host
	// verification can reject applications we cannot prove fully protected.
	Overrides []json.RawMessage `json:"overrides,omitempty"`
}

type AccessApp struct {
	ID              string              `json:"id"`
	Name            string              `json:"name"`
	Type            string              `json:"type"`
	Domain          string              `json:"domain"`
	Audience        string              `json:"aud"`
	Domains         []string            `json:"self_hosted_domains"`
	Destinations    []AccessDestination `json:"destinations"`
	PreflightBypass bool                `json:"options_preflight_bypass"`
}

type AccessAppPolicy struct {
	ID       string `json:"id"`
	Decision string `json:"decision"`
}

// AccessOverlap reports whether a policy destination could cover host.
func AccessOverlap(scope, host string) bool {
	scope = strings.TrimSpace(strings.ToLower(scope))
	scope = strings.TrimPrefix(strings.TrimPrefix(scope, "https://"), "http://")
	scope, _, _ = strings.Cut(scope, "/")
	scope = strings.TrimSuffix(scope, ".")
	if scope == host || scope == "*" {
		return true
	}
	if strings.HasPrefix(scope, "*.") {
		return strings.HasSuffix(host, strings.TrimPrefix(scope, "*"))
	}
	// Unknown host patterns must not be assumed disjoint.
	return strings.ContainsAny(scope, "*?[]\\:@")
}

func (a AccessApp) Covers(host string) bool {
	if AccessOverlap(a.Domain, host) {
		return true
	}
	for _, d := range a.Domains {
		if AccessOverlap(d, host) {
			return true
		}
	}
	for _, d := range a.Destinations {
		if AccessOverlap(d.URI, host) {
			return true
		}
	}
	return a.Type == "self_hosted" && a.Domain == "" && len(a.Domains) == 0 && len(a.Destinations) == 0
}

func (a AccessApp) Exact(host, marker string) bool {
	if !validID.MatchString(a.ID) || a.Name != marker || a.Type != "self_hosted" ||
		!accessAudience.MatchString(a.Audience) || a.PreflightBypass {
		return false
	}
	found := a.Domain == host
	if a.Domain != "" && !found {
		return false
	}
	for _, d := range a.Domains {
		if d != host {
			return false
		}
		found = true
	}
	for _, d := range a.Destinations {
		if d.Type != "public" || d.URI != host || len(d.Overrides) != 0 {
			return false
		}
		found = true
	}
	return found
}

func accessPages[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	const size = 50
	var out []T
	for page := 1; page <= 100; page++ {
		q := url.Values{"page": {strconv.Itoa(page)}, "per_page": {"50"}}
		var batch []T
		info, err := c.do(ctx, http.MethodGet, path+"?"+q.Encode(), nil, &batch)
		if err != nil {
			return nil, err
		}
		if len(batch) > size || (info != nil && info.Page != 0 && info.Page != page) {
			return nil, ErrInvalidResponse
		}
		out = append(out, batch...)
		if info != nil && info.TotalPages > 0 {
			if info.TotalPages < page || (page < info.TotalPages && len(batch) == 0) {
				return nil, ErrInvalidResponse
			}
			if page == info.TotalPages {
				if info.TotalCount > 0 && info.TotalCount != len(out) {
					return nil, ErrInvalidResponse
				}
				return out, nil
			}
			continue
		}
		if len(batch) < size {
			if info != nil && info.TotalCount > 0 && info.TotalCount != len(out) {
				return nil, ErrInvalidResponse
			}
			return out, nil
		}
	}
	return nil, errors.New("cloudflare Access list exceeded its pagination limit")
}

func (c *Client) accessPath() (string, error) {
	if !validID.MatchString(c.account) {
		return "", errors.New("invalid Cloudflare Access account")
	}
	return "/accounts/" + c.account + "/access", nil
}

func (c *Client) AllowPolicies(ctx context.Context) ([]AllowPolicy, error) {
	path, err := c.accessPath()
	if err != nil {
		return nil, err
	}
	policies, err := accessPages[accessPolicy](ctx, c, path+"/policies")
	if err != nil {
		return nil, err
	}
	out := []AllowPolicy{}
	for _, p := range policies {
		if p.eligible() {
			out = append(out, p.AllowPolicy)
		}
	}
	return out, nil
}

func (c *Client) ReviewAllowPolicy(ctx context.Context, id string) (AllowPolicy, string, error) {
	path, err := c.accessPath()
	if err != nil || !validID.MatchString(id) {
		return AllowPolicy{}, "", errors.New("invalid reusable policy ID")
	}
	var p accessPolicy
	if _, err = c.do(ctx, http.MethodGet, path+"/policies/"+id, nil, &p); err != nil {
		return AllowPolicy{}, "", err
	}
	if p.ID != id || !p.eligible() {
		return AllowPolicy{}, "", errors.New("select a reusable Allow policy with explicit email or email-domain includes")
	}
	b, err := json.Marshal(p)
	if err != nil {
		return AllowPolicy{}, "", ErrInvalidResponse
	}
	digest := sha256.Sum256(b)
	return p.AllowPolicy, hex.EncodeToString(digest[:]), nil
}

func (c *Client) CoveringAccessApps(ctx context.Context, zone, host string) ([]AccessApp, error) {
	path, err := c.accessPath()
	if err != nil || !validID.MatchString(zone) {
		return nil, errors.New("invalid Cloudflare Access scope")
	}
	seen := make(map[string]bool)
	var result []AccessApp
	for _, path := range []string{path, "/zones/" + zone + "/access"} {
		items, err := accessPages[AccessApp](ctx, c, path+"/apps")
		if err != nil {
			return nil, err
		}
		for _, app := range items {
			if !validID.MatchString(app.ID) || app.Type == "" {
				return nil, ErrInvalidResponse
			}
			if app.Covers(host) && !seen[app.ID] {
				seen[app.ID] = true
				result = append(result, app)
			}
		}
	}
	return result, nil
}

func (c *Client) CreateAccessApp(ctx context.Context, host, marker, policy string) error {
	path, err := c.accessPath()
	if err != nil || !validID.MatchString(policy) || !validID.MatchString(marker) {
		return errors.New("invalid Cloudflare Access application request")
	}
	body := struct {
		Name         string              `json:"name"`
		Type         string              `json:"type"`
		Domain       string              `json:"domain"`
		Destinations []AccessDestination `json:"destinations"`
		Policies     []map[string]any    `json:"policies"`
	}{
		Name: marker, Type: "self_hosted", Domain: host,
		Destinations: []AccessDestination{{Type: "public", URI: host}},
		Policies:     []map[string]any{{"id": policy, "precedence": 1}},
	}
	_, err = c.do(ctx, http.MethodPost, path+"/apps", body, nil)
	return err
}

func (c *Client) VerifyAccessApp(ctx context.Context, id, host, marker, policy string) (AccessApp, error) {
	path, err := c.accessPath()
	if err != nil || !validID.MatchString(id) || !validID.MatchString(policy) {
		return AccessApp{}, errors.New("invalid Cloudflare Access application")
	}
	var app AccessApp
	if _, err = c.do(ctx, http.MethodGet, path+"/apps/"+id, nil, &app); err != nil {
		return AccessApp{}, err
	}
	if app.ID != id || !app.Exact(host, marker) {
		return AccessApp{}, errors.New("the Cloudflare did not verify the expected exact-host application and audience")
	}
	p, err := accessPages[AccessAppPolicy](ctx, c, path+"/apps/"+id+"/policies")
	if err != nil {
		return AccessApp{}, err
	}
	if len(p) != 1 || p[0].ID != policy || p[0].Decision != "allow" {
		return AccessApp{}, errors.New("the Cloudflare did not verify the one selected Allow policy")
	}
	return app, nil
}

// AccessAppExists verifies the recorded account application by ID. Callers
// must also check the complete account and zone application lists; absence
// here alone says nothing about other applications protecting the hostname.
func (c *Client) AccessAppExists(ctx context.Context, id string) (bool, error) {
	path, err := c.accessPath()
	if err != nil || !validID.MatchString(id) {
		return false, errors.New("invalid Cloudflare Access application")
	}
	var app AccessApp
	_, err = c.do(ctx, http.MethodGet, path+"/apps/"+id, nil, &app)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if app.ID != id {
		return false, ErrInvalidResponse
	}
	return true, nil
}

// DeleteAccessApp removes only the account application still matching the
// managed marker, exact hostname, policy and audience. A caller must first
// withdraw and verify the DNS and ingress. It must also verify the deletion:
// Cloudflare can commit it even if the response is lost.
func (c *Client) DeleteAccessApp(ctx context.Context, id, host, marker, policy, audience string) error {
	app, err := c.VerifyAccessApp(ctx, id, host, marker, policy)
	if err != nil {
		return err
	}
	if app.Audience != audience {
		return errors.New("the Cloudflare Access audience changed; application deletion was refused")
	}
	path, err := c.accessPath()
	if err != nil {
		return err
	}
	var out struct {
		ID string `json:"id"`
	}
	if _, err := c.do(ctx, http.MethodDelete, path+"/apps/"+id, nil, &out); err != nil {
		return err
	}
	if out.ID != id {
		return ErrInvalidResponse
	}
	return nil
}
