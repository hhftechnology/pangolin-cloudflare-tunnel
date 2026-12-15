package reconcile

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
)

type replacementFaultProvider struct {
	*fakeCF
	fault string
}

func (p *replacementFaultProvider) DeleteDNS(ctx context.Context, zone, id string) error {
	if err := p.fakeCF.DeleteDNS(ctx, zone, id); err != nil {
		return err
	}
	switch p.fault {
	case "changed":
		p.add(zone, cloudflare.DNSRecord{Type: "AAAA", Name: "dual.example.com", Content: "2001:db8::8"})
	case "read failed":
		p.failRead["dns:"+zone] = errors.New("provider unavailable")
	case "delete committed":
	default:
		return nil
	}
	return context.DeadlineExceeded
}

func (p *replacementFaultProvider) UpdateDNS(ctx context.Context, zone, id string, rec cloudflare.DNSRecord) error {
	if err := p.fakeCF.UpdateDNS(ctx, zone, id, rec); err != nil {
		return err
	}
	if p.fault == "update committed" {
		return context.DeadlineExceeded
	}
	return nil
}

func TestAmbiguousAddressReplacementVerifiesBeforeRecovery(t *testing.T) {
	for _, tc := range []struct {
		name  string
		want  string
		calls []string
	}{
		{"delete committed", "put back and verified", []string{"delete:dual.example.com", "create:dual.example.com"}},
		{"update committed", "", []string{"delete:dual.example.com", "update:dual.example.com"}},
		{"changed", "DNS changed; no compensating writes made", []string{"delete:dual.example.com"}},
		{"read failed", "outcome uncertain", []string{"delete:dual.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const host = "dual.example.com"
			cfg := testConfig()
			cf := newFakeCF()
			cf.add("zone1",
				cloudflare.DNSRecord{Type: "A", Name: host, Content: "192.0.2.5", TTL: 300},
				cloudflare.DNSRecord{Type: "AAAA", Name: host, Content: "2001:db8::5", TTL: 300,
					Proxied: ptr(false), Comment: "fixture", Tags: []string{"fixture:owner"}, Settings: []byte(`{"ipv4_only":false}`)},
			)
			prior := slices.Clone(cf.records["zone1"])
			changes := planHost(cfg, cfg.Zones[0], host, target, prior)
			if len(changes) != 1 || changes[0].Action != "replace" {
				t.Fatalf("fixture did not plan a dual-stack replacement: %v", changes)
			}
			provider := &replacementFaultProvider{fakeCF: cf, fault: tc.name}
			rec := cloudflare.DNSRecord{
				Type: "CNAME", Name: host, Content: target, Proxied: ptr(true), TTL: 1,
				Comment: "Managed by pangolin-cloudflare-tunnel",
			}
			err := replace(t.Context(), provider, changes[0], rec)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("unexpected replacement result: %v", err)
			}
			if writes := cf.takeCalls(); !slices.Equal(writes, tc.calls) {
				t.Fatalf("unexpected provider writes: %v", writes)
			}
			found := cf.records["zone1"]
			switch tc.name {
			case "delete committed":
				if len(found) != 2 || !sameAddress(found[1], prior[1], false) || !sameAddress(found[0], prior[0], true) {
					t.Fatalf("did not restore the original addresses and metadata: %+v", found)
				}
			case "update committed":
				if len(found) != 1 || !sameAddress(found[0], rec, false) {
					t.Fatalf("confirmed conversion was not retained: %+v", found)
				}
			case "changed":
				if len(found) != 2 || found[1].Content != "2001:db8::8" {
					t.Fatalf("concurrent record was not left alone: %+v", found)
				}
			}
		})
	}
}

func TestPlanWillNotConvertUnfamiliarMultiRecordSets(t *testing.T) {
	cfg := testConfig()
	for _, types := range [][]string{{"A", "A"}, {"A", "AAAA", "AAAA"}, {"A", "TXT"}, {"A", "CNAME"}} {
		var records []cloudflare.DNSRecord
		for _, kind := range types {
			records = append(records, cloudflare.DNSRecord{Type: kind, Name: "app.example.com"})
		}
		got := planHost(cfg, cfg.Zones[0], "app.example.com", target, records)
		if len(got) != 1 || got[0].Action != "conflict" || len(got[0].Remove) != 0 {
			t.Fatalf("%v: unsafe replacement planned: %+v", types, got)
		}
	}
}
