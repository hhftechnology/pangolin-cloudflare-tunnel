# Changelog

## Unreleased

### Added

- Merging a pull request from `dev` into `main` releases the next version: the minor number goes up by one unless the pull request has a `release:major` or `release:patch` label. The GitHub release lists the merged pull requests.

## 2.1.0

The Go rewrite. It was planned as 2.0.0, but that tag was already taken by the December 2025 release.

### Added

- An opt-in [Traffic tab](docs/traffic.md) for read-only Cloudflare edge analytics by tunnel, domain, and hostname.

- A web dashboard, off unless `DASHBOARD_PASSWORD` is set: tunnel health, every hostname with its state and DNS record, a badge for hostnames behind Pangolin's auth check, sync history, preview, pause and resume, and a read-only view of the settings.
- Turn a hostname off, skip its origin certificate check or use HTTP/2 for it, without touching Pangolin.
- Publish hostnames that aren't behind Pangolin, such as a NAS.
- Read routers straight from Pangolin with `PANGOLIN_API_ENDPOINT` and `PANGOLIN_API_TOKEN` (Pangolin's `traefik.config_token`).
- Wildcard resources from Pangolin 1.28, such as `*.apps.example.com`, are published as a wildcard tunnel route and DNS record.
- `DNS_OVERWRITE`, `RESYNC_INTERVAL`, `LOG_FORMAT`, `DATA_DIR` and `_FILE` variants for secrets.
- `/healthz` and a Docker health check.
- Go tests with the race detector and fuzzing, frontend unit tests, and Playwright end-to-end tests against fake Cloudflare and Traefik APIs that report what Pangolin 1.28.3 does.
- `SYNC_MAX_REMOVE_PERCENT` holds back a sync that would remove more than half of the published hostnames (and at least 3) until you confirm it with **Sync now**.
- `DRY_RUN` plans and shows every sync without changing Cloudflare.
- A live test for your own server (`test/live`) against real Cloudflare and Pangolin 1.28.3, with the token kept in a local file or the environment, never in CI.
- Tests that replay answers recorded from Cloudflare's real API, and a recorded video walkthrough of every dashboard step against the fakes and against real Pangolin 1.28.3, kept as CI artifacts.
- `staticcheck`, `govulncheck` and more fuzzing in CI.
- An integration test against a real Pangolin 1.28.3, Gerbil and Traefik stack, run in CI and on Kiri, that creates resources through Pangolin's API and reads them both through Traefik and straight from Pangolin.

### Changed

- Rewritten on Go's standard library only.
- If Pangolin or Traefik can't be read, Cloudflare is left alone instead of being emptied.
- DNS cleanup only deletes CNAMEs that point at this tunnel.
- Other tunnel settings, such as WARP routing, are kept when the public hostnames are updated.
- Routes added to the tunnel by hand in Cloudflare are kept, with their DNS records. Only routes this service published, or that point at Traefik, are changed or removed (#5).
- The README explains how to switch Traefik to the DNS challenge, so new hostnames still get certificates behind the tunnel (#6).
- Traefik's router list is read across all pages, with retries and a timeout on every request.
- With `DNS_OVERWRITE=false`, a CNAME that points at another tunnel is now a conflict and left alone. Before, it was replaced.
- Settings of a tunnel route that the service doesn't know about, such as `access` or `connectTimeout`, are kept when it writes routes. Path routes and a custom catch-all made by hand are kept too.
- Routes are ordered as `cloudflared` matches them: exact hostnames, path routes, wildcards, then the catch-all.
- The tunnel's routes are read again just before each write, so a route changed in Cloudflare meanwhile is not overwritten.
- If writing routes fails, DNS is not changed in that sync. An A and AAAA pair is replaced by a CNAME only once both are removed, and restored if that fails.
- A hostname shows **Waiting to publish** until its route is written, and **Not applied** if writing failed, instead of **Published** straight away.
- A Pangolin auth badge only counts routers that serve the hostname, and says when only some paths are behind auth.
- The dashboard keeps you signed in and says so when signing out fails, polls only after the last read finished, and shows held, dry-run and failed syncs as such.
- A hostname lists only its routers on `TRAEFIK_ENTRYPOINTS`, so Pangolin's `-redirect` routers on `web` no longer crowd each row.
- The image is built on an empty base, runs as user 65532 and is about 13 MB.
- `latest` follows releases and `main` only. Development builds use the `dev` tag.
- The token no longer needs Zero Trust Edit or User Details Read.
- The example Compose file follows Pangolin 1.28.3's installer: Traefik v3.7.20 shares Gerbil's network, so the service reaches it as `gerbil`. `cloudflared` reads its token from the environment.
- With `DASHBOARD_AUTH=none`, the dashboard answers only to IP addresses, `localhost` and the names in `DASHBOARD_HOSTS`, so another website can't reach it through DNS rebinding. `DASHBOARD_HOSTS` limits a password-protected dashboard the same way.
- Sign-in lockout counts each visitor behind a reverse proxy listed in `DASHBOARD_TRUSTED_PROXIES`, groups IPv6 addresses by /64, keeps locked addresses when its table is full, and has a limit across all addresses.
- `DASHBOARD_SECURE_COOKIE` defaults to `auto`: the session cookie is marked secure when the dashboard is reached over HTTPS, directly or through a proxy.
- `CLOUDFLARE_API_BASE_URL` takes `http://` only on a loopback address, or with `CLOUDFLARE_API_ALLOW_HTTP=true` for test stacks, so the token is never sent in clear text by mistake.
- The dashboard hides the query string of the router endpoint and shows a reference to the service log instead of a raw Cloudflare or Traefik error. CI checks the dashboard's dependencies with `pnpm audit`.
- Deactivating a tunnel profile no longer blocks the other profiles while its last sync finishes, and cancels an activation still being checked.
- Traefik's routers are read in pages of 1000, and a list that changed between pages is read again.
- A sync that keeps failing on the same routers is retried at growing gaps, up to the resync interval, instead of on every poll.
- Updating a DNS record keeps the tags and settings set on it in Cloudflare. The tunnel's routes are read back after each update, and a write replaced at the same moment marks the sync as failed.
- The state file's folder is synced after each save. A Traffic window longer than Cloudflare keeps data for shows the part it has, with a note.
- The dashboard keeps its page when reloading the profile list fails, reloads profiles on **Refresh**, shows a held sync as held, keeps updating with a dialog open, loads Traffic and Settings on first use, and says on Settings when origin certificates are not checked.
