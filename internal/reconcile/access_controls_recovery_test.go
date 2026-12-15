package reconcile

import (
	"slices"
	"strings"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

func TestUnpublishPersistsAcrossRestartAndSourceRediscovery(t *testing.T) {
	e, access, cf, dir := retirementFixture(t)
	e.src = managedSource(protectedFixture)
	r, err := e.PreviewAccessRetirement(t.Context(), protectedFixture, AccessUnpublish)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ApplyAccessRetirement(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	st, _, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e = New(e.cfg, e.src, cf, st, nil)
	e.UseAccess(access)
	cf.takeCalls()
	for range 2 {
		if _, err := e.SyncNow(t.Context(), TriggerManual); err != nil {
			t.Fatal(err)
		}
	}
	if st.Snapshot().AccessModes[protectedFixture] != "unpublished" ||
		slices.ContainsFunc(cf.ingress, func(r cloudflare.IngressRule) bool { return r.Hostname == protectedFixture }) ||
		slices.ContainsFunc(cf.records["zone1"], func(r cloudflare.DNSRecord) bool { return r.Name == protectedFixture }) ||
		len(cf.calls) != 0 || access.deleted != 1 {
		t.Fatalf("retired route escaped its durable hold: %+v", cf.calls)
	}
}

func TestMakePublicDoesNotOverrideNewExternalAccessCoverage(t *testing.T) {
	e, access, cf, _ := retirementFixture(t)
	r := retirePreview(t, e, AccessMakePublic)
	if err := e.ApplyAccessRetirement(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	access.apps = []cloudflare.AccessApp{{ID: "outside", Name: "another operator's app", Type: "self_hosted", Domain: "*.example.com", Audience: strings.Repeat("a", 64)}}
	cf.takeCalls()
	run, err := e.SyncNow(t.Context(), TriggerManual)
	if err == nil || run.Result != "failed" || len(cf.calls) != 0 || access.deleted != 1 || len(access.apps) != 1 {
		t.Fatalf("external Access coverage was not held: error %v, run %+v, writes %v", err, run, cf.calls)
	}
}

func TestQueuedPublicRouteHoldsIfTheApprovedOriginChanges(t *testing.T) {
	e, _, cf, dir := retirementFixture(t)
	if err := e.ApplyAccessRetirement(t.Context(), retirePreview(t, e, AccessMakePublic)); err != nil {
		t.Fatal(err)
	}
	if err := e.store.Update(func(st *store.State) error {
		st.Rules[0].Service = "http://different-origin:8080"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reopened, _, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e.store = reopened
	cf.takeCalls()
	run, err := e.SyncNow(t.Context(), TriggerManual)
	if err == nil || run.Result != "failed" || len(cf.calls) != 0 {
		t.Fatalf("a different origin could be published without review: error %v, writes %v", err, cf.calls)
	}
}
