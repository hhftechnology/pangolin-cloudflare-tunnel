// Package updates checks published releases without delaying dashboard requests.
package updates

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	managerRepo     = "hhftechnology/pangolin-cloudflare-tunnel"
	cloudflaredRepo = "cloudflare/cloudflared"
	githubAPI       = "https://api.github.com/repos/"
	releasesURL     = "https://github.com/"
	dockerHubTag    = "https://hub.docker.com/v2/namespaces/hhftechnology/repositories/pangolin-cloudflare-tunnel/tags/"
	refreshInterval = 6 * time.Hour
	staleAfter      = refreshInterval + time.Hour
	maxMetadata     = 512 << 10
)

// Release is verified provider metadata. URL is built from a known repository and tag.
type Release struct {
	Version string `json:"version"`
	URL     string `json:"url"`
}

// Status omits unverified, stale or inapplicable releases.
type Status struct {
	Manager     *Release `json:"manager,omitempty"`
	Cloudflared *Release `json:"cloudflared,omitempty"`
}

type Checker struct {
	running string
	arch    string
	client  *http.Client
	now     func() time.Time

	mu          sync.RWMutex
	manager     observed
	cloudflared observed
}

type observed struct {
	at      time.Time
	release *Release
}

func New(running string) *Checker {
	return &Checker{
		running: running,
		arch:    runtime.GOARCH,
		client: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now: time.Now,
	}
}

// Status is safe to call during refresh and never contacts a remote service.
func (c *Checker) Status() Status {
	c.mu.RLock()
	defer c.mu.RUnlock()
	now := c.now()
	return Status{
		Manager:     fresh(c.manager, now),
		Cloudflared: fresh(c.cloudflared, now),
	}
}

func fresh(item observed, now time.Time) *Release {
	if item.release == nil || now.Sub(item.at) >= staleAfter {
		return nil
	}
	value := *item.release
	return &value
}

// Run checks immediately and then on a bounded background schedule until ctx ends.
func (c *Checker) Run(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	c.refresh(ctx)
	tick := time.NewTicker(refreshInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.refresh(ctx)
		}
	}
}

func (c *Checker) refresh(ctx context.Context) {
	manager := c.managerNotice(ctx)
	cloudflared := observed{at: c.now()}
	if release, err := c.release(ctx, cloudflaredRepo); err == nil {
		cloudflared.release = &release
	}
	c.mu.Lock()
	c.manager = observed{at: c.now(), release: manager}
	c.cloudflared = cloudflared
	c.mu.Unlock()
}

var stablePattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func stableVersion(s string) ([3]int, bool) {
	fields := stablePattern.FindStringSubmatch(s)
	if fields == nil {
		return [3]int{}, false
	}
	var parts [3]int
	for i := range parts {
		n, err := strconv.Atoi(fields[i+1])
		if err != nil {
			return [3]int{}, false
		}
		parts[i] = n
	}
	return parts, true
}

func newer(candidate, current [3]int) bool {
	for i, n := range candidate {
		if n != current[i] {
			return n > current[i]
		}
	}
	return false
}

func (c *Checker) managerNotice(ctx context.Context) *Release {
	running, ok := stableVersion(c.running)
	if !ok {
		// A commit, dev image or prerelease is not ordered against stable releases.
		return nil
	}
	release, err := c.release(ctx, managerRepo)
	if err != nil {
		return nil
	}
	target, ok := stableVersion(release.Version)
	if !ok || !newer(target, running) {
		return nil
	}

	// A GitHub tag alone does not prove there is an image to pull.
	var image struct {
		Name   string `json:"name"`
		Images []struct {
			Architecture string `json:"architecture"`
			OS           string `json:"os"`
		} `json:"images"`
	}
	if err := c.read(ctx, dockerHubTag+release.Version, &image); err != nil || image.Name != release.Version {
		return nil
	}
	for _, platform := range image.Images {
		if platform.OS == "linux" && platform.Architecture == c.arch {
			return &release
		}
	}
	return nil
}

func (c *Checker) release(ctx context.Context, repo string) (Release, error) {
	var meta struct {
		Tag         string    `json:"tag_name"`
		Draft       bool      `json:"draft"`
		Prerelease  bool      `json:"prerelease"`
		PublishedAt time.Time `json:"published_at"`
	}
	if err := c.read(ctx, githubAPI+repo+"/releases/latest", &meta); err != nil {
		return Release{}, err
	}
	version := strings.TrimPrefix(meta.Tag, "v")
	_, ok := stableVersion(version)
	if !ok || meta.Draft || meta.Prerelease || meta.PublishedAt.IsZero() ||
		(repo == managerRepo && meta.Tag != "v"+version) {
		return Release{}, errors.New("invalid stable release")
	}
	return Release{Version: version, URL: releasesURL + repo + "/releases/tag/" + meta.Tag}, nil
}

func (c *Checker) read(ctx context.Context, endpoint string, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return errors.New("release metadata unavailable")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadata+1))
	if err != nil {
		return err
	}
	if len(raw) > maxMetadata {
		return errors.New("release metadata exceeds size limit")
	}
	return json.Unmarshal(raw, result)
}
