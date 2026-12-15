package traefik

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
}

// NewPangolinClient returns a client for base, for example
// http://pangolin:3001/api/v1. token is optional and sent as a bearer token
// when Pangolin's traefik.config_token is set.
func NewPangolinClient(base, token string) *PangolinClient {
	return &PangolinClient{
		base: strings.TrimRight(base, "/"), token: token,
		http: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

type pangolinConfig struct {
	HTTP *struct {
		Routers map[string]Router `json:"routers"`
	} `json:"http"`
}

// Routers returns the HTTP routers Pangolin publishes, sorted by name.
// Pangolin only publishes active resources, so each router is enabled.
func (c *PangolinClient) Routers(ctx context.Context) ([]Router, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/traefik-config", nil)
	if err != nil {
		return nil, fmt.Errorf("pangolin request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("pangolin API is unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, fmt.Errorf("pangolin API returned HTTP %d", resp.StatusCode)
	}
	const maxBody = 32 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		return nil, errors.New("pangolin API response was interrupted or too large")
	}
	var cfg pangolinConfig
	if !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) || json.Unmarshal(body, &cfg) != nil {
		return nil, errors.New("pangolin API returned an invalid Traefik configuration")
	}
	if cfg.HTTP == nil {
		// Pangolin 1.28.3 answers {} when it has no resources at all.
		return []Router{}, nil
	}
	routers := make([]Router, 0, len(cfg.HTTP.Routers))
	for _, name := range slices.Sorted(maps.Keys(cfg.HTTP.Routers)) {
		r := cfg.HTTP.Routers[name]
		r.Name, r.Provider, r.Status = name, "pangolin", "enabled"
		routers = append(routers, r)
	}
	return routers, nil
}
