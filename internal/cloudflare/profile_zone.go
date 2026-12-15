package cloudflare

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
)

// VerifyZoneBindings checks that the selected account owns each selected zone
// and that the operator's assigned domain lies inside that zone. The route
// assignment can be narrower than the zone, but never broader.
func (c *Client) VerifyZoneBindings(ctx context.Context, zones []config.Zone) error {
	for _, z := range zones {
		if !validID.MatchString(z.ID) {
			return errors.New("zone ID is invalid")
		}
		var record struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Account struct {
				ID string `json:"id"`
			} `json:"account"`
		}
		if _, err := c.do(ctx, http.MethodGet, "/zones/"+z.ID, nil, &record); err != nil {
			return err
		}
		name := config.NormalizeHost(record.Name)
		domain := config.NormalizeHost(z.Domain)
		if record.ID != z.ID || !strings.EqualFold(record.Account.ID, c.account) ||
			!config.ValidHostname(name) || (domain != name && !strings.HasSuffix(domain, "."+name)) {
			return errors.New("assigned domain does not belong to its selected Cloudflare zone and account")
		}
	}
	return nil
}
