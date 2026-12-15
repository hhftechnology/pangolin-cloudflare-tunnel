package cloudflare

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAccessAdapterContract(t *testing.T) {
	aud := strings.Repeat("a", 64)
	policy := `{"id":"staff","name":"Staff","decision":"allow","include":[{"email_domain":{"domain":"example.com"}}]}`
	app := `{"id":"app","name":"pct-marker","type":"self_hosted","domain":"photos.example.com","destinations":[{"type":"public","uri":"photos.example.com"}],"aud":"` + aud + `"}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		result := ""
		switch r.Method + " " + r.URL.Path {
		case "GET /accounts/acct/access/policies":
			result = "[" + policy + `,{"id":"open","name":"Rejected broad rule","decision":"allow","include":[{"everyone":{}}]}]`
		case "GET /accounts/acct/access/policies/staff":
			result = policy
		case "GET /accounts/acct/access/apps":
			result = "[" + app + "]"
		case "GET /zones/zone/access/apps":
			result = "[" + app + "]"
		case "POST /accounts/acct/access/apps":
			var in struct {
				Name         string              `json:"name"`
				Type         string              `json:"type"`
				Domain       string              `json:"domain"`
				Destinations []AccessDestination `json:"destinations"`
				Policies     []struct {
					ID         string `json:"id"`
					Precedence int    `json:"precedence"`
				} `json:"policies"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Name != "pct-marker" || in.Type != "self_hosted" ||
				in.Domain != "photos.example.com" || len(in.Destinations) != 1 || in.Destinations[0].URI != in.Domain ||
				len(in.Policies) != 1 || in.Policies[0].ID != "staff" || in.Policies[0].Precedence != 1 {
				t.Error("unexpected application request")
				w.WriteHeader(400)
				return
			}
			result = app
		case "GET /accounts/acct/access/apps/app":
			result = app
		case "GET /accounts/acct/access/apps/app/policies":
			result = `[{"id":"staff","decision":"allow"}]`
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		_, _ = fmt.Fprintf(w, `{"success":true,"result":%s}`, result)
	}))
	defer s.Close()
	c := New(s.URL, "fixture-only", "acct", "tunnel")
	p, err := c.AllowPolicies(t.Context())
	if err != nil || len(p) != 1 || p[0].ID != "staff" {
		t.Fatalf("eligible policy contract: %v %v", p, err)
	}
	got, digest, err := c.ReviewAllowPolicy(t.Context(), "staff")
	if err != nil || got.ID != "staff" || len(digest) != 64 {
		t.Fatalf("policy snapshot: %v %v", got, err)
	}
	if err := c.CreateAccessApp(t.Context(), "photos.example.com", "pct-marker", "staff"); err != nil {
		t.Fatal(err)
	}
	apps, err := c.CoveringAccessApps(t.Context(), "zone", "photos.example.com")
	if err != nil || len(apps) != 1 {
		t.Fatalf("scope should dedupe exact ID: %v %v", apps, err)
	}
	created, err := c.VerifyAccessApp(t.Context(), "app", "photos.example.com", "pct-marker", "staff")
	if err != nil || created.Audience != aud {
		t.Fatalf("application readback: %v %v", created.ID, err)
	}
}

func TestAccessOverlapScope(t *testing.T) {
	const name = "photos.lab.example.com"
	for _, scope := range []string{name, name + "/private", "*.lab.example.com", "https://" + name + "/embedded", "*"} {
		if !AccessOverlap(scope, name) {
			t.Errorf("missing scope overlap: %s", scope)
		}
	}
	if AccessOverlap("another.lab.example.com", name) || AccessOverlap("*.photos.lab.example.com", name) {
		t.Fatal("disjoint destinations were mistaken for covering the exact hostname")
	}
}

func TestAccessPolicyRejectsNonAllowAndUnsupportedMembership(t *testing.T) {
	for _, body := range []string{
		`{"id":"p","name":"p","decision":"bypass","include":[{"email_domain":{"domain":"example.com"}}]}`,
		`{"id":"p","name":"p","decision":"non_identity","include":[{"email_domain":{"domain":"example.com"}}]}`,
		`{"id":"p","name":"p","decision":"allow","include":[{"everyone":{}}]}`,
		`{"id":"p","name":"p","decision":"allow","reusable":false,"include":[{"email":{"email":"person@example.com"}}]}`,
		`{"id":"p","name":"p","decision":"allow","include":[{"group":{"id":"nested"}}]}`,
	} {
		var p accessPolicy
		if err := json.Unmarshal([]byte(body), &p); err != nil || p.eligible() {
			t.Fatalf("unsupported policy eligible: %v", err)
		}
	}
}

func TestAccessRemovalAdapterRechecksSpecificApplication(t *testing.T) {
	for _, expected := range []string{"matching", "different audience", "wrong response id", "existing foreign"} {
		t.Run(expected, func(t *testing.T) {
			aud := strings.Repeat("a", 64)
			var deleted bool
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				result := ""
				switch r.Method + " " + r.URL.Path {
				case "GET /accounts/acct/access/apps/app":
					if deleted {
						http.NotFound(w, r)
						return
					}
					marker := "pct-marker"
					if expected == "existing foreign" {
						marker = "external"
					}
					result = fmt.Sprintf(`{"id":"app","name":%q,"type":"self_hosted","domain":"photos.example.com","aud":%q}`, marker, aud)
				case "GET /accounts/acct/access/apps/app/policies":
					result = `[{"id":"staff","decision":"allow"}]`
				case "DELETE /accounts/acct/access/apps/app":
					if expected != "matching" && expected != "wrong response id" {
						t.Error("deletion was attempted for a changed app")
					}
					deleted = true
					result = `{"id":"app"}`
					if expected == "wrong response id" {
						result = `{"id":"other"}`
					}
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				_, _ = fmt.Fprintf(w, `{"success":true,"result":%s}`, result)
			}))
			defer api.Close()
			c := New(api.URL, "fixture-only", "acct", "tunnel")
			if exists, err := c.AccessAppExists(t.Context(), "app"); err != nil || !exists {
				t.Fatalf("expected app before delete: %v %v", exists, err)
			}
			requestAudience := aud
			if expected == "different audience" {
				requestAudience = strings.Repeat("b", 64)
			}
			err := c.DeleteAccessApp(t.Context(), "app", "photos.example.com", "pct-marker", "staff", requestAudience)
			if (expected == "matching") != (err == nil) {
				t.Fatalf("unexpected delete result: %v", err)
			}
			want := expected == "different audience" || expected == "existing foreign"
			if exists, err := c.AccessAppExists(t.Context(), "app"); err != nil || exists != want {
				t.Fatalf("expected app exists=%v after delete, got %v %v", want, exists, err)
			}
		})
	}
}

func TestAccessExactRejectsDestinationOverrides(t *testing.T) {
	const host = "photos.example.com"
	base := `{"id":"app","name":"pct-marker","type":"self_hosted","domain":"photos.example.com","aud":"` + strings.Repeat("a", 64) + `","destinations":[{"type":"public","uri":"photos.example.com"`
	for _, test := range []struct {
		name, extras string
		exact        bool
	}{
		{"absent", "", true},
		{"empty", `,"overrides":[]`, true},
		{"public override", `,"overrides":[{"behavior":"public","path_pattern":"/health/*"}]`, false},
		{"unknown override", `,"overrides":[{"behavior":"future","path_pattern":"/other"}]`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var app AccessApp
			if err := json.Unmarshal([]byte(base+test.extras+`}]`+"}"), &app); err != nil {
				t.Fatal(err)
			}
			if !app.Covers(host) || app.Exact(host, "pct-marker") != test.exact {
				t.Fatal("application coverage or exact-protection verification misclassified an override")
			}
		})
	}
}
