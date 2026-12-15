# Cloudflare Access for tunnel hostnames

The dashboard can create a Cloudflare Access application for a new exact HTTP(S)
hostname or add Access to a verified hostname this tunnel already manages. It
links one reusable **Allow** policy you already created. Only policies with
explicit email or email-domain Include rules are eligible. The dashboard does
not edit policies, adopt outside applications, or create wildcard bypasses.

## Configure

1. Keep dashboard password authentication and writable persistent state enabled.
   Serve the dashboard on a private, trusted network. This version does not work
   in passwordless dashboard mode or dry-run mode.
2. Create a **separate, scoped Cloudflare Access API token**: account **Access:
   Apps Write** for application creation/readback, **Access: Policies Read** for
   policy readback, and **Access: Apps Read** on any zone where needed to detect
   legacy zone-scoped apps. Do not grant DNS/Tunnel write on this token. Keep the
   existing DNS/Tunnel token and scopes unchanged.
3. Mount the Access token as a secret file and set
   `CLOUDFLARE_ACCESS_API_TOKEN_FILE`. Set `CLOUDFLARE_ACCESS_TEAM` to your
   Zero Trust team slug (the label before `.cloudflareaccess.com`, not a URL).
   The service sends this token only to the official Cloudflare API.
4. In **Services**, choose **Add protected hostname**, enter a new hostname and
   its private origin, and select a reusable Allow policy. From **Add hostname**,
   the last section can open the same review with the profile’s origin defaults
   and selected per-host overrides. These are verified with the JWT settings
   before DNS is written. The reviewed route must cover an entire exact
   hostname: a Tunnel Path filter is not an Access application policy.
   Review the exact change before applying. Do not expose the origin directly on a public port:
   Cloudflare Access applies to traffic through Cloudflare, not a direct origin
   connection.

Each tunnel profile supports up to ten Access enrollments, including reservations
awaiting verification. A bulk review contains up to ten exact hostnames. At
capacity, new hosts required to use Access stay held; they do not publish
without it. Existing outside DNS, routes, wildcard scopes, applications with
public path overrides, and overlapping Access applications are never adopted or
overwritten. The dashboard password is the operator boundary, not your users’
Cloudflare Access policy.

## Protect and manage a profile

- **Services → Cloudflare Access** on an existing eligible hostname: choose the
  policy and preview the exact change. An existing route and its DNS must match
  the app’s recorded ownership before conversion. The app preserves the
  reviewed origin settings and existing DNS and installs a connector JWT gate.
- **Settings → Default Cloudflare Access:** Default is off. Select a policy to
  automatically protect new, eligible hostnames in this profile. Existing
  published hostnames are not converted by this setting. Turning the default
  off is refused if an unverified pending hostname could become public.
- **Services → Apply Access in bulk:** Select the existing hostnames to review.
  Each result is reported separately. A conflict or failure does not silently
  add a host to the set being applied. Repeat with another profile as needed.
- **Exclude from auto-protect** only removes automatic enrollment eligibility.
  It never removes a verified Access application or publishes a held host.
  Re-protecting an explicitly public host is a separate reviewed operation.
- Neither Access conversion nor retirement changes a Cloudflare account-wide
  requirement, public override, or independently owned application.

## What the service verifies

It reserves the hostname on disk before creating the app, confirms its identity,
exact hostname and one selected policy, then verifies the application's JWT
audience in the tunnel ingress before creating proxied DNS. It does not overwrite
an existing DNS record. An unsuccessful check leaves the hostname held, not
public. Protection status in the dashboard is a configuration result, not proof
that an individual user can sign in. Verify a signed-out client is denied and an
approved account can load the intended origin before relying on the setup.

Use **Resume** after a partial operation to recheck the same hostname, origin and
policy. The service reuses a verified application with the original operation
marker. If the provider outcome is ambiguous and no matching application can be
verified, it stops without retrying creation blindly. Inspect the Cloudflare
application and the saved journal before any manual cleanup. Do not delete the
journal to get around a hold.

## Remove protection deliberately

- **Unpublish and remove Access** first withdraws the owned DNS and exact tunnel
  route and verifies their absence. Only then does it delete the app it owns.
  A durable hold prevents Pangolin or Traefik rediscovery from republishing the
  name after a restart.
- **Make public** is a separate, single-host action. Type the exact reviewed
  hostname to confirm. It follows the same verified withdrawal steps, then
  queues ordinary publication of the reviewed route. A queued public route is
  not proof of public reachability. Another Access app, account default-deny,
  the origin’s login, or a provider conflict can still block it. A covering app
  or conflicting DNS prevents first publication rather than being overwritten.
  A fingerprint also prevents the first public sync from publishing a changed
  origin or different Pangolin/Traefik route after the operator’s review.
- If a write or provider readback fails mid-removal, review the same action
  again. An interrupted public transition may be changed to unpublish, not
  the reverse. When ownership cannot be independently reverified after a
  crash, publication remains held for operator review; never delete the
  state file to clear it.

Changes use versioned persistent state. Back up matching configuration and
state together. Builds without the Access controls intentionally reject the
new state format rather than silently republish a retired hostname. The
enforcement checks verify configuration, not whether a particular identity can
log in. Verify signed-out and allowed-user behavior before relying on it.

[Cloudflare Access application API](https://developers.cloudflare.com/api/zero-trust/access/applications/methods/create/) ·
[Connector-side token validation](https://developers.cloudflare.com/tunnel/reference/origin-parameters/)
