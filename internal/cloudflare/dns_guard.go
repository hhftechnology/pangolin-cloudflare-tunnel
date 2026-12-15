package cloudflare

import (
	"context"
	"errors"
	"net/http"
)

// DNSRecord reads one DNS record for an immediate pre-write identity check.
func (c *Client) DNSRecord(ctx context.Context, zoneID, recordID string) (DNSRecord, error) {
	path, err := dnsPath(zoneID)
	if err != nil {
		return DNSRecord{}, err
	}
	if !validID.MatchString(recordID) {
		return DNSRecord{}, errors.New("cloudflare record ID is invalid")
	}
	var out DNSRecord
	_, err = c.do(ctx, http.MethodGet, path+"/"+recordID, nil, &out)
	return out, err
}
