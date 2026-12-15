package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

func TestAccessReviewNeedsSameSessionAndExpires(t *testing.T) {
	var reviews accessReviews
	now := time.Now()
	val := accessReview{preview: store.AccessEnrollment{Hostname: "new.example.com"}, session: "first-session", until: now.Add(accessReviewTTL)}
	id, ok := reviews.add(val, now)
	if !ok {
		t.Fatal("review not issued")
	}
	if _, ok := reviews.take(id, "second-session", now); ok {
		t.Fatal("another session reused the preview")
	}
	got, ok := reviews.take(id, "first-session", now)
	if !ok || got.Hostname != "new.example.com" {
		t.Fatal("correct session lost its preview")
	}
	if _, ok := reviews.take(id, "first-session", now); ok {
		t.Fatal("same review submitted twice")
	}
	id, _ = reviews.add(val, now)
	if _, ok := reviews.take(id, "first-session", val.until); ok {
		t.Fatal("expired review accepted")
	}
}

func TestAccessEndpointsRemainDisabledWithoutPasswordAndConfiguredProvider(t *testing.T) {
	for _, mode := range []string{"password", "none"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t, testConfig(mode, password), nil)
			if mode == "password" {
				resp, _ := h.do(http.MethodGet, "/api/access/policies", nil, nil)
				if resp.StatusCode != 401 {
					t.Fatalf("signed-out status %d", resp.StatusCode)
				}
				h.login()
			}
			resp, _ := h.do(http.MethodGet, "/api/access/policies", nil, nil)
			if resp.StatusCode != 403 {
				t.Fatalf("unavailable feature status %d", resp.StatusCode)
			}
		})
	}
}
