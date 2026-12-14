# Changelog

## 2.0.0 (unreleased)

### Added

- A web dashboard, off unless `DASHBOARD_PASSWORD` is set: tunnel health, every hostname with its state and DNS record, a badge for hostnames behind Pangolin's auth check, sync history, preview, pause and resume, and a read-only view of the settings.
- Turn a hostname off, skip its origin certificate check or use HTTP/2 for it, without touching Pangolin.
- Publish hostnames that aren't behind Pangolin, such as a NAS.
- Read routers straight from Pangolin with `PANGOLIN_API_ENDPOINT` and `PANGOLIN_API_TOKEN` (Pangolin's `traefik.config_token`).
- Wildcard resources from Pangolin 1.28, such as `*.apps.example.com`, are published as a wildcard tunnel route and DNS record.
- `DNS_OVERWRITE`, `RESYNC_INTERVAL`, `LOG_FORMAT`, `DATA_DIR` and `_FILE` variants for secrets.
- `/healthz` and a Docker health check.
- Go tests with the race detector and fuzzing, frontend unit tests, and Playwright end-to-end tests against fake Cloudflare and Traefik APIs that report what Pangolin 1.28.3 does.
- An integration test against a real Pangolin 1.28.3, Gerbil and Traefik stack, run in CI and on Kiri, that creates resources through Pangolin's API and reads them both through Traefik and straight from Pangolin.

### Changed

- Rewritten on Go's standard library only.
- If Pangolin or Traefik can't be read, Cloudflare is left alone instead of being emptied.
- DNS cleanup only deletes CNAMEs that point at this tunnel.
- Other tunnel settings, such as WARP routing, are kept when the public hostnames are updated.
- Routes added to the tunnel by hand in Cloudflare are kept, with their DNS records. Only routes this service published, or that point at Traefik, are changed or removed (#5).
- The README explains how to switch Traefik to the DNS challenge, so new hostnames still get certificates behind the tunnel (#6).
- Traefik's router list is read across all pages.
- A hostname lists only its routers on `TRAEFIK_ENTRYPOINTS`, so Pangolin's `-redirect` routers on `web` no longer crowd each row.
- The image is built on an empty base, runs as user 65532 and is about 13 MB.
- `latest` follows releases and `main` only. Development builds use the `dev` tag.
- The token no longer needs Zero Trust Edit or User Details Read.
- The example Compose file follows Pangolin 1.28.3's installer: Traefik v3.7.20 shares Gerbil's network, so the service reaches it as `gerbil`. `cloudflared` reads its token from the environment.
