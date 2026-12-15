# Cloudflare Access for new hostnames

This optional dashboard flow creates a Cloudflare Access application for one new,
exact HTTP(S) hostname. It links one reusable **Allow** policy you already created.
Only policies with explicit email or email-domain Include rules are eligible in
this version. The dashboard does not edit policies or convert existing routes.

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
   its private origin, and select a reusable Allow policy. Review the exact
   change before applying. Do not expose the origin directly on a public port:
   Cloudflare Access applies to traffic through Cloudflare, not a direct origin
   connection.

V1 allows up to ten protected hostname enrollments per installation. Existing
DNS, routes, wildcard scopes, and overlapping Access applications are
held rather than adopted or overwritten. The dashboard password is the operator
boundary, not a replacement for the policy your users sign in under.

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

Once a hostname is protected, this version does not offer in-app removal,
unprotection, policy edits, or adoption. Stop the service before a manual
retirement. Remove the protected DNS/ingress before removing its Access app,
verify the hostname is no longer reachable, and keep the journal and matching
backup. Do not downgrade to a build that predates the Access journal: those
builds intentionally refuse its newer on-disk state format.

[Cloudflare Access application API](https://developers.cloudflare.com/api/zero-trust/access/applications/methods/create/) ·
[Connector-side token validation](https://developers.cloudflare.com/tunnel/reference/origin-parameters/)
