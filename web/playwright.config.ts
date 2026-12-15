import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { defineConfig } from "@playwright/test";

// By default the suite starts the fake Cloudflare and Traefik APIs from
// cmd/fakes and the real service against them, on loopback only. Set
// E2E_BASE_URL (plus E2E_CLOUDFLARE_FAKE and E2E_TRAEFIK_FAKE) to test a
// stack you started yourself, for example on Kiri.
export const ports = { app: 18080, cloudflare: 18081, traefik: 18082 };
export const password = process.env.E2E_PASSWORD ?? "e2e-dashboard-password";
const external = process.env.E2E_BASE_URL;
const base = new URL(external ?? "http://127.0.0.1:" + ports.app);
if (!["127.0.0.1", "localhost", "[::1]"].includes(base.hostname))
  throw new Error(
    "Run the end-to-end tests against a disposable stack on loopback only.",
  );

const fakes = (port: number) => "http://127.0.0.1:" + port;
process.env.E2E_CLOUDFLARE_FAKE ??= fakes(ports.cloudflare);
process.env.E2E_TRAEFIK_FAKE ??= fakes(ports.traefik);

const env = {
  CLOUDFLARE_API_TOKEN: "fake-token",
  CLOUDFLARE_ACCOUNT_ID: "acct0000000000000000000000000001",
  CLOUDFLARE_TUNNEL_ID: "6ff42ae2-765d-4adf-8112-31c55c1551ef",
  CLOUDFLARE_API_BASE_URL: process.env.E2E_CLOUDFLARE_FAKE,
  CLOUDFLARE_ZONE_IDS: "zone-example-com,zone-example-org",
  DOMAIN_NAMES: "example.com,example.org",
  TRAEFIK_API_ENDPOINT: process.env.E2E_TRAEFIK_FAKE,
  TRAEFIK_SERVICE_ENDPOINT: "https://gerbil:443",
  TRAEFIK_ENTRYPOINTS: "websecure",
  POLL_INTERVAL: "1s",
  DATA_DIR: process.env.E2E_DATA_DIR ?? mkdtempSync(join(tmpdir(), "pct-e2e-")),
  DASHBOARD_ADDR: "127.0.0.1:" + ports.app,
  DASHBOARD_PASSWORD: password,
  DASHBOARD_UPDATE_CHECK: "false",
  LOG_LEVEL: "warn",
};

// PCT_VIDEO=1 records a video and a trace of every test, kept as evidence
// that each step works. WALKTHROUGH=1 runs the recorded tour in
// tests/walkthrough.e2e.ts instead of the test suite.
const video = process.env.PCT_VIDEO === "1" || !!process.env.WALKTHROUGH;
const size = { width: 1366, height: 850 };

export default defineConfig({
  testDir: "tests",
  testMatch: process.env.SCREENSHOTS
    ? "**/screenshots.e2e.ts"
    : process.env.WALKTHROUGH
      ? "**/walkthrough.e2e.ts"
      : ["**/dashboard.e2e.ts", "**/traffic.e2e.ts"],
  outputDir: process.env.PCT_OUTPUT_DIR ?? "test-results",
  workers: 1,
  fullyParallel: false,
  timeout: 60_000,
  expect: { timeout: 15_000 },
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : "list",
  use: {
    baseURL: base.origin,
    launchOptions: {
      executablePath: process.env.PCT_CHROME_PATH || undefined,
    },
    serviceWorkers: "block",
    viewport: size,
    trace: video ? "on" : process.env.CI ? "retain-on-failure" : "off",
    video: video ? { mode: "on", size } : "off",
    screenshot: "off",
  },
  webServer: external
    ? undefined
    : [
        {
          command: `go run ../cmd/fakes -cloudflare 127.0.0.1:${ports.cloudflare} -traefik 127.0.0.1:${ports.traefik}`,
          url: process.env.E2E_TRAEFIK_FAKE + "/_fake/routers",
          reuseExistingServer: false,
          timeout: 120_000,
        },
        {
          // The dashboard must be built first (pnpm build), because the binary embeds it.
          command: "go run ..",
          url: base.origin + "/healthz",
          env,
          reuseExistingServer: false,
          timeout: 120_000,
        },
      ],
});
