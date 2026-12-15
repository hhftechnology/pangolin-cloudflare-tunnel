import type { Host, State, TunnelProfile } from "../src/api";

export const host = (h: Partial<Host> & { hostname: string }): Host => ({
  source: "pangolin",
  service: "https://gerbil:443",
  status: "published",
  noTLSVerify: true,
  http2Origin: false,
  protected: false,
  pangolinUI: false,
  dns: "ok",
  ...h,
  route:
    h.route ?? ((h.status ?? "published") === "published" ? "live" : undefined),
});

export const hosts: Host[] = [
  host({
    hostname: "pangolin.example.com",
    routers: ["api-router@file", "next-router@file", "ws-router@file"],
    pangolinUI: true,
    protected: false,
  }),
  host({
    hostname: "grafana.example.com",
    routers: ["1-Grafana-router@http"],
    protected: true,
  }),
  host({
    hostname: "media.example.com",
    routers: ["2-Jellyfin-router@http"],
    dns: "create",
  }),
  host({
    hostname: "vault.example.com",
    routers: ["3-Vaultwarden-router@http"],
    status: "disabled",
    override: { disabled: true },
    reason: "Turned off in the dashboard",
    dns: "",
  }),
  host({
    hostname: "git.example.net",
    routers: ["4-Gitea-router@http"],
    status: "no-zone",
    reason: "No zone for this hostname",
    dns: "",
  }),
  host({
    hostname: "nas.example.com",
    source: "manual",
    ruleId: "rule1",
    service: "http://192.168.1.10:5000",
    noTLSVerify: false,
    dns: "conflict",
    reason: "An A record already exists",
  }),
];

const zero = "0001-01-01T00:00:00Z";

export function state(overrides: Partial<State> = {}): State {
  const now = new Date().toISOString();
  return {
    status: {
      source: "pangolin",
      paused: false,
      syncing: false,
      lastPoll: now,
      lastSync: now,
      nextResync: now,
      routers: 9,
      hosts,
      warnings: [],
      tunnel: {
        id: "6ff42ae2-765d-4adf-8112-31c55c1551ef",
        name: "home",
        status: "healthy",
        connections: [
          { colo_name: "fra08", opened_at: now, client_version: "2025.11.1" },
          { colo_name: "ams01", opened_at: now, client_version: "2025.11.1" },
        ],
      },
    },
    rules: [
      {
        id: "rule1",
        hostname: "nas.example.com",
        service: "http://192.168.1.10:5000",
        createdAt: now,
      },
    ],
    overrides: { "vault.example.com": { disabled: true } },
    history: [
      {
        id: "run2",
        trigger: "change",
        startedAt: now,
        finishedAt: now,
        result: "success",
        published: 5,
        operations: [
          {
            kind: "ingress",
            action: "update",
            target: "tunnel",
            detail: "+1 −0",
            result: "success",
          },
          {
            kind: "dns",
            action: "create",
            target: "media.example.com",
            result: "success",
          },
        ],
      },
      {
        id: "run1",
        trigger: "startup",
        startedAt: zero,
        finishedAt: zero,
        result: "unchanged",
        published: 4,
        operations: null,
      },
    ],
    settings: {
      accountId: "acct0000000000000000000000000001",
      tunnelId: "6ff42ae2-765d-4adf-8112-31c55c1551ef",
      tunnelTarget: "6ff42ae2-765d-4adf-8112-31c55c1551ef.cfargotunnel.com",
      zones: [
        { id: "zone-example-com", domain: "example.com" },
        { id: "zone-example-org", domain: "example.org" },
      ],
      routerSource: "pangolin",
      routerEndpoint: "http://pangolin:3001/api/v1",
      entrypoints: ["websecure"],
      serviceEndpoint: "https://gerbil:443",
      skipTLSRoutes: true,
      originNoTLSVerify: true,
      pollSeconds: 10,
      resyncSeconds: 300,
      ignorePatterns: [],
      dnsCleanup: true,
      dnsOverwrite: true,
      dryRun: false,
      maxRemovePercent: 50,
      persistent: true,
      authMode: "password",
      version: "2.0.0-test",
      warnings: [],
    },
    healthy: true,
    ...overrides,
  };
}

export const environmentProfile: TunnelProfile = {
  id: "default",
  label: "Default tunnel",
  accountId: "",
  tunnelId: "",
  zones: [],
  hasToken: true,
  hasAccessToken: false,
  active: true,
  legacy: true,
};
