package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/reconcile"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

type accessControlFake struct {
	fakeEngine
	lock sync.Mutex
	st   *store.Store
}

func (f *accessControlFake) Exclusive(fn func()) { f.lock.Lock(); defer f.lock.Unlock(); fn() }
func (*accessControlFake) AccessAvailable() bool { return true }
func (*accessControlFake) AccessPolicies(context.Context) ([]cloudflare.AllowPolicy, error) {
	return nil, nil
}
func (*accessControlFake) PreviewAccess(context.Context, string, string, string) (store.AccessEnrollment, cloudflare.AllowPolicy, error) {
	return store.AccessEnrollment{}, cloudflare.AllowPolicy{}, errors.New("legacy test fixture does not publish")
}
func (f *accessControlFake) SetDefaultAccess(_ context.Context, policy string) error {
	return f.st.Update(func(st *store.State) error {
		st.AccessDefault = store.AccessDefault{}
		if policy != "" {
			st.AccessDefault = store.AccessDefault{PolicyID: policy, PolicyDigest: "reviewed-policy"}
		}
		return nil
	})
}
func (*accessControlFake) PreviewManagedAccess(_ context.Context, host, policy string) (store.AccessEnrollment, cloudflare.AllowPolicy, error) {
	if host == "external.example.com" {
		return store.AccessEnrollment{}, cloudflare.AllowPolicy{}, errors.New("private provider details not to be returned")
	}
	return store.AccessEnrollment{Hostname: host, PolicyID: policy, PolicyDigest: "reviewed-policy"}, cloudflare.AllowPolicy{ID: policy, Name: "Lab members"}, nil
}
func (*accessControlFake) ApplyAccess(_ context.Context, enroll store.AccessEnrollment) error {
	if enroll.Hostname == "later.example.com" {
		return &cloudflare.APIError{Status: 429}
	}
	return nil
}
func (*accessControlFake) PreviewAccessRetirement(_ context.Context, _ string, _ string) (reconcile.AccessRetirement, error) {
	return reconcile.AccessRetirement{}, nil
}
func (*accessControlFake) ApplyAccessRetirement(_ context.Context, _ reconcile.AccessRetirement) error {
	return nil
}

func accessTestHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, testConfig("password", password), nil)
	e := &accessControlFake{st: h.store}
	s := New(Options{Config: testConfig("password", password), Store: h.store, Engine: e, Now: h.clock})
	h.srv = httptest.NewServer(s)
	opened := h.srv
	t.Cleanup(opened.Close)
	return h
}

func TestAccessControlsSourceAndCSRF(t *testing.T) {
	h := accessTestHarness(t)
	p := "/api/access/controls"
	if resp, _ := h.do(http.MethodGet, p, nil, nil); resp.StatusCode != 401 {
		t.Fatalf("signed-out status: %d", resp.StatusCode)
	}
	h.login()
	if resp, out := h.do(http.MethodGet, p, nil, nil); resp.StatusCode != 200 || out["hostModes"] == nil {
		t.Fatalf("control view: %d %v", resp.StatusCode, out)
	}
	in := map[string]string{"policyId": "lab"}
	for _, tc := range []map[string]string{nil, {"Origin": "https://wrong.invalid"}, {"Origin": h.srv.URL, csrfHeader: "expired"}} {
		if resp, _ := h.do(http.MethodPut, "/api/access/default", in, tc); resp.StatusCode != 403 {
			t.Fatalf("untrusted settings write: %d", resp.StatusCode)
		}
	}
	if h.store.Snapshot().AccessDefault.PolicyID != "" {
		t.Fatal("default changed after rejected request")
	}
	origin := map[string]string{"Origin": h.srv.URL}
	if resp, _ := h.do(http.MethodPut, "/api/access/default", in, origin); resp.StatusCode != 200 {
		t.Fatalf("default result: %d", resp.StatusCode)
	}
	if h.store.Snapshot().AccessDefault.PolicyID != "lab" {
		t.Fatal("scoped default not saved")
	}
	if resp, _ := h.do(http.MethodPut, "/api/access/exclusion", map[string]any{"hostname": "untracked.example.com", "excluded": true}, origin); resp.StatusCode != 409 {
		t.Fatalf("unchecked hostname could skip Access: %d", resp.StatusCode)
	}
	if len(h.store.Snapshot().AccessModes) != 0 {
		t.Fatal("exclusion leaked from failed request")
	}
}

func TestAccessBulkReviewApplyAndAuditAreBounded(t *testing.T) {
	h := accessTestHarness(t)
	h.login()
	origin := map[string]string{"Origin": h.srv.URL}
	pre := "/api/access/change-preview"
	apply := "/api/access/change-apply"
	invalid := []accessChangeInput{
		{Action: "bulk-protect", Hostnames: []string{"a.example.com", "A.EXAMPLE.COM"}},
		{Action: "make-public", Hostnames: []string{"a.example.com"}},
		{Action: "protect", Hostname: "*.example.com"},
	}
	for _, in := range invalid {
		// Build the client JSON with only the fields a real request sends.
		payload := map[string]any{"action": in.Action}
		if in.Hostname != "" {
			payload["hostname"] = in.Hostname
		}
		if in.Hostnames != nil {
			payload["hostnames"] = in.Hostnames
		}
		if resp, _ := h.do(http.MethodPost, pre, payload, origin); resp.StatusCode != 400 {
			t.Fatalf("accepted %v: %d", in, resp.StatusCode)
		}
	}
	resp, out := h.do(http.MethodPost, pre, map[string]any{"action": "bulk-protect", "hostnames": []string{"a.example.com", "external.example.com", "later.example.com"}, "policyId": "lab"}, origin)
	if resp.StatusCode != 200 || out["id"] == nil || len(out["entries"].([]any)) != 3 {
		t.Fatalf("bad preview: %d %v", resp.StatusCode, out)
	}
	if strings.Contains(out["entries"].([]any)[1].(map[string]any)["issue"].(string), "private provider") {
		t.Fatal("raw provider error returned")
	}
	review := out["id"].(string)
	if len(h.store.Snapshot().History) != 0 {
		t.Fatal("read-only preview mutated history")
	}
	// Use an independent signed-in session then restore the original session.
	oldClient, oldCSRF := h.client, h.csrf
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	h.client = &http.Client{Jar: jar, Timeout: 5 * time.Second}
	h.login()
	args := map[string]any{"reviewId": review, "confirm": true}
	if resp, _ := h.do(http.MethodPost, apply, args, origin); resp.StatusCode != 409 {
		t.Fatalf("cross-session got %d", resp.StatusCode)
	}
	h.client, h.csrf = oldClient, oldCSRF
	if resp, out = h.do(http.MethodPost, apply, args, origin); resp.StatusCode != 200 || len(out["entries"].([]any)) != 2 {
		t.Fatalf("review apply: %d %v", resp.StatusCode, out)
	}
	run := h.store.Snapshot().History[0]
	if run.Trigger != "access" || run.Result != "partial" || len(run.Operations) != 2 || run.Operations[0].Result != "success" ||
		run.Operations[1].Result != "failed" || !strings.Contains(run.Operations[1].Error, "rate limited") {
		t.Fatalf("wrong audit summary: %+v", run)
	}
	if resp, _ := h.do(http.MethodPost, apply, args, origin); resp.StatusCode != 409 {
		t.Fatalf("review reused: %d", resp.StatusCode)
	}
}

func TestAccessControlsRequiresExactPublicConfirmationAndProfileReview(t *testing.T) {
	now := time.Now()
	primary, unrelated := accessChangeReviews{}, accessChangeReviews{}
	id, _ := primary.add(accessChangeReview{action: "make-public", session: "s1", until: now.Add(time.Minute), targets: []accessChangeTarget{{host: "docs.example.com"}}}, now)
	for _, typed := range []string{"", "DOCS.EXAMPLE.COM", " docs.example.com", "other.example.com"} {
		if _, ok := primary.take(id, "s1", typed, now); ok {
			t.Fatalf("accepted mistyped confirmation: %q", typed)
		}
	}
	if _, ok := unrelated.take(id, "s1", "docs.example.com", now); ok {
		t.Fatal("cross-profile review was consumed")
	}
	if _, ok := primary.take(id, "s1", "docs.example.com", now.Add(time.Minute)); ok {
		t.Fatal("expired review accepted")
	}
	if _, ok := primary.take(id, "s1", "docs.example.com", now); !ok {
		t.Fatal("exact confirmation was not accepted")
	}
}
