package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
)

func addressRecords(ctx context.Context, cf Provider, change DNSChange) ([]cloudflare.DNSRecord, error) {
	all, err := cf.DNSRecords(ctx, change.ZoneID)
	if err != nil {
		return nil, err
	}
	name := config.NormalizeHost(change.Name)
	var records []cloudflare.DNSRecord
	for _, r := range all {
		if (r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME") && config.NormalizeHost(r.Name) == name {
			records = append(records, r)
		}
	}
	return records, nil
}

func sameAddress(a, b cloudflare.DNSRecord, includeID bool) bool {
	if !includeID {
		a.ID, b.ID = "", ""
	}
	a.Name, b.Name = config.NormalizeHost(a.Name), config.NormalizeHost(b.Name)
	if a.Type == "CNAME" && b.Type == "CNAME" {
		a.Content, b.Content = config.NormalizeHost(a.Content), config.NormalizeHost(b.Content)
	}
	// Cloudflare can reorder tag lists.
	a.Tags, b.Tags = slices.Sorted(slices.Values(a.Tags)), slices.Sorted(slices.Values(b.Tags))
	// Settings are compared by value: key order and spacing can differ
	// between Cloudflare's list and single-record answers.
	if !sameSettings(a.Settings, b.Settings) {
		return false
	}
	a.Settings, b.Settings = nil, nil
	return reflect.DeepEqual(a, b)
}

func sameSettings(a, b json.RawMessage) bool {
	var x, y any
	if len(bytes.TrimSpace(a)) > 0 {
		if json.Unmarshal(a, &x) != nil {
			return bytes.Equal(a, b)
		}
	}
	if len(bytes.TrimSpace(b)) > 0 {
		if json.Unmarshal(b, &y) != nil {
			return bytes.Equal(a, b)
		}
	}
	empty := func(v any) bool {
		m, ok := v.(map[string]any)
		return v == nil || (ok && len(m) == 0)
	}
	if empty(x) && empty(y) {
		return true
	}
	return reflect.DeepEqual(x, y)
}

// verifyDNSMutation checks the identity and settings of the record behind
// the ID immediately before an ordinary update or delete. Cloudflare does
// not offer a conditional mutation here; do not retry a stale operation.
func verifyDNSMutation(ctx context.Context, cf Provider, change DNSChange) error {
	if change.base.ID == "" || change.base.ID != change.RecordID {
		return errors.New("DNS change lacks its original record snapshot")
	}
	type reader interface {
		DNSRecord(context.Context, string, string) (cloudflare.DNSRecord, error)
	}
	if lookup, ok := cf.(reader); ok {
		record, err := lookup.DNSRecord(ctx, change.ZoneID, change.RecordID)
		if err != nil {
			return fmt.Errorf("verify DNS before changing the record: %w", err)
		}
		if sameAddress(change.base, record, true) {
			return nil
		}
	} else {
		records, err := addressRecords(ctx, cf, change)
		if err != nil {
			return fmt.Errorf("verify DNS before changing the record: %w", err)
		}
		if slices.ContainsFunc(records, func(r cloudflare.DNSRecord) bool { return sameAddress(change.base, r, true) }) {
			return nil
		}
	}
	return errors.New("DNS record changed since planning; left untouched")
}

// missingOriginals validates all same-name address records against the
// expected snapshot. It never interprets an unrelated record as ours.
func missingOriginals(original, found []cloudflare.DNSRecord, allowedMissing int) ([]cloudflare.DNSRecord, bool) {
	if len(found) > len(original) {
		return nil, false
	}
	matched := make([]bool, len(original))
	for _, r := range found {
		i := slices.IndexFunc(original, func(o cloudflare.DNSRecord) bool {
			return o.ID == r.ID && sameAddress(o, r, true)
		})
		if i < 0 || matched[i] {
			return nil, false
		}
		matched[i] = true
	}
	var missing []cloudflare.DNSRecord
	for i, o := range original {
		if !matched[i] {
			if i == 0 || i > allowedMissing {
				return nil, false
			}
			missing = append(missing, o)
		}
	}
	return missing, true
}

// replace removes the conflicting records and repoints the original record.
// A transport error can be returned after the provider committed either
// action. Trust readback, not the transport error, before compensating.
func replace(ctx context.Context, cf Provider, c DNSChange, rec cloudflare.DNSRecord) error {
	original := append([]cloudflare.DNSRecord{c.base}, c.Remove...)
	if c.base.ID == "" || c.base.ID != c.RecordID {
		return errors.New("DNS replacement lacks its original record snapshot")
	}
	start, err := addressRecords(ctx, cf, c)
	if err != nil {
		return fmt.Errorf("verify DNS before replacing records: %w", err)
	}
	if _, ok := missingOriginals(original, start, 0); !ok {
		return errors.New("DNS changed since planning; no records were replaced")
	}
	recover := func(cause error, attempted int, updateAttempted bool) error {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTimeout)
		defer cancel()
		found, err := addressRecords(rctx, cf, c)
		if err != nil {
			return fmt.Errorf("%w; replacement outcome uncertain: could not verify current DNS: %w", cause, err)
		}
		if updateAttempted && len(found) == 1 {
			expected := rec
			expected.ID = c.RecordID
			// A provider can attach default settings; they aren't set by
			// this conversion and don't determine where the record points.
			expected.Settings = found[0].Settings
			if sameAddress(expected, found[0], true) {
				return nil
			}
		}
		missing, ok := missingOriginals(original, found, attempted)
		if !ok {
			return fmt.Errorf("%w; replacement outcome uncertain: DNS changed; no compensating writes made", cause)
		}
		if len(missing) == 0 {
			return cause
		}
		// Only add originals confirmed absent. Before each additional
		// recreation, observe the preceding result and reject drift.
		for len(missing) > 0 {
			r := missing[0]
			r.ID = ""
			created, createErr := cf.CreateDNS(rctx, c.ZoneID, r)
			found, err = addressRecords(rctx, cf, c)
			if err != nil {
				return fmt.Errorf("%w; restoration outcome uncertain: could not verify current DNS: %w", cause, errors.Join(createErr, err))
			}
			if created.ID == "" || createErr != nil {
				// The recreation itself could have completed despite
				// the error. Accept only one exact replacement value.
				for _, observed := range found {
					if !slices.ContainsFunc(original, func(o cloudflare.DNSRecord) bool { return o.ID == observed.ID }) &&
						sameAddress(r, observed, false) {
						if created.ID != "" {
							return fmt.Errorf("%w; restoration outcome uncertain: multiple possible records", cause)
						}
						created.ID = observed.ID
					}
				}
			}
			if created.ID == "" {
				return fmt.Errorf("%w; restoration outcome uncertain: removed record not confirmed", errors.Join(cause, createErr))
			}
			i := slices.IndexFunc(original, func(o cloudflare.DNSRecord) bool { return o.ID == missing[0].ID })
			original[i].ID = created.ID
			missing, ok = missingOriginals(original, found, attempted)
			if !ok || slices.ContainsFunc(missing, func(o cloudflare.DNSRecord) bool { return o.ID == created.ID }) {
				return fmt.Errorf("%w; restoration outcome uncertain: DNS changed during recovery", cause)
			}
		}
		return fmt.Errorf("%w; the removed records were put back and verified", cause)
	}
	for i, r := range c.Remove {
		if err := cf.DeleteDNS(ctx, c.ZoneID, r.ID); err != nil {
			return recover(err, i+1, false)
		}
	}
	if err := cf.UpdateDNS(ctx, c.ZoneID, c.RecordID, rec); err != nil {
		return recover(err, len(c.Remove), true)
	}
	return nil
}
