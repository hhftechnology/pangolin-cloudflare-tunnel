# Update a cloudflared connector

The manager reconciles routes and DNS through the API. It does **not** install,
update, or restart `cloudflared` and does not need the host or Docker socket.
The Overview compares Cloudflare-reported active versions with the
[upstream stable release](https://github.com/cloudflare/cloudflared/releases).
It cannot inventory offline connectors or verify package availability for your
platform. If a version is not reported, run `cloudflared --version` on the
connector's host, or `docker compose exec cloudflared cloudflared --version`.

## Docker Compose: pin, verify, and roll back

1. Read the release notes, verify that the official
   `docker.io/cloudflare/cloudflared` image is available for your architecture,
   and record the running digest and current Compose configuration.
2. Inspect the reviewed tag with
   `docker buildx imagetools inspect docker.io/cloudflare/cloudflared:$REVIEWED_VERSION`.
   Record its digest and set `image: docker.io/cloudflare/cloudflared@sha256:<reviewed-digest>`
   in Compose instead of following a mutable tag.
3. Keep the existing tunnel secret, networks, and container update settings.
   Run `docker compose pull cloudflared`, then
   `docker compose up -d --no-deps cloudflared` in your maintenance window.
   A lone connector can interrupt traffic on restart. For redundant connectors,
   update one at a time and verify health before replacing the next.
4. Verify the running version, tunnel health, and one protected application
   response. If verification fails, restore the previous digest, recreate only
   the connector, and recheck. Do not recreate the tunnel or change DNS for an update.

## Host installations

- **Linux packages:** Update through the original trusted package manager.
  Confirm the version offered and schedule a restart. Packages may lag upstream.
- **Windows:** Cloudflare documents that `cloudflared` does not auto-update on
  Windows. Use the original package manager or the official download and
  schedule the service restart. Keep the previous version for rollback.
- **Other binaries or services:** Follow the installation-specific procedure.
  Some host installations can auto-update and restart. Plan a maintenance window
  when you need explicit control.

See Cloudflare’s [update instructions](https://developers.cloudflare.com/tunnel/guides/update-cloudflared/)
and [downloads](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/downloads/).
