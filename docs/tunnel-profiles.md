# Manage several Cloudflare tunnels from one Pangolin deployment

A tunnel profile maps one or more explicit Pangolin domains to one existing,
remotely managed Cloudflare Tunnel. The manager reads a single Pangolin
`traefik-config` source (or Traefik API), and each profile reconciles only
the hostnames in its assigned domains. Up to sixteen UI-managed tunnels
can share the source; overlapping reads share one short-lived router snapshot. A domain cannot be assigned to two
profiles, including an overlapping parent/subdomain. Separate subdomains of
the same Cloudflare zone can use different tunnels if neither covers the
other. Each tunnel must have its own running Cloudflare connector.

For runnable examples for standalone Traefik, Gerbil, or external
connectors, see the [Compose examples](../example/README.md).

## Optional first-time setup

1. Keep the dashboard behind a private, trusted network using HTTPS from your
   browser and enable password authentication. The profile API is not enabled
   with passwordless mode. Configure the Pangolin/Traefik source and the
   origin endpoint as usual.
2. Generate a 32-byte encryption key as a secret file, for example
   `umask 077; openssl rand -base64 32 > tunnel-profiles.key`. Mount the
   key privately, readable by the service user, and set
   `TUNNEL_PROFILES_KEY_FILE=/run/secrets/tunnel-profiles.key`. Keep it
   separate from the writable data volume. Back up the encrypted data and the
   key separately. Without the same key the registry cannot be read and
   the service will not treat encrypted settings as empty.
3. Use **Settings → Tunnel profiles** to add a profile. Supply the
   Cloudflare account ID, the already-created tunnel ID, and zone ID /
   domain pairs. Use a narrowly scoped Cloudflare API token that can manage
   the selected tunnel and DNS, and read the selected zone for validation.
   It is not the connector enrollment token. For Access, provide the
   separate scoped Access token and team slug described in
   [Cloudflare Access](cloudflare-access.md).
4. A new profile starts inactive. Select it and preview the exact planned
   routes, then explicitly activate it. Activation performs a live read-only
   preflight first. Leave the profile inactive if the wrong source, domains,
   or tunnel appear in the preview. Use another profile for a different
   tunnel; change the URL or the Pangolin source only in deployment config.

## What changes and what does not

- Legacy environment configuration continues to work, appears as a read-only
  profile, and is never migrated automatically. If it uses the single-zone
  fallback without a domain, give it an explicit domain before adding
  profiles. For a UI-only installation, omit all legacy Cloudflare
  credentials and zone settings when the encryption key is configured.
- The tunnel profile layer stores tokens encrypted and never returns them
  in API responses. Avoid putting tokens in browser storage, screenshots,
  Git or support logs. Credentials are replace-only and must be edited while
  the profile is inactive.
- A profile has independent rules, overrides, Access records, and sync
  history. It does not automatically adopt another controller's routes,
  overwrite existing unrelated DNS, or clean up old DNS records. A profile
  can be deactivated to stop reconciliation; previously applied live routes
  remain until an operator removes them safely.
- The manager does not launch, replace, or upgrade `cloudflared`. See the
  [connector update guidance](cloudflared-updates.md) for a pinned upgrade and rollback.
- Do not run two copies of this service against the same profile data volume
  or tunnel. Manage each Cloudflare hostname and account under least-privilege
  credentials. Do not mount the Docker socket into the dashboard container.
