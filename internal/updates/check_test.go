package updates

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

const goodRelease = `{"tag_name":"v2.10.0","published_at":"2026-12-15T10:00:00Z","draft":false,"prerelease":false,"html_url":"https://not-used.invalid"}`
const cloudflaredRelease = `{"tag_name":"2026.12.2","published_at":"2026-12-15T10:00:00Z"}`
const goodImage = `{"name":"2.10.0","images":[{"architecture":"amd64","os":"linux"}]}`

func TestOnlyAdvertiseAnAvailableNewerManagerImage(t *testing.T) {
	tests := []struct {
		name, installed, release, image string
		githubCode, dockerCode, lookups int
		available                       bool
	}{
		{"newer", "2.9.9", goodRelease, goodImage, 200, 200, 1, true},
		{"same", "2.10.0", goodRelease, goodImage, 200, 200, 0, false},
		{"running newer", "2.11.0", goodRelease, goodImage, 200, 200, 0, false},
		{"commit build", "main-a1b2c3d", goodRelease, goodImage, 200, 200, 0, false},
		{"invalid running version", "2.09.0", goodRelease, goodImage, 200, 200, 0, false},
		{"pre-release", "2.9.9", strings.Replace(goodRelease, "v2.10.0", "v2.10.0-rc.1", 1), goodImage, 200, 200, 0, false},
		{"draft", "2.9.9", strings.Replace(goodRelease, `"draft":false`, `"draft":true`, 1), goodImage, 200, 200, 0, false},
		{"draft without publication", "2.9.9", `{"tag_name":"v2.10.0"}`, goodImage, 200, 200, 0, false},
		{"non-release tag", "2.9.9", strings.Replace(goodRelease, "v2.10.0", "2.10.0", 1), goodImage, 200, 200, 0, false},
		{"tag too large", "2.9.9", strings.Replace(goodRelease, "v2.10.0", "v9999999999.0.0", 1), goodImage, 200, 200, 0, false},
		{"GitHub rate limited", "2.9.9", "", goodImage, 429, 200, 0, false},
		{"Docker image missing", "2.9.9", goodRelease, "", 200, 404, 1, false},
		{"Docker tag mismatch", "2.9.9", goodRelease, strings.Replace(goodImage, "2.10.0", "other", 1), 200, 200, 1, false},
		{"Docker wrong architecture", "2.9.9", goodRelease, strings.Replace(goodImage, "amd64", "arm64", 1), 200, 200, 1, false},
		{"invalid JSON", "2.9.9", goodRelease + "{}", goodImage, 200, 200, 0, false},
		{"oversize response", "2.9.9", goodRelease + strings.Repeat(" ", maxMetadata), goodImage, 200, 200, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := New(tt.installed)
			c.arch = "amd64"
			lookups := 0
			c.client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodGet || req.Header.Get("Authorization") != "" {
					t.Fatalf("unexpected request %v", req)
				}
				switch req.URL.String() {
				case githubAPI + managerRepo + "/releases/latest":
					return response(tt.githubCode, tt.release), nil
				case githubAPI + cloudflaredRepo + "/releases/latest":
					return response(200, cloudflaredRelease), nil
				case dockerHubTag + "2.10.0":
					lookups++
					return response(tt.dockerCode, tt.image), nil
				default:
					return nil, fmt.Errorf("unexpected endpoint %s", req.URL)
				}
			})
			c.refresh(t.Context())
			status := c.Status()
			if (status.Manager != nil) != tt.available || lookups != tt.lookups {
				t.Fatalf("manager status %+v and %d tag lookups", status.Manager, lookups)
			}
			if status.Manager != nil && *status.Manager != (Release{
				Version: "2.10.0", URL: releasesURL + managerRepo + "/releases/tag/v2.10.0",
			}) {
				t.Fatalf("wrong release %+v", status.Manager)
			}
			if status.Cloudflared == nil || status.Cloudflared.Version != "2026.12.2" {
				t.Fatal("cloudflared check did not run independently")
			}
		})
	}
}

func TestStatusOnlyReadsCachedIndependentResults(t *testing.T) {
	c := New("2.9.9")
	c.arch = "amd64"
	now := time.Now()
	c.now = func() time.Time { return now }
	calls := 0
	dockerState := 200
	c.client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		switch req.URL.String() {
		case githubAPI + managerRepo + "/releases/latest":
			return response(200, goodRelease), nil
		case githubAPI + cloudflaredRepo + "/releases/latest":
			return response(200, cloudflaredRelease), nil
		case dockerHubTag + "2.10.0":
			return response(dockerState, goodImage), nil
		default:
			return nil, fmt.Errorf("unexpected endpoint %s", req.URL)
		}
	})
	if s := c.Status(); s.Manager != nil || s.Cloudflared != nil || calls != 0 {
		t.Fatalf("Status performed an external check: %+v, %d", s, calls)
	}
	c.refresh(t.Context())
	first := c.Status()
	first.Manager.Version = "modified"
	if got := c.Status(); got.Manager.Version != "2.10.0" || calls != 3 {
		t.Fatalf("cached status is mutable or used the network: %+v, %d", got, calls)
	}
	now = now.Add(staleAfter)
	if got := c.Status(); got.Manager != nil || got.Cloudflared != nil || calls != 3 {
		t.Fatalf("stale status was shown or refreshed on request: %+v, %d", got, calls)
	}
	c.refresh(t.Context())
	dockerState = 404
	c.refresh(t.Context())
	if got := c.Status(); got.Manager != nil || got.Cloudflared == nil || calls != 9 {
		t.Fatalf("failed verification must clear only the affected notice: %+v, %d", got, calls)
	}
}

func TestRunChecksOnceThenStopsWithParent(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := New("dev")
	calls := 0
	c.client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.String() != githubAPI+cloudflaredRepo+"/releases/latest" {
			t.Fatalf("unexpected endpoint %s", req.URL)
		}
		cancel()
		return response(200, cloudflaredRelease), nil
	})
	c.Run(ctx)
	if calls != 1 {
		t.Fatalf("Run did not start promptly or did not stop: %d calls", calls)
	}
}

func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}
}
