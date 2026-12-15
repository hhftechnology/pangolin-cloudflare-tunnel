# Traffic: Cloudflare edge analytics

The **Traffic** tab shows estimates of HTTP activity at Cloudflare's edge
for hostnames currently managed by a tunnel profile. It does not measure
traffic inside the tunnel, requests reaching Pangolin, active connections
or raw TCP/UDP bytes. For example, a cache hit can count at the edge without
reaching an origin. The figures are not a billing meter.

## Configure read-only access

- Use the password-protected manager. Create a separate Cloudflare API token
  with Analytics Read on only the zones assigned to the profile. Do not reuse
  a DNS/Tunnel write token, connector run token, or Access token.
- For a UI-managed tunnel, enter it under **Settings → Tunnel profiles**.
  The field is write-only and stored with the encrypted profile. You can
  replace it without stopping the tunnel. A blank replacement keeps the
  current token. Revoke the old token in Cloudflare after rotating it.
  Back up the encrypted registry and its separate key before enabling this
  feature. A rollback to an older build may require the matching pre-feature
  registry because older versions do not understand the analytics field.
- For an environment-backed tunnel, set `CLOUDFLARE_ANALYTICS_TOKEN_FILE` to a
  privately mounted secret file, or supply `CLOUDFLARE_ANALYTICS_TOKEN`
  through your deployment's secret manager. Set an explicit `DOMAIN_NAME`
  for a single zone (or ordered `DOMAIN_NAMES` for several). Do not commit
  the token to Git or include it in support logs.
- A tunnel with no Analytics token stays functional; its chart data is
  unavailable. Analytics never changes ingress, DNS, Access policy or
  connector settings. Provider access is restricted to Cloudflare's
  official Analytics endpoint.

## Read the numbers

- **Last hour:** one-minute buckets. **Last 24 hours:** fifteen-minute
  buckets. **Last seven days:** one-hour buckets. The rate cards use the
  latest complete minute, allowing at least three minutes for ingestion.
  They are not real-time. The cache number counts Cloudflare cache hits
  when that analytics field is available.
- Counts and byte totals can be sampled estimates. Treat comparisons
  between different filters as approximate. **Partial** means at least one
  contributing scope is incomplete. **Stale** keeps the last known values
  when possible; it is not a zero. An unavailable cache count is not a miss.
- A hostname appears only from recorded ownership. On upgrade, an old
  record gains a start date on the first confirmed reconciliation. On a
  move, the new profile starts counting from its own confirmed ownership;
  a bucket spanning the cutover is omitted, and earlier history is not
  reassigned. Exact names beat one-label wildcard matches. A deactivated
  profile does not contribute, even if its connector still serves traffic.
- Shared Cloudflare zones can reuse one provider read. Each profile still
  receives only its own managed hostnames. Aggregates live in bounded
  memory. The manager does not collect request paths, IPs, headers or raw
  request records. Queries stop about ten minutes after the last visible
  Traffic tab poll; loading the ordinary dashboard does not start them.

## Verification and limits

The Go suite uses local provider fixtures; the browser suite uses the local
dashboard. Validate zone permissions and field availability with a scoped
read-only token before a real rollout. For the provider's behavior and
per-zone limits, see [Cloudflare's GraphQL migration guide](https://developers.cloudflare.com/analytics/graphql-api/migration-guides/zone-analytics/)
and [Analytics limits](https://developers.cloudflare.com/analytics/graphql-api/limits/).
Traefik origin measurement and cloudflared concurrency are not part of this
release.
