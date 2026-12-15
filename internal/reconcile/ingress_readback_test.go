package reconcile

import (
	"context"
	"slices"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traefik"
)

// racingCF stands for someone editing the tunnel's routes in the Cloudflare
// dashboard right after this service's write lands.
type racingCF struct{ *fakeCF }

func (r racingCF) SetIngress(ctx context.Context, base, rules []cloudflare.IngressRule) error {
	if err := r.fakeCF.SetIngress(ctx, base, rules); err != nil {
		return err
	}
	r.mu.Lock()
	r.ingress = append([]cloudflare.IngressRule{{Hostname: "manual.example.com", Service: "http://elsewhere:80"}}, r.ingress...)
	r.mu.Unlock()
	return nil
}

// G6: a route write that someone overwrote seconds later shows as an
// incomplete sync, not a success, and DNS waits for the next sync.
func TestIngressIsReadBackAfterWriting(t *testing.T) {
	st, _, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src, cf := &fakeSource{}, newFakeCF()
	e := New(testConfig(), src, racingCF{cf}, st, nil)
	src.set([]traefik.Router{router("a", "Host(`a.example.com`)")}, nil)
	e.Poll(context.Background(), TriggerStartup, true)
	run := st.Snapshot().History[0]
	if run.Result == "success" {
		t.Fatalf("an overwritten route write counted as success: %+v", run.Operations)
	}
	if !slices.ContainsFunc(run.Operations, func(o store.Operation) bool {
		return o.Kind == "ingress" && o.Action == "verify" && o.Result == "failed"
	}) {
		t.Errorf("no failed read-back step: %+v", run.Operations)
	}
	if len(cf.records["zone1"]) != 0 {
		t.Error("DNS changed after the route write could not be confirmed")
	}
}
