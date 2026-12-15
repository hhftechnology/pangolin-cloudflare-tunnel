# Hostname and origin settings

The tunnel dashboard manages the hostname and its per-route connection to the origin. It sends this configuration to Cloudflare's **remotely managed** Tunnel API; `cloudflared` on the connector applies it.

## Editor order and scope

1. **Hostname**: subdomain and configured domain. The full hostname is shown before saving. The API accepts the resulting hostname. It cannot register a custom hostname with Cloudflare for SaaS or infer whether a multi-level certificate is installed.
2. **Path**, then **Service URL**: optional RE2 regex, usable on an exact HTTP(S) hostname added in the dashboard. The path is passed through to the origin, not rewritten. One managed route is supported per hostname. A discovered route's matcher remains managed by Traefik/Pangolin.
3. **HTTP**, **TLS**, **Connection**: the named fields use the same keys as Cloudflare. Timeout and interval values are whole **seconds**, not Go durations or nanoseconds. Omitted values leave settings unconfigured; optional booleans preserve an explicit false. An absolute CA Pool path must exist on the **connector**, not the dashboard; the dashboard never reads the file. Disabling TLS verification weakens origin identity checks; prefer a trusted or private CA.
4. **Access**: the Access-managed hostname workflow owns policy selection and the tunnel's validated JWT audience. The ordinary hostname editor does not accept arbitrary Access JWT objects and refuses to change the origin options on an externally configured Access gate. Path-bound Access publication is not supported here. No change to Cloudflare account-wide security policy is required.

## Defaults and precedence

Set **Hostname defaults** separately for the active tunnel profile. Changes to profile defaults don't rewrite already published hosts. The first eligible publication captures a copy of those defaults. A hostname's explicit settings override its copy; clearing per-host settings returns to that host's captured defaults. A deliberate per-host edit can apply the profile's newer defaults. Defaults are scoped to the selected tunnel profile. Previewing is read-only and does not persist snapshots. Settings require a persistent data directory.

## Ownership and rollback

The reconciler records the exact path and digest of its own staged/verified route, not host-wide ownership. Path writes hold when an external route overlaps, including a broader wildcard or non-404 fallback, instead of reordering or taking over that route. An explicit path addition will not replace an unrelated DNS record for the hostname. The existing backend conflict checks remain a second layer at apply time. Refresh or compare settings after changing them outside the dashboard.

This release uses on-disk state version 4 once origin options or path receipts are present. Back up the state and the matching remote tunnel configuration together before rollout. Do not start an older build against this state, because it cannot preserve path scope or tuned origin settings. On an ambiguous provider write, the reconciler resumes only when it can prove a match to the durable receipt. It leaves unrelated, ambiguous, or drifted routes unchanged and reports the conflict.

See [Cloudflare's origin parameters](https://developers.cloudflare.com/tunnel/reference/origin-parameters/), [ingress matching](https://developers.cloudflare.com/tunnel/features/locally-managed-tunnels/configuration-file/), and the [Tunnel configuration API](https://developers.cloudflare.com/api/tunnels/config/methods/update/). URL normalization before matching Access-validated paths depends on cloudflared version and configuration; the UI does not imply that an unverified connector normalizes such a path or that a tunnel path alone creates an Access policy.

## Cloudflare Access

The hostname editor’s Access section starts a separate, authenticated review before publication. Existing typed origin options and inherited defaults can be reviewed with a new exact whole-host HTTP(S) route. Never enter a Cloudflare JWT, team credential or audience into origin options. If automatic Access is enabled, a new Path-filtered route is held instead of being published without Access. Configure a whole hostname for this reviewed flow; separately managed Access path scopes are not automatically adopted.

Tunnel Path patterns are RE2, not Cloudflare Access policy paths. [Cloudflare's connector path-normalization notice](https://developers.cloudflare.com/changelog/post/2026-10-22-cloudflared-path-normalization/) describes a planned change for new connector releases when Access validation is configured. Make no security assumption from an unverified connector version or an external rule with different path semantics.
