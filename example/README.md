# Compose examples: multiple Pangolin domains and Cloudflare tunnels

These examples add to a working Pangolin/Traefik installation. Choose one
manager setup. The manager calls Cloudflare's API; it does not run
`cloudflared` for you. Use remotely managed tunnels and keep their connectors
running separately.

| Your setup | Example |
| --- | --- |
| One tunnel, one or several domains | [Environment-based Compose](docker-compose.yml) + [example settings](.env.example) |
| Multiple tunnels, Pangolin + standalone Traefik (no Gerbil) | [Profile manager](compose.profiles.yml) + [standalone settings](.env.profiles-standalone.example) |
| Multiple tunnels, Pangolin with Gerbil | [Profile manager](compose.profiles.yml) + [Gerbil settings](.env.profiles-gerbil.example) |
| Connectors already running | Use the profile manager alone; no connector containers needed. |
| Connectors on the same Docker host | [Reusable connector Compose](compose.connector.yml) + [apps](.env.connector-apps.example) and [media](.env.connector-media.example) examples |

## One tunnel, multiple zones

Start from [.env.example](.env.example) and use its **Option 2**. Remove the
single-zone pair. Put the zone IDs and domain names in matching order
(e.g. `example.com,example.net,example.org` with three corresponding zone
IDs). The example passes all three domains to **one** tunnel. Do not add
more tunnel IDs to `CLOUDFLARE_TUNNEL_ID`.

The existing full-stack example also includes the Pangolin installer's
Gerbil and Traefik port mappings. If you already run Pangolin, reuse its
setup rather than starting a second Pangolin or Traefik.

## Multiple tunnels, with or without Gerbil

1. From this directory, copy either `.env.profiles-standalone.example` or
   `.env.profiles-gerbil.example` to `.env.profiles.local`. Set
   `PCT_IMAGE` to an image that includes tunnel profiles. If no published
   tag has the feature yet, build this checkout from the repository root
   with `docker build -t pct:profiles .` and use `PCT_IMAGE=pct:profiles`.
   Keep the existing private Docker network name in `PCT_NETWORK` (adjust
   it if your installation uses a different one). The manager reads
   Traefik's API over that network; do not publish the API port on the host.
2. Create `secrets/` with host mode `0700`, then generate the profile key:

   ```sh
   install -d -m 0700 secrets
   (umask 077; set -C; openssl rand -base64 32 > secrets/tunnel-profiles.key)
   ```

   Create `secrets/dashboard-password.key` using a private editor and a unique
   password of at least 12 characters. Compose mounts these files read-only.
   Under rootful Docker, set mode `0400` and ownership to UID/GID
   `65532:65532` before starting; use the corresponding mapped IDs under
   rootless or user-namespaced Docker. Keep the files out of Git and back up
   the encryption key separately from the named data volume. Do not regenerate
   the key for an existing volume.
3. Start the manager:

   ```sh
   docker compose --env-file .env.profiles.local -f compose.profiles.yml config --quiet
   docker compose --env-file .env.profiles.local -f compose.profiles.yml up -d
   ```

   The dashboard binds to `127.0.0.1:8090` by default. Use a trusted HTTPS
   reverse proxy when serving it over HTTPS (the sign-in cookie is marked
   Secure automatically, and `DASHBOARD_TRUSTED_PROXIES` lets lockouts count
   each visitor), or keep the port private and use an SSH forward. Do not publish
   the manager port directly to the Internet.
4. In **Settings → Tunnel profiles**, create a profile for each existing
   tunnel. Enter the account ID, tunnel ID, all zone-ID/domain pairs for
   that tunnel, and a scoped **management API token**. Leave the legacy
   `CLOUDFLARE_*` settings unset for this Compose example. For each new
   profile, preview the planned routes before activating it. Enable any
   required access controls before making private resources reachable.
5. Verify each connector in Cloudflare and test one hostname per domain
   through its expected tunnel. Use trusted certificates for the HTTPS
   origin. The profile manager does not disable origin verification.

| Example profile | Assigned domains |
| --- | --- |
| Apps | `example.com` and `example.net` |
| Media | `media.example.org` |
| Support | `support.example.org` |

Use your own domains. The same pattern scales to ten distinct tunnels and
ten or more non-overlapping domains without copying the manager. The
dashboard supports up to **16 UI-managed profiles** with up to **16 domain
assignments per profile**. Each domain has one owner: `example.com` and
`apps.example.com` may not belong to different profiles. Sibling subdomains
can use separate tunnels when neither profile covers the other. Include the
correct Cloudflare zone ID even when assigning only a subdomain.

Already have an environment-backed manager? Keep that profile explicitly
scoped to its domains, preserve its existing state volume, and mount the
key in that deployment rather than starting a second manager. It appears
read-only in the dashboard. See the [profile migration notes](../docs/tunnel-profiles.md).

## Optional: self-host two or more cloudflared connectors

Skip this section for tunnels that already have running connectors. For a
new self-hosted connector, use a distinct **run token**, not the manager API
token. Use [Cloudflare's file-backed token option](https://developers.cloudflare.com/tunnel/reference/run-parameters/#token-file).
Copy `.env.connector-apps.example` and `.env.connector-media.example`
to corresponding `.local` files. Match the manager's private network and place
each tunnel's token in the corresponding file in `secrets/`, readable only
by the mapped container UID. Pin a verified connector image version or digest.

```sh
docker compose -p pct-apps --env-file .env.connector-apps.local -f compose.connector.yml up -d
docker compose -p pct-media --env-file .env.connector-media.local -f compose.connector.yml up -d
```

For tunnels 3 through 10, reuse the same Compose file, changing the project
name and token file for each new tunnel. This publishes no host ports. A
connector for each tunnel must be able to reach the configured private
origin name (`traefik:443` or `gerbil:443` in these examples).
Treat connector upgrades separately: [check the version, upgrade and roll back](../docs/cloudflared-updates.md).
