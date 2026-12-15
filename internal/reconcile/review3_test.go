package reconcile

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
)

func TestRemovalLimitCountsWholeHostsWithRetainedPaths(t *testing.T) {
	cfg := testConfig()
	cfg.MaxRemovePercent = 50
	e, src, cf, st := newEngine(t, cfg)
	publish(t, e, src, manyRouters("a", "b", "c")...)
	for _, name := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		cf.ingress = slices.Insert(cf.ingress, 0, cloudflare.IngressRule{Hostname: name, Path: "^/admin", Service: "http_status:403"})
	}
	cf.takeCalls()
	src.set(nil, nil)
	p, err := e.Preview(t.Context())
	if err != nil || !slices.Equal(p.IngressRemoved, []string{"a.example.com", "b.example.com", "c.example.com"}) ||
		len(p.IngressKept) != 3 || len(p.DNS) != 0 {
		t.Fatalf("unexpected preview: %+v, %v", p, err)
	}
	if e.Poll(t.Context(), TriggerChange, false) || st.Snapshot().History[0].Result != "held" {
		t.Fatal("automatic sync did not hold the three managed removals")
	}
	if got := cf.takeCalls(); len(got) != 0 {
		t.Fatalf("held sync wrote %v", got)
	}
}

func TestArrangePreservesFirstMatchAndHoldsAmbiguity(t *testing.T) {
	const deny = "http_status:403"
	global := cloudflare.IngressRule{Path: "^/admin", Service: deny}
	wildPath := cloudflare.IngressRule{Hostname: "*.example.com", Path: "^/staff", Service: "http://staff"}
	exact := cloudflare.IngressRule{Hostname: "a.example.com", Service: "http://app"}
	catch := cloudflare.IngressRule{Service: "http_status:404"}
	before := []cloudflare.IngressRule{global, wildPath, exact, catch}
	first := func(rules []cloudflare.IngressRule, host, path string) string {
		t.Helper()
		for _, r := range rules {
			if (r.Hostname == "" || cloudflare.AccessOverlap(r.Hostname, host)) &&
				(r.Path == "" || regexp.MustCompile(r.Path).MatchString(path)) {
				return r.Service
			}
		}
		return ""
	}
	after, err := Arrange([]cloudflare.IngressRule{exact, {Hostname: "b.example.com", Service: "http://other"}, catch},
		[]cloudflare.IngressRule{global, wildPath}, before)
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range [][2]string{{"a.example.com", "/admin"}, {"a.example.com", "/staff"}, {"a.example.com", "/"}, {"b.example.com", "/staff"}} {
		if got, want := first(after, req[0], req[1]), first(before, req[0], req[1]); got != want {
			t.Fatalf("%v changed from %s to %s", req, want, got)
		}
	}
	if got := first(after, "b.example.com", "/"); got != "http://other" {
		t.Fatalf("new route did not serve ordinary traffic: %s", got)
	}
	wild := cloudflare.IngressRule{Hostname: "*.example.com", Service: "http://fallback"}
	if _, err := Arrange([]cloudflare.IngressRule{exact, catch},
		[]cloudflare.IngressRule{wild, wildPath}, []cloudflare.IngressRule{wild, wildPath, catch}); err == nil {
		t.Fatal("ambiguous insertion would reorder existing rules")
	}
}

func TestOrdinaryDNSMutationsLeaveChangedRecordsUntouched(t *testing.T) {
	for _, remove := range []bool{false, true} {
		label := "update"
		if remove {
			label = "delete"
		}
		t.Run(label, func(t *testing.T) {
			cfg := testConfig()
			cfg.DNSOverwrite = false
			e, src, cf, _ := newEngine(t, cfg)
			name := "a.example.com"
			if !remove {
				publish(t, e, src, manyRouters("a")...)
				cf.records["zone1"][0].Proxied = ptr(false)
			} else {
				cf.add("zone1", cloudflare.DNSRecord{Type: "CNAME", Name: name, Content: target, Proxied: ptr(true)})
			}
			p, err := e.Preview(t.Context())
			if err != nil || len(p.DNS) != 1 || p.DNS[0].Action != label {
				t.Fatalf("unexpected plan %+v, %v", p, err)
			}
			cf.takeCalls()
			cf.records["zone1"][0].Content = "operator-change.example.net"
			ops, err := Apply(t.Context(), cf, cfg, p, e.log)
			if err != nil || len(ops) != 1 || ops[0].Result != "failed" {
				t.Fatalf("operations %+v, %v", ops, err)
			}
			if len(cf.takeCalls()) != 0 || cf.records["zone1"][0].Content != "operator-change.example.net" {
				t.Fatal("ordinary DNS mutation overwrote or removed a concurrent edit")
			}
		})
	}
}

func TestOrderedIngressComparisonNormalizesProviderObjectKeys(t *testing.T) {
	provider := []cloudflare.IngressRule{
		{Hostname: "a.example.com", Service: "http://app", OriginRequest: &cloudflare.OriginRequest{
			Access: json.RawMessage(`{"required":true,"teamName":"fixture","audTag":["aud"]}`),
		}},
		{Service: "http_status:404"},
	}
	reordered := slices.Clone(provider)
	o := *reordered[0].OriginRequest
	o.Access = json.RawMessage(`{"audTag":["aud"],"teamName":"fixture","required":true}`)
	reordered[0].OriginRequest = &o
	if changed, _, _ := DiffIngress(provider, reordered); changed || !cloudflare.SameIngress(provider, reordered) {
		t.Fatal("different JSON key order was mistaken for ingress drift")
	}
	out, err := mergeManagedIngress(testConfig(), provider, reordered, []string{"a.example.com"})
	if err != nil || string(out[0].OriginRequest.Access) != string(o.Access) {
		t.Fatalf("merge discarded the provider's equivalent Access object: %+v, %v", out, err)
	}
	o.Access = json.RawMessage(`{"audTag":["other"],"teamName":"fixture","required":true}`)
	if cloudflare.SameIngress(provider, reordered) {
		t.Fatal("actual audience drift did not compare unequal")
	}
}

func TestSyncDoesNotRewriteEquivalentAccessIngress(t *testing.T) {
	e, _, cf, _ := accessFixture(t)
	if err := e.ApplyAccess(t.Context(), previewFixture(t, e)); err != nil {
		t.Fatal(err)
	}
	cf.takeCalls()
	r := &cf.ingress[0]
	r.OriginRequest.Access = json.RawMessage(`{"audTag":["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"],"teamName":"test-team","required":true}`)
	if !e.Poll(t.Context(), TriggerSchedule, true) {
		t.Fatal("schedule should refresh verified ingress")
	}
	if calls := cf.takeCalls(); len(calls) != 0 {
		t.Fatalf("unchanged Access configuration wrote %v", calls)
	}
}

// The simulated provider reserializes the raw Access JSON when writing
// an unrelated hostname, exercising post-PUT verification before DNS.
type keyOrderProvider struct{ *fakeCF }

func (f keyOrderProvider) SetIngress(ctx context.Context, base, wanted []cloudflare.IngressRule) error {
	if err := f.fakeCF.SetIngress(ctx, base, wanted); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, r := range f.ingress {
		if r.OriginRequest == nil || len(r.OriginRequest.Access) == 0 {
			continue
		}
		var gate cloudflare.AccessOrigin
		if err := json.Unmarshal(r.OriginRequest.Access, &gate); err != nil {
			return err
		}
		serialized, err := json.Marshal(struct {
			AudTag   []string `json:"audTag"`
			TeamName string   `json:"teamName"`
			Required bool     `json:"required"`
		}{gate.AUDTag, gate.TeamName, gate.Required})
		if err != nil {
			return err
		}
		copy := *r.OriginRequest
		copy.Access = serialized
		f.ingress[i].OriginRequest = &copy
	}
	return nil
}

func TestAutomaticSyncVerifiesProtectedIngressAfterProviderReordersKeys(t *testing.T) {
	e, _, cf, _ := accessFixture(t)
	if err := e.ApplyAccess(t.Context(), previewFixture(t, e)); err != nil {
		t.Fatal(err)
	}
	cf.takeCalls()
	e.cf = keyOrderProvider{cf}
	e.src = accessSource{routers: manyRouters("unrelated")}
	if !e.Poll(t.Context(), TriggerChange, false) {
		t.Fatalf("automatic sync did not accept equivalent Access ingress: %+v", e.store.Snapshot().History)
	}
	if got := cf.takeCalls(); !slices.Equal(got, []string{"set-ingress", "create:unrelated.example.com"}) {
		t.Fatalf("unexpected writes %v", got)
	}
}
