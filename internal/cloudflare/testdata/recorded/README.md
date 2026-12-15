# Recorded Cloudflare answers

Real answers from Cloudflare's v4 API, recorded on 15 December 2026 against
a throwaway tunnel and two CNAME records under a test subdomain. The tunnel
and records were deleted right after. Account, zone, tunnel and record IDs
and the domain are replaced with placeholders; nothing else is changed,
except that `error-no-catch-all.json` keeps only the error code and message
of the HTTP 400 answer.

`recorded_test.go` replays them through the real client, so a change in the
client that no longer reads Cloudflare's actual answers fails the tests.

| File | Request |
| --- | --- |
| tunnel.json | GET /accounts/{account}/cfd_tunnel/{tunnel} |
| configuration-new.json | GET .../configurations, new tunnel (config is null) |
| configuration.json | GET .../configurations after a PUT with four rules |
| error-no-catch-all.json | PUT .../configurations without a catch-all (HTTP 400) |
| dns-create.json | POST /zones/{zone}/dns_records |
| dns-page-1.json, dns-page-2.json | GET /zones/{zone}/dns_records, one per page |
| dns-delete.json | DELETE /zones/{zone}/dns_records/{id} |

Also seen while recording: writing back the configuration exactly as read
does not create a new version (it stays at 1).
