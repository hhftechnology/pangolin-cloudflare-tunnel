import type { DNSState, Host, HostStatus } from "./api";

type Tone = "good" | "bad" | "wait" | "off";

export const statusLabel: Record<HostStatus, [string, Tone]> = {
  published: ["Published", "good"],
  disabled: ["Turned off", "off"],
  ignored: ["Ignored", "off"],
  "tls-skipped": ["TLS router skipped", "off"],
  "no-zone": ["No zone", "bad"],
  "other-entrypoint": ["Other entrypoint", "off"],
  "router-disabled": ["Router disabled", "bad"],
  "pattern-rule": ["Pattern rule", "off"],
  invalid: ["Invalid hostname", "bad"],
  shadowed: ["Shadowed", "off"],
  removing: ["Removing", "wait"],
};

/**
 * The label for a host's status. A published host is shown as live only
 * once Cloudflare has its route, so a paused or failed sync never reads as
 * done.
 */
export function isPublished(h: Host) {
  return (
    h.status === "published" &&
    h.route === "live" &&
    (!h.accessManaged || h.accessVerified === true)
  );
}

export function hostStatus(h: Host): [string, Tone] {
  if (h.route === "removing") return statusLabel.removing;
  if (h.status === "published" && !isPublished(h)) {
    if (h.route === "pending") return ["Waiting to publish", "wait"];
    if (h.route === "failed") return ["Not applied", "bad"];
    return ["Publication unverified", "wait"];
  }
  return statusLabel[h.status] ?? [h.status, "off"];
}

export const dnsLabel: Record<Exclude<DNSState, "">, [string, Tone]> = {
  ok: ["DNS ready", "good"],
  create: ["DNS pending", "wait"],
  update: ["DNS pending", "wait"],
  conflict: ["DNS conflict", "bad"],
  unknown: ["DNS unknown", "wait"],
  error: ["DNS error", "bad"],
};

/** Why a sync ran, as shown in history. */
export const triggerLabel: Record<string, string> = {
  startup: "At startup",
  change: "Routers changed",
  schedule: "Scheduled resync",
  manual: "Sync now",
  settings: "Settings changed",
  access: "Cloudflare Access",
  "access-auto": "Automatic Cloudflare Access",
};

export const sourceLabel = {
  traefik: "Traefik",
  pangolin: "Pangolin",
  manual: "Added here",
};

/** A host needs attention when it cannot be published as configured. */
export function needsAttention(h: Host) {
  return (
    h.status === "no-zone" ||
    h.status === "invalid" ||
    h.status === "router-disabled" ||
    (h.status === "published" && h.route === "failed") ||
    (h.accessManaged === true && !!h.accessIssue) ||
    h.dns === "conflict" ||
    h.dns === "error"
  );
}

export type Filter = "all" | "published" | "off" | "attention";

export function filterHosts(hosts: Host[], filter: Filter, search: string) {
  const q = search.trim().toLowerCase();
  return hosts.filter((h) => {
    if (
      q &&
      !h.hostname.includes(q) &&
      !h.service.toLowerCase().includes(q) &&
      !(h.routers ?? []).some((r) => r.toLowerCase().includes(q))
    )
      return false;
    switch (filter) {
      case "published":
        return isPublished(h);
      case "off":
        return !isPublished(h);
      case "attention":
        return needsAttention(h);
      default:
        return true;
    }
  });
}

/** Route and attention counts are independent: a published route may have a DNS issue. */
export function counts(hosts: Host[]) {
  const published = hosts.filter(isPublished).length;
  return {
    total: hosts.length,
    published,
    unpublished: hosts.length - published,
    attention: hosts.filter(needsAttention).length,
  };
}
