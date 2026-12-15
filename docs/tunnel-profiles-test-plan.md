# Multi-tunnel rollout plan and test matrix

## Operating model

- One API-only manager and one Pangolin/Traefik router source. The connector
  is external and remains operator-managed. Bootstrap from the existing
  environment or opt into encrypted UI profiles with a mounted key.
- Support at least ten concurrently active tunnel profiles; cap UI-managed
  profiles at sixteen. A profile may have multiple assigned domains. Require
  separately identified existing Cloudflare tunnels and reject overlapping
  domain assignments, including against the environment profile.
- Coalesce router refreshes across profiles. An unreadable source stops
  provider mutations; never substitute an empty list or a previously cached
  successful result after a failed refresh.
- Keep per-profile credentials, routing journals, Access review tokens, and
  lifecycle controls separate. Save inactive, preview, then activate after a
  read-only provider preflight. Deactivation stops syncing, not the existing
  connector or its routes.
- An image update notice requires a stable published image for the current
  architecture. An upstream cloudflared version notice must not trigger upgrades.

## Test order and evidence

| Gate | Scenario and expected evidence |
| --- | --- |
| Configuration and storage | Legacy boot stays unchanged; profile-only boot needs password and a valid mounted key. Wrong-key/tampered registry fails closed; tokens absent from all API responses. |
| Scope and scale | At least ten profiles and ten unique domains, including a profile with additional domains. Two disjoint assignments in one Cloudflare zone stay separate; duplicate tunnel or overlapping assignment fails before egress. |
| Source isolation and load | Concurrent reads for ten profiles coalesce; failed source refresh returns an error, not stale success. One provider outage does not block other tunnels. |
| Lifecycle | Inactive profile cannot mutate DNS/ingress; activation verifies zone/domain binding and preview; deactivation stops new mutations; restart restores active profiles and separate state. |
| Browser | Sign in, add and edit inactive profile, verify tokens are write-only, switch to another profile, preview and check scoped routes; fail if the old profile’s response overwrites the new profile. |
| Updates | Current, stale, unavailable, and prerelease versions; exact stable manager image and architecture confirmation; complete/incomplete connector version states; failures do not interrupt the dashboard. |
| Integration | Go race/vet/static analysis, TypeScript, formatting, unit and Chromium end-to-end, image safety scan. Reuse the existing Pangolin integration, and log the exact tested revision. |

Capture test output after each gate. Capture key browser states locally and
share evidence privately; do not add CI screenshot/video jobs. Verify the
feature-branch checks before merging into `feat/dashboard-rebuild`, not
`dev` or `main`. No live deploy is required for this test plan.
