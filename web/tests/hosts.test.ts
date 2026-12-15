import { describe, expect, it } from "vitest";
import {
  counts,
  filterHosts,
  hostStatus,
  needsAttention,
  statusLabel,
} from "../src/hosts";
import { ago, plural } from "../src/ui";
import { host, hosts } from "./fixtures";

const names = (list: { hostname: string }[]) => list.map((h) => h.hostname);

describe("filterHosts", () => {
  it("filters by publish state and attention", () => {
    expect(filterHosts(hosts, "all", "")).toHaveLength(hosts.length);
    expect(names(filterHosts(hosts, "published", ""))).toEqual([
      "pangolin.example.com",
      "grafana.example.com",
      "media.example.com",
      "nas.example.com",
    ]);
    expect(names(filterHosts(hosts, "off", ""))).toEqual([
      "vault.example.com",
      "git.example.net",
    ]);
    expect(names(filterHosts(hosts, "attention", ""))).toEqual([
      "git.example.net",
      "nas.example.com",
    ]);
  });

  it("searches hostnames, services and router names, ignoring case and spaces", () => {
    expect(names(filterHosts(hosts, "all", "  GRAF "))).toEqual([
      "grafana.example.com",
    ]);
    expect(names(filterHosts(hosts, "all", "192.168"))).toEqual([
      "nas.example.com",
    ]);
    expect(names(filterHosts(hosts, "all", "next-router"))).toEqual([
      "pangolin.example.com",
    ]);
    expect(filterHosts(hosts, "published", "vault")).toEqual([]);
  });
});

describe("counts and labels", () => {
  it("counts published, unpublished and problem hosts", () => {
    expect(counts(hosts)).toEqual({
      total: 6,
      published: 4,
      attention: 2,
      unpublished: 2,
    });
    expect(counts([])).toEqual({
      total: 0,
      published: 0,
      attention: 0,
      unpublished: 0,
    });
  });

  it("uses confirmed routes for the count, label, and filters", () => {
    const confirmed = host({ hostname: "live.example.com", route: "live" });
    const unknown = {
      ...host({ hostname: "unknown.example.com" }),
      route: undefined,
    };
    const pending = host({ hostname: "pending.example.com", route: "pending" });
    const failed = host({ hostname: "failed.example.com", route: "failed" });
    const removing = host({
      hostname: "removing.example.com",
      status: "disabled",
      route: "removing",
    });
    const checks = [confirmed, unknown, pending, failed, removing];
    expect(counts(checks)).toEqual({
      total: 5,
      published: 1,
      unpublished: 4,
      attention: 1,
    });
    expect(filterHosts(checks, "published", "")).toEqual([confirmed]);
    expect(filterHosts(checks, "off", "")).toEqual(checks.slice(1));
    expect(checks.map((h) => hostStatus(h)[0])).toEqual([
      "Published",
      "Publication unverified",
      "Waiting to publish",
      "Not applied",
      "Removing",
    ]);
  });

  it("flags only states a person has to fix", () => {
    expect(hosts.filter(needsAttention).map((h) => h.status)).toEqual([
      "no-zone",
      "published",
    ]);
  });

  it("has a label for every status the backend reports", () => {
    for (const status of [
      "published",
      "disabled",
      "ignored",
      "tls-skipped",
      "no-zone",
      "other-entrypoint",
      "router-disabled",
      "pattern-rule",
      "invalid",
      "shadowed",
    ] as const)
      expect(statusLabel[status][0]).toBeTruthy();
  });
});

describe("formatting", () => {
  it("pluralises", () => {
    expect(plural(1, "hostname")).toBe("1 hostname");
    expect(plural(0, "hostname")).toBe("0 hostnames");
    expect(plural(3, "change")).toBe("3 changes");
  });

  it("formats relative times and Go's zero time", () => {
    const now = Date.parse("2026-01-01T12:00:00Z");
    expect(ago("0001-01-01T00:00:00Z", now)).toBe("never");
    expect(ago(undefined, now)).toBe("never");
    expect(ago("2026-01-01T12:00:00Z", now)).toBe("now");
    expect(ago("2026-01-01T11:58:00Z", now)).toBe("2 minutes ago");
    expect(ago("2026-01-01T09:00:00Z", now)).toBe("3 hours ago");
    expect(ago("2025-12-30T12:00:00Z", now)).toBe("2 days ago");
    expect(ago("2026-01-01T12:00:30Z", now)).toBe("in 30 seconds");
  });
});

describe("duration", () => {
  it("names exact units", async () => {
    const { duration } = await import("../src/Settings");
    expect(duration(1)).toBe("1 second");
    expect(duration(10)).toBe("10 seconds");
    expect(duration(90)).toBe("90 seconds");
    expect(duration(300)).toBe("5 minutes");
    expect(duration(3600)).toBe("1 hour");
    expect(duration(7200)).toBe("2 hours");
  });
});
