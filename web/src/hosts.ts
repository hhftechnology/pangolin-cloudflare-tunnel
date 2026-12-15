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
export function hostStatus(h: Host): [string, Tone] {
  if (h.status === "published") {
    if (h.route === "pending") return ["Waiting to publish", "wait"];
    if (h.route === "failed") return ["Not applied", "bad"];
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
        return h.status === "published";
      case "off":
        return h.status !== "published";
      case "attention":
        return needsAttention(h);
      default:
        return true;
    }
  });
}

/** Totals for the dashboard. healthy, attention and idle never overlap and add up to total. */
export function counts(hosts: Host[]) {
  const published = hosts.filter((h) => h.status === "published").length;
  const attention = hosts.filter(needsAttention).length;
  const healthy = hosts.filter(
    (h) =>
      h.status === "published" && h.route !== "pending" && !needsAttention(h),
  ).length;
  return {
    total: hosts.length,
    published,
    attention,
    healthy,
    idle: hosts.length - healthy - attention,
  };
}
