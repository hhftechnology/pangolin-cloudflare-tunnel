import type { TrafficBucket, TrafficNode } from "../src/traffic";

const now = "2026-12-15T04:50:00Z";
export function trafficNode(
  id: string,
  label: string,
  kind: TrafficNode["kind"],
  patch: Partial<TrafficNode> = {},
): TrafficNode {
  return {
    id,
    label,
    kind,
    state: "ok",
    updatedAt: now,
    requests: 1602,
    bytes: 24800000,
    clientErrors: 17,
    serverErrors: 6,
    cacheServed: 412,
    requestsPerMin: 28,
    mbps: 0.082,
    ...patch,
  };
}

export const trafficTree = {
  nodes: [
    trafficNode("all", "All tunnels", "all", { estimate: true, partial: true }),
    trafficNode("prod", "Workloads", "profile", {
      parentId: "all",
      requests: 1280,
    }),
    trafficNode("prod:com", "example.com", "domain", {
      parentId: "prod",
      requests: 960,
    }),
    trafficNode("prod:com:grafana", "grafana.example.com", "host", {
      parentId: "prod:com",
      requests: 960,
    }),
    trafficNode("prod:net", "example.net", "domain", {
      parentId: "prod",
      requests: 320,
      state: "stale",
    }),
    trafficNode("home", "Home lab", "profile", {
      parentId: "all",
      requests: 322,
      cacheServed: undefined,
    }),
    trafficNode("home:org", "example.org", "domain", {
      parentId: "home",
      requests: 322,
    }),
    trafficNode("home:org:files", "files.example.org", "host", {
      parentId: "home:org",
      state: "no-traffic",
      requests: 0,
      bytes: 0,
      mbps: 0,
      requestsPerMin: 0,
      clientErrors: 0,
      serverErrors: 0,
      cacheServed: 0,
    }),
    trafficNode("staging", "Staging", "profile", {
      parentId: "all",
      state: "unavailable",
      reason: "Add an Analytics Read token",
    }),
  ],
};

export const trafficBuckets: TrafficBucket[] = Array.from(
  { length: 48 },
  (_, i) => ({
    start: new Date(Date.parse(now) - (48 - i) * 60_000).toISOString(),
    requests: 16 + ((i * 13) % 27) + (i >= 22 && i <= 31 ? 21 : 0),
    bytes: 300_000 + ((i * 93_002) % 440_000),
    clientErrors: i % 9,
    serverErrors: i % 7 === 0 ? 4 : 0,
  }),
);
