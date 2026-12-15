package traefik

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

// PangolinClient reads routers from the Traefik configuration Pangolin
// publishes at /api/v1/traefik-config, the same document Traefik's HTTP
// provider polls. It suits setups where the Traefik API is not exposed.
type PangolinClient struct {
	base, token string
	http        *http.Client
	sleep       func(context.Context, time.Duration) error
}

// NewPangolinClient returns a client for base, for example
// http://pangolin:3001/api/v1. token is optional and sent as a bearer token
// when Pangolin's traefik.config_token is set.
func NewPangolinClient(base, token string) *PangolinClient {
	return &PangolinClient{
		base: strings.TrimRight(base, "/"), token: token, sleep: sleepCtx,
		http: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// errBadPangolinConfig reports a document that is not a Traefik dynamic
// configuration. The engine then leaves Cloudflare as it is.
var errBadPangolinConfig = errors.New("pangolin API returned an invalid Traefik configuration")

// pangolinSections are the top-level keys of a Traefik dynamic configuration.
var pangolinSections = map[string]bool{"http": true, "tcp": true, "udp": true, "tls": true}

// parsePangolinConfig reads the routers out of Pangolin's document. Only
// the exact empty object {}, which Pangolin 1.28.3 sends before any resource
// exists, or a document without an http section, such as one with only TCP
// resources, means no routers. Anything else that is not a full Traefik
// configuration, such as {"error":"..."}, {"http":null} or an http section
// whose routers are not an object, is refused, because reading it as "no
// routers" would remove every published hostname.
func parsePangolinConfig(body []byte) (map[string]Router, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		return nil, errBadPangolinConfig
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return nil, errBadPangolinConfig
	}
	for key, raw := range top {
		if !pangolinSections[key] || !isObject(raw) {
			return nil, errBadPangolinConfig
		}
	}
	rawHTTP, ok := top["http"]
	if !ok {
		return map[string]Router{}, nil
	}
	var section map[string]json.RawMessage
	if json.Unmarshal(rawHTTP, &section) != nil {
		return nil, errBadPangolinConfig
	}
	rawRouters, ok := section["routers"]
	if !ok {
		return map[string]Router{}, nil
	}
	if !isObject(rawRouters) {
		return nil, errBadPangolinConfig
	}
	var routers map[string]Router
	if json.Unmarshal(rawRouters, &routers) != nil {
		return nil, errBadPangolinConfig
	}
	for name, r := range routers {
		if strings.TrimSpace(name) == "" || strings.TrimSpace(r.Rule) == "" || len(r.EntryPoints) == 0 ||
			slices.ContainsFunc(r.EntryPoints, func(ep string) bool { return strings.TrimSpace(ep) == "" }) {
			return nil, errBadPangolinConfig
		}
	}
	return routers, nil
}

func isObject(raw json.RawMessage) bool {
	return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{"))
}

// Routers returns the HTTP routers Pangolin publishes, sorted by name.
// Pangolin only publishes active resources, so each router is enabled.
func (c *PangolinClient) Routers(ctx context.Context) ([]Router, error) {
	header := http.Header{}
	if c.token != "" {
		header.Set("Authorization", "Bearer "+c.token)
	}
	body, err := get(ctx, c.http, "pangolin", c.base+"/traefik-config", header, c.sleep)
	if err != nil {
		return nil, err
	}
	found, err := parsePangolinConfig(body)
	if err != nil {
		return nil, err
	}
	routers := make([]Router, 0, len(found))
	for _, name := range slices.Sorted(maps.Keys(found)) {
		r := found[name]
		r.Name, r.Provider, r.Status = name, "pangolin", "enabled"
		routers = append(routers, r)
	}
	return routers, nil
}
