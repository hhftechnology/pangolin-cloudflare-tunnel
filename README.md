<div align="center">
  <img src="web/public/favicon.svg" width="120" alt="HHF Technology">
  <h1>Pangolin Cloudflare Tunnel</h1>
  <p><strong>Publish multiple Pangolin domains through one or more Cloudflare tunnels.<br>One dashboard for routing, connector health, and updates.</strong></p>
  <p>
    <a href="#quick-start">Quick start</a> ·
    <a href="#multiple-domains-and-tunnels">Multiple domains and tunnels</a> ·
    <a href="#the-dashboard">The dashboard</a> ·
    <a href="#configuration">Configuration</a> ·
    <a href="#upgrading-from-1x">Upgrading</a> ·
    <a href="#develop-and-test">Develop and test</a> ·
    <a href="https://forum.hhf.technology">Community forum</a>
  </p>

[![CI](https://github.com/hhftechnology/pangolin-cloudflare-tunnel/actions/workflows/ci.yml/badge.svg?branch=dev)](https://github.com/hhftechnology/pangolin-cloudflare-tunnel/actions/workflows/ci.yml)
[![Docker pulls](https://img.shields.io/docker/pulls/hhftechnology/pangolin-cloudflare-tunnel?style=flat-square)](https://hub.docker.com/r/hhftechnology/pangolin-cloudflare-tunnel)
[![Discord](https://img.shields.io/discord/994247717368909884?logo=discord&style=flat-square)](https://discord.gg/HDCt9MjyMJ)

</div>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/01-dashboard.png">
  <img src="docs/screenshots/light/01-dashboard.png" alt="Dashboard showing a healthy tunnel with two edge connections, the published hostnames and the latest syncs">
</picture>

<p align="center"><sub>Captured from the local test stack, with fake Cloudflare and Traefik APIs and demo Pangolin resources. <a href="docs/screenshots/README.md">See every screen in both themes</a>.</sub></p>

## What it does

You create resources in Pangolin as usual. One manager reads your Pangolin or Traefik routers and keeps **one or more Cloudflare tunnels** in sync. Assign several domains to one tunnel, or give different domains their own tunnels. Pangolin with standalone Traefik works without Gerbil; the Gerbil layout is supported too.

- Each eligible hostname becomes a public hostname on its assigned tunnel, routed to Traefik with the right Host header and TLS server name.
- Each eligible hostname can get a proxied CNAME to its assigned tunnel in the matching Cloudflare zone.
- When you delete a resource, the manager can remove the route it owns. DNS record removal depends on the profile's cleanup rules; UI-managed profiles do not automatically clean up DNS.
- Pangolin SSO keeps working, because requests still pass through Traefik and Pangolin's `badger` middleware.

It suits Unraid, NAS and homelab setups that want Cloudflare's network and DDoS protection in front of Pangolin, or a second way in next to Pangolin's WireGuard tunnels.

| In Pangolin | On Cloudflare |
| --- | --- |
| `grafana.example.com` with SSO | Tunnel route to Traefik and a CNAME to the tunnel. Pangolin still asks for sign-in. |
| `media.example.com` that you'd rather keep off Cloudflare | Nothing, once `IGNORE_PATTERNS` matches it or you turn it off in the dashboard. |
| A NAS that isn't behind Pangolin | Add it in the dashboard, for example `http://192.168.1.10:5000`. |

## Quick start

Choose an [example Compose setup](example/README.md). The quick start below is for **one environment-configured tunnel**, which can serve **multiple domains**. For more than one tunnel, follow [Multiple domains and tunnels](#multiple-domains-and-tunnels) instead.

You need a Cloudflare Tunnel run by `cloudflared`, an API token with the [permissions below](#cloudflare-api-token), and Docker Compose v2. This example matches Pangolin 1.28.3's installer layout with Traefik v3.7.20 and Gerbil 1.6.1.

1. Copy the example settings and fill in your IDs and token:

   ```sh
   cd example
   cp .env.example .env
   vi .env
   ```

2. Add the `cloudflared` and `traefik-cloudflare-tunnel` services from [`example/docker-compose.yml`](example/docker-compose.yml) to the `docker-compose.yml` that Pangolin's installer wrote, or start the whole example:

   ```sh
   docker compose up -d
   ```

3. To use the dashboard, set `DASHBOARD_PASSWORD` to 12 or more characters and open [http://127.0.0.1:8090](http://127.0.0.1:8090). The example publishes it on this machine only. For a remote server, forward the port over SSH or put it behind your own reverse proxy.

The image runs as user 65532 on an empty base image, with a read-only filesystem, no Linux capabilities and no Docker socket. Settings you change in the dashboard and the sync history live in the `/data` volume.

## The dashboard

The dashboard is optional. Without `DASHBOARD_PASSWORD` the service runs headless, as earlier versions did, and only answers `/healthz`.

### Update the manager image

A dashboard notice appears only when a newer stable release has a matching image for this architecture on Docker Hub. Development builds are not compared with stable releases. The check runs at startup and every six hours; it does not send credentials or change containers.

Read the linked release notes and back up the manager state before upgrading. Pin the manager's image to the named version in your Compose file, then pull and recreate only that service (called `traefik-cloudflare-tunnel` in the example; use your own service name):

```sh
docker compose pull traefik-cloudflare-tunnel
docker compose up -d --no-deps traefik-cloudflare-tunnel
```

Confirm the new version, dashboard health and expected tunnel routes. The manager image and the `cloudflared` connector image are separate. This upgrade does not replace or restart the connector.

Maintainers: merging a pull request from `dev` into `main` tags the next version and runs CI on that tag. The minor number goes up by one unless the pull request has a `release:major` or `release:patch` label, and the Release workflow can also be run by hand on `main`. A stable `vX.Y.Z` tag, made this way or pushed by hand, creates a GitHub release with notes generated from the merged pull requests only after CI publishes the versioned image and verifies the matching digest and both Linux architectures. Existing release notes are left untouched. Use repository tag protection to limit who can create release tags if your process requires it.

### Services

Every hostname found in Pangolin or Traefik, with where it routes, whether requests pass Pangolin's auth check (the `badger` middleware, which applies each resource's SSO, password or PIN settings) and whether its DNS record is ready. Filter for the ones that need attention, such as a hostname outside your zones or a DNS record that conflicts.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/02-services.png">
  <img src="docs/screenshots/light/02-services.png" alt="Services page listing Pangolin hostnames with their origin, SSO badge, publish state and DNS state">
</picture>

### Change one hostname

Turn a hostname off to take it and its DNS record off Cloudflare without touching Pangolin. You can also skip the origin certificate check or use HTTP/2 to the origin for one hostname. **Use defaults** removes your changes.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/03-edit-hostname.png">
  <img src="docs/screenshots/light/03-edit-hostname.png" alt="Dialog with switches to publish the hostname, skip the origin certificate check and use HTTP/2">
</picture>

**Add hostname** publishes something that isn't behind Pangolin, such as `http://192.168.1.10:5000`. The service can use `http`, `https`, `tcp`, `ssh`, `rdp` or `smb`. A hostname you add here takes over from a Traefik router with the same name.

### Traffic

See requests, response bytes and recent rates by tunnel, domain and hostname.
These are **Cloudflare edge** figures, not confirmed origin or live connection
counts. Enable them per profile with a separate read-only Cloudflare token.
See [setup, scope, and measurement limits](docs/traffic.md).

### Activity

Each sync that changed something or failed, with every tunnel and DNS change. **Preview changes** shows what the next sync would do before it runs. **Pause** stops all changes to Cloudflare, for example while you rework Pangolin, and **Resume** applies what changed in the meantime.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/04-activity.png">
  <img src="docs/screenshots/light/04-activity.png" alt="Activity page with a sync that created DNS records and updated the tunnel routes">
</picture>

### Settings

The environment-backed configuration is read-only. With encrypted profiles enabled, **Settings → Tunnel profiles** can add and manage Cloudflare profiles. Saved API tokens and the dashboard password are never shown.

## How syncing works

- The service reads routers every `POLL_INTERVAL` and syncs when they change. A full resync every `RESYNC_INTERVAL` also repairs changes made by hand in Cloudflare.
- It reads routers from Traefik's API, or straight from Pangolin with `PANGOLIN_API_ENDPOINT`. Only routers on `TRAEFIK_ENTRYPOINTS` count. Routers that are disabled, or that have TLS settings while `SKIP_TLS_ROUTES=true`, are listed but not published. Wildcard resources from Pangolin 1.28 are published as a wildcard route and DNS record, such as `*.apps.example.com`. Other routers that match only a pattern (`HostRegexp`) are skipped.
- **If Pangolin or Traefik can't be read, nothing in Cloudflare changes.** Earlier versions could treat a failed read as "no resources" and remove every route.
- Tunnel routes are written first, then DNS. A failed step is retried on the next poll, and the dashboard shows which one failed.
- Routes you add to the tunnel by hand in Cloudflare stay, together with their DNS records. The service only changes and removes routes it published itself, and routes that point at `TRAEFIK_SERVICE_ENDPOINT`, which covers the ones version 1.x made. Other tunnel settings, such as WARP routing, are kept too. The preview in **Activity** lists the routes it leaves alone.
- DNS cleanup only deletes CNAMEs that point at this tunnel and that no route uses any more. A record that points elsewhere, a CNAME to another tunnel included, is replaced when `DNS_OVERWRITE=true` (the default, as before), or left alone and shown as a conflict when it is `false`. Updates and deletes recheck the identified record immediately before writing and skip it if it changed. Cloudflare does not offer a conditional mutation for this check. An A/AAAA pair is converted in the provider-required order; ambiguous failures are read back before any rollback.
- The service reads the tunnel's routes again just before it writes them. If someone changed a route in Cloudflare in the meantime, it plans again from the new list instead of overwriting it.
- Cloudflared uses the first matching route. A sync keeps existing rule priority, including overlapping global and wildcard paths, and keeps a custom catch-all last. A new route is held if it cannot be inserted without changing that priority.
- If a DNS zone can't be read, that zone is left alone and retried on the next poll, and the dashboard says so. If writing the routes fails, no DNS change is made in that sync.

### Safeguards

- **Removal limit:** a sync that would remove more than `SYNC_MAX_REMOVE_PERCENT` of the published hostnames (50% by default, at least 3) is held back and shown in **Activity**. **Sync now** applies it anyway. Set `0` to turn the limit off.
- **Dry run:** with `DRY_RUN=true` the service plans every sync and shows it in **Activity**, but changes nothing in Cloudflare. Use it to try new settings on a live tunnel. An explicit invalid boolean stops startup instead of silently using a default.
- **Strict reading:** an answer from Pangolin, Traefik or Cloudflare that doesn't have the expected shape is treated as an error, so nothing is removed because of a bad read. Reads are retried with a short backoff, and every request has a timeout.
- **Pause:** **Pause** stops syncing at once, including a sync already waiting to start.

## Configuration

Deployment settings use environment variables. A setting marked *secret* can also be read from a file, for example `CLOUDFLARE_API_TOKEN_FILE=/run/secrets/cf_token`. Dashboard-managed profiles supply their account, tunnel, DNS zone/domain pairs, and API tokens in the UI instead.

### Required for the environment-backed tunnel

| Variable | Description |
| --- | --- |
| `CLOUDFLARE_API_TOKEN` | API token, *secret*. See [permissions](#cloudflare-api-token). |
| `CLOUDFLARE_ACCOUNT_ID` | Your account ID, shown in the address bar at dash.cloudflare.com. |
| `CLOUDFLARE_TUNNEL_ID` | The tunnel's ID. |
| `TRAEFIK_SERVICE_ENDPOINT` | Where `cloudflared` sends traffic: Traefik's HTTPS entrypoint. With Pangolin's installer, Traefik shares Gerbil's network, so this is `https://gerbil:443`. If Traefik runs as its own service, use `https://traefik:443`. |
| `TRAEFIK_ENTRYPOINTS` | Comma-separated entrypoints to publish, such as `web,websecure`. `TRAEFIK_ENTRYPOINT` still works. |
| `TRAEFIK_API_ENDPOINT` or `PANGOLIN_API_ENDPOINT` | Where to read routers: Traefik's API, such as `http://gerbil:8080` with Pangolin's installer or `http://traefik:8080`, or Pangolin, such as `http://pangolin:3001/api/v1`. |

### Environment-backed zones (choose one pair)

| Variable | Description |
| --- | --- |
| `CLOUDFLARE_ZONE_ID` and `DOMAIN_NAME` | One zone. `DOMAIN_NAME` is optional with a single zone. |
| `CLOUDFLARE_ZONE_IDS` and `DOMAIN_NAMES` | Several zones, comma-separated, in the same order. The longest matching domain wins, so `app.example.co.uk` goes to `example.co.uk` before `co.uk`. |

### Optional

| Variable | Default | Description |
| --- | --- | --- |
| `DASHBOARD_PASSWORD` | empty | Turns the dashboard on. 12 characters or more, *secret*. |
| `DASHBOARD_AUTH` | `password` | `none` turns sign-in off. Use it only behind your own sign-in, such as Pangolin SSO. With `none` the dashboard answers only to IP addresses, `localhost` and the names in `DASHBOARD_HOSTS`, so another website can't reach it through DNS rebinding. |
| `DASHBOARD_ADDR` | `:8080` | Address the dashboard and `/healthz` listen on. |
| `DASHBOARD_HOSTS` | empty | Comma-separated host names the dashboard answers to besides IP addresses and `localhost`, such as `tunnel.example.com`. Needed with `DASHBOARD_AUTH=none` when you open the dashboard by name. With a password, setting it limits the dashboard to these names. |
| `DASHBOARD_TRUSTED_PROXIES` | empty | Comma-separated addresses or CIDR ranges of your reverse proxies, such as `172.18.0.0/16`. Sign-ins through them are counted by the visitor's `X-Forwarded-For` address, so a few wrong passwords from one visitor don't lock everyone out. |
| `DASHBOARD_SECURE_COOKIE` | `auto` | `auto` marks the sign-in cookie Secure when you signed in over HTTPS, directly or through a proxy that sends `X-Forwarded-Proto: https`. `true` always marks it, `false` never does. |
| `DASHBOARD_UPDATE_CHECK` | `true` | Check public GitHub releases and the official manager image tag from the server in the background. Set to `false` for an offline dashboard. |
| `PANGOLIN_API_TOKEN` | empty | Bearer token for `PANGOLIN_API_ENDPOINT`: the `traefik.config_token` from Pangolin's `config/config.yml`, if it has one. *Secret*. |
| `SKIP_TLS_ROUTES` | `true` | Skip routers whose TLS settings name domains or options. Pangolin 1.28 adds TLS domains when `prefer_wildcard_cert` is on, so set `false` to publish those routers. |
| `ORIGIN_NO_TLS_VERIFY` | `true` | Don't check Traefik's certificate. You can change it per hostname in the dashboard. |
| `IGNORE_PATTERNS` | empty | Comma-separated regular expressions for hostnames to skip, such as `^jellyfin\.,^plex\.`. |
| `ENABLE_DNS_CLEANUP` | `true` | Remove CNAMEs to this tunnel that no hostname uses any more. |
| `DNS_OVERWRITE` | `true` | Replace an existing A, AAAA or CNAME record for a published hostname. |
| `POLL_INTERVAL` | `10s` | How often to read routers. At least `1s`. |
| `RESYNC_INTERVAL` | `5m` | Full resync, even without changes. `0` turns it off. |
| `SYNC_MAX_REMOVE_PERCENT` | `50` | Hold back a sync that would remove more than this share of published hostnames (and at least 3). `0` turns the limit off. |
| `DRY_RUN` | `false` | Plan and show every sync, but change nothing in Cloudflare. |
| `TUNNEL_PROFILES_KEY_FILE` | empty | Path to a privately mounted standard-base64 32-byte key. Enables encrypted UI profiles; requires a password-protected dashboard and the official Cloudflare API. |
| `DATA_DIR` | `/data` | Where dashboard settings and history are saved. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. |
| `LOG_FORMAT` | `text` | `json` for log collectors. |
| `CLOUDFLARE_API_BASE_URL` | Cloudflare's API | Only for testing against the fake API. Plain `http` is accepted only for a loopback address, so the token never travels in clear text. |
| `CLOUDFLARE_API_ALLOW_HTTP` | `false` | Test stacks only: lets `CLOUDFLARE_API_BASE_URL` use plain `http` to a fake API in another container. |

### Cloudflare API token

Create a token at [dash.cloudflare.com/profile/api-tokens](https://dash.cloudflare.com/profile/api-tokens). The service needs:

- Account → Cloudflare Tunnel → Edit
- Zone → DNS → Edit, for each zone you publish in
- Zone → Zone → Read for UI-managed profiles, so the manager can validate the assigned zone IDs and domains

A token made for 1.x, which also has Zero Trust Edit and User Details Read, keeps working.

### Health check

`/healthz` answers 200 while the last read of your routers worked, and 503 when it failed. The image runs `pangolin-cloudflare-tunnel health` as its Docker health check, so `docker ps` shows `healthy` or `unhealthy`.

## Upgrading from 1.x

Your environment variables keep working, with the same defaults. The service reads its state from Cloudflare, so there is nothing to back up.

- The dashboard stays off until you set `DASHBOARD_PASSWORD`. To keep dashboard settings across restarts, mount a volume at `/data`. Without one, the dashboard warns you.
- The container runs as user 65532. A folder you mount at `/data` must be writable by that user. A new named volume is.
- `latest` now follows releases and the `main` branch only. Earlier, every push to `dev` also replaced `latest`. Use the `dev` tag to follow development builds.
- A failed read of Pangolin or Traefik no longer removes routes, and DNS cleanup only touches records that point at this tunnel.
- Routes you added to the tunnel in Cloudflare are no longer removed, unless they point at `TRAEFIK_SERVICE_ENDPOINT`. Version 1.x replaced the whole list, whatever `ENABLE_DNS_CLEANUP` said.

## Troubleshooting

| What you see | What to check |
| --- | --- |
| **No zone** on a hostname | The hostname must end in one of `DOMAIN_NAMES`, and the zone IDs must be in the same order. |
| **DNS conflict** | Another record already uses the name and `DNS_OVERWRITE=false`. Remove that record, or set it to `true`. |
| **Pangolin cannot be read** or **Traefik cannot be read** | The service can't reach the endpoint. Cloudflare is left as it was until it can. |
| A Pangolin hostname shows **TLS router skipped** | Set `SKIP_TLS_ROUTES=false`. |
| Traefik can't get a certificate for a new hostname: `acme: error: 403 :: urn:ietf:params:acme:error:unauthorized` | Once the hostname points at the tunnel, Let's Encrypt's HTTP challenge on port 80 no longer reaches Traefik. Switch Traefik to the DNS challenge. In Pangolin's `traefik_config.yml`, replace `httpChallenge: entryPoint: web` with `dnsChallenge: provider: cloudflare`, give Traefik a Cloudflare token with Zone DNS Edit as `CF_DNS_API_TOKEN`, and restart it. Certificates you already have can't renew through the tunnel either, so switch even if older hostnames still work. |
| HTTP 403 errors from Cloudflare in the log | The token lacks a permission or a zone. |
| The page says the dashboard was not built into this binary | You built the Go binary without running `pnpm build` in `web` first. |

Set `LOG_LEVEL=debug` for more detail. Logs never include the API token or the dashboard password.

## Protect a new hostname with Cloudflare Access

The optional [Cloudflare Access setup](docs/cloudflare-access.md) links an existing reusable Allow policy,
verifies connector-side enforcement, then publishes the new hostname. It does not change existing routes
or policies.

## Multiple domains and tunnels

| Goal | How to configure it |
| --- | --- |
| Several domains on **one** tunnel | Use [the multi-zone environment example](example/.env.example) with one tunnel ID, or assign several zone/domain pairs to one dashboard profile. |
| Different domains on **different** tunnels | Use [dashboard-managed profiles](example/README.md#multiple-tunnels-with-or-without-gerbil). Create one profile per existing tunnel, then preview and activate each profile separately. |
| Ten or more distinct domains across multiple tunnels | Use the same profile manager: it supports up to **16 UI-managed tunnels**, with up to **16 domain assignments per profile**. No extra manager is needed. |

A domain can belong to only one profile. Each tunnel needs a running
connector. An existing environment-backed tunnel can remain as a read-only
default profile beside the new profiles. The manager configures tunnels
through the API; it does not install, launch, or upgrade `cloudflared`.

See the [Compose examples](example/README.md) for standalone Traefik and
Gerbil, or the [profile guide](docs/tunnel-profiles.md) for permissions and
how to migrate safely.

## Develop and test

The Go service uses only the standard library and embeds the dashboard, which is built with React 19, Vite 8 and [Yet Another Design System](web/yads/README.md) through its semantic tokens only. You need Go 1.27, Node 24 and pnpm 12.15.0.

```text
main.go                    entry point, health and version commands
internal/config            environment variables and validation
internal/traefik           Traefik and Pangolin router clients, Host rule parsing
internal/cloudflare        tunnel configuration and DNS client
internal/reconcile         works out the desired state and applies it
internal/store             dashboard settings and sync history in DATA_DIR
internal/server            dashboard API, sign-in and security headers
internal/fakes, cmd/fakes  stand-in Cloudflare and Traefik APIs for tests
test/pangolin              a real Pangolin 1.28.3 stack and the test that drives it
web/                       the dashboard
```

### On Windows with Kiri

Run everything inside WSL Debian, where `docker` and `docker compose` already talk to Kiri. Install Node packages with pnpm only.

```powershell
wsl -d Debian --cd ~ -e bash -lc 'cd ~/github/pangolin-cloudflare-tunnel && docker compose -f compose.dev.yml up -d --build'
```

[`compose.dev.yml`](compose.dev.yml) builds the image from your checkout and starts it against fake Cloudflare and Traefik APIs seeded with demo Pangolin resources, so nothing reaches your real account. Open [http://127.0.0.1:8080](http://127.0.0.1:8080) and sign in with `local-dev-password`. The fake APIs listen on ports 18081 and 18082, so you can change things while you watch:

```sh
# Make Traefik fail, then restore the demo routers
curl -X POST -d '{"status":503}' http://127.0.0.1:18082/_fake/status
curl -X POST http://127.0.0.1:18082/_fake/reset
# See what the fake Cloudflare holds now
curl http://127.0.0.1:18081/_fake/state
```

Stop it with `docker compose -f compose.dev.yml down -v`.

### Tests

```sh
go vet ./...
go test -race ./...
cd web
pnpm install --frozen-lockfile
pnpm test                                  # unit tests, including the design system rules
pnpm exec playwright install --with-deps chromium
pnpm e2e                                   # builds, then runs the real service against the fakes
pnpm screenshots                           # refreshes docs/screenshots
pnpm walkthrough                           # records a video, a trace and a still of every dashboard step
```

`PCT_VIDEO=1 pnpm e2e` also records each end-to-end test. Videos, traces and stills go to `web/test-results`, or to `PCT_OUTPUT_DIR`. The walkthrough verifies each step without pausing for video pacing. To make a paced MP4 afterwards, run the following from `web` with FFmpeg installed, using the test result directory that contains the numbered screenshots:

```sh
bash scripts/pace-walkthrough.sh test-results/<walkthrough-result> walkthrough.mp4 3
```

The last argument is seconds per step (default: 3). Screenshot and walkthrough commands are local only. GitHub Actions runs the functional tests without generating screenshot galleries or walkthrough videos.

`pnpm e2e` starts the fake APIs and the service on loopback ports 18080 to 18082 by itself. To test the Kiri stack instead, run `E2E_BASE_URL=http://127.0.0.1:8080 E2E_PASSWORD=local-dev-password pnpm exec playwright test`.

### Against a real Pangolin 1.28.3

[`test/pangolin/compose.yml`](test/pangolin/compose.yml) starts Pangolin 1.28.3, Gerbil 1.6.1 and Traefik v3.7.20 as Pangolin's installer lays them out, plus two copies of the service: one reads Traefik's API, the other reads Pangolin's `traefik-config` with its `config_token`. Each writes to its own fake Cloudflare, and every port stays on loopback. The test makes the first admin, an organization, a local site and HTTP, wildcard and TCP resources through Pangolin's API, then checks what Traefik reports and what reached each fake Cloudflare. CI runs it on every push. On Kiri:

```powershell
wsl -d Debian --cd ~ -e bash -lc 'cd ~/github/pangolin-cloudflare-tunnel && docker compose -f test/pangolin/compose.yml up -d --build --wait && go test -tags pangolin -count=1 -v ./test/pangolin; docker compose -f test/pangolin/compose.yml down -v'
```

Start from a fresh stack each time, since the test creates the first admin. The community build of Pangolin refuses wildcard resources, so the test notes that and skips that case. What runs where:

| Suite | Runs against |
| --- | --- |
| `go test ./...` | Recorded 1.28.3 output (`internal/traefik/testdata`) and fakes shaped like it |
| `pnpm test` | The dashboard alone, with 1.28.3 router names in its fixtures |
| `pnpm e2e`, `pnpm screenshots` | The real service, with fake Traefik and Cloudflare that report what 1.28.3 does |
| `go test -tags pangolin ./test/pangolin` | Real Pangolin 1.28.3, Gerbil and Traefik, with a fake Cloudflare |

| `internal/cloudflare/recorded_test.go` | Answers recorded from Cloudflare's real API (`internal/cloudflare/testdata/recorded`) |
| `test/live/run.sh` | Real Cloudflare, real Pangolin 1.28.3, on your own server (see below) |

Apart from the live test, Cloudflare is a fake or a recording, so no test needs an account or touches real DNS.

CI also runs `staticcheck`, `govulncheck`, `go vet` for every build tag, and fuzzes the parsers for Traefik rules, Pangolin's configuration and Cloudflare's answers, and the route ordering.

### Live test on your own server

[`test/live`](test/live) runs the service against your real Cloudflare account and a real Pangolin 1.28.3 stack, on a server you control. It never runs in CI, and the token never goes to GitHub.

1. Pick a test subdomain with no records under it, such as `pct-test.example.com`. The test refuses to start if any record exists under it.
2. Create a Cloudflare API token for this test only, with **Account → Cloudflare Tunnel → Edit** and **Zone → DNS → Edit** for that zone.
3. Copy `test/live/.env.example` to `test/live/.env`, fill it in and run `chmod 600 test/live/.env`. Git ignores that file, and the script refuses to run if anyone else can read it. The four values can also come from environment variables, such as a secret store, which then win over the file.
4. Run `test/live/run.sh`. It needs Go 1.27 and Docker with the compose plugin.

The test creates a uniquely named tunnel and Compose project, starts Pangolin, Gerbil, Traefik and the service on loopback, and checks that both fixture resources reach Cloudflare ingress and DNS. It also verifies that turning one resource off or deleting it removes its route and record, and that pausing sync prevents changes. The harness checks Cloudflare's configuration, not an end-user HTTPS request through the tunnel. `DNS_OVERWRITE=false` keeps unrelated DNS records intact.

Before mutations, the harness saves its scope to `test/live/work/report.json`. It records the exact tunnel ID before starting the stack, then removes only matching fixture records and the verified tunnel. A workspace lock prevents cleanup while a run is active. If a run is interrupted, run `test/live/run.sh cleanup` from the same checkout with the same Cloudflare account, zone, test domain and Compose override, if used. Cleanup refuses to guess at a tunnel ID when the ledger is missing or incomplete; inspect the exact recorded run manually instead.

To watch the dashboard while the test is running, forward port 18580 over SSH and open `http://127.0.0.1:18580`. The harness removes the temporary password on teardown. Revoke the test token when you are done.

For dashboard work, run `go run ./cmd/fakes` and the service with the variables from `compose.dev.yml`, then `pnpm dev` in `web`. Vite forwards `/api` to the service on port 8080.

[`docs/dependencies.md`](docs/dependencies.md) lists every dashboard dependency, why it is there and what it adds to the download.

## Get help and contribute

Ask on the [HHF Technology forum](https://forum.hhf.technology) or [open an issue](https://github.com/hhftechnology/pangolin-cloudflare-tunnel/issues). Keep tokens and passwords out of screenshots and logs.

- [Pangolin documentation](https://docs.fossorial.io/Pangolin/)
- [Cloudflare Tunnel documentation](https://developers.cloudflare.com/cloudflare-one/connections/connect-apps/)
- [Traefik documentation](https://doc.traefik.io/traefik/)

## License

MIT
