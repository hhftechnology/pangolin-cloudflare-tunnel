// Shared helpers for the Playwright suites. They drive the real service and
// the fake Cloudflare and Traefik APIs from cmd/fakes.
import {
  expect,
  request,
  type APIRequestContext,
  type Page,
} from "@playwright/test";

export const password = process.env.E2E_PASSWORD ?? "e2e-dashboard-password";
const cloudflare = process.env.E2E_CLOUDFLARE_FAKE ?? "http://127.0.0.1:18081";
const traefik = process.env.E2E_TRAEFIK_FAKE ?? "http://127.0.0.1:18082";

export type Ingress = {
  hostname?: string;
  service: string;
  originRequest?: {
    httpHostHeader?: string;
    originServerName?: string;
    noTLSVerify?: boolean;
  };
};
export type DNSRecord = {
  id: string;
  type: string;
  name: string;
  content: string;
  comment?: string;
};
type CloudflareState = {
  config: { ingress: Ingress[] };
  records: Record<string, DNSRecord[] | null>;
};
export type Router = {
  name: string;
  rule: string;
  status?: string;
  entryPoints?: string[];
  middlewares?: string[];
  provider?: string;
};

let api: APIRequestContext | undefined;
async function fake() {
  api ??= await request.newContext();
  return api;
}

export async function cloudflareState(): Promise<CloudflareState> {
  const r = await (await fake()).get(cloudflare + "/_fake/state");
  expect(r.ok()).toBeTruthy();
  return r.json();
}
export async function ingress() {
  return (await cloudflareState()).config.ingress;
}
export async function records() {
  return Object.values((await cloudflareState()).records).flatMap(
    (r) => r ?? [],
  );
}
export const hostnames = async () =>
  (await ingress()).map((r) => r.hostname ?? "*");
export const recordFor = async (name: string) =>
  (await records()).find((r) => r.name === name);

export async function routers(): Promise<Router[]> {
  return (await (await fake()).get(traefik + "/_fake/routers")).json();
}
export async function setRouters(list: Router[]) {
  expect(
    (
      await (await fake()).post(traefik + "/_fake/routers", { data: list })
    ).status(),
  ).toBe(204);
}
export async function addRouter(
  name: string,
  host: string,
  middlewares: string[] = [],
) {
  await setRouters([
    ...(await routers()),
    {
      name: name + "@http",
      provider: "http",
      rule: "Host(`" + host + "`)",
      status: "enabled",
      entryPoints: ["websecure"],
      middlewares,
    },
  ]);
}
export async function failTraefik(status: number) {
  expect(
    (
      await (await fake()).post(traefik + "/_fake/status", { data: { status } })
    ).status(),
  ).toBe(204);
}
export async function resetTraefik() {
  expect((await (await fake()).post(traefik + "/_fake/reset")).status()).toBe(
    204,
  );
}

/**
 * Fails the test on CSP violations and on errors the page logs. Chromium logs
 * every 4xx answer; 400, 401, 403 and 409 are answers the dashboard shows to
 * the user, so they are expected in some tests.
 */
export function watchConsole(page: Page) {
  const problems: string[] = [];
  page.on("console", (m) => {
    if (m.type() === "error" && !/status of 40[0139]/.test(m.text()))
      problems.push(m.text());
  });
  page.on("pageerror", (e) => problems.push(e.message));
  return () => expect(problems, "console errors or CSP violations").toEqual([]);
}

export async function blockOtherOrigins(page: Page, origin: string) {
  await page.route("**/*", (route) =>
    new URL(route.request().url()).origin === origin
      ? route.continue()
      : route.abort(),
  );
}

export async function signIn(page: Page) {
  await page.goto("/");
  await page.getByLabel("Password", { exact: true }).fill(password);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "Dashboard", level: 1 }),
  ).toBeVisible();
}

export async function open(
  page: Page,
  tab: "Dashboard" | "Services" | "Activity" | "Settings",
) {
  await page
    .getByRole("navigation", { name: "Dashboard" })
    .getByRole("button", { name: tab })
    .click();
  await expect(
    page.getByRole("heading", { name: tab, level: 1 }),
  ).toBeVisible();
}

/** The row of a hostname on the Services page. */
export const hostRow = (page: Page, hostname: string) =>
  page
    .getByRole("region", { name: "Hostnames" })
    .getByRole("listitem")
    .filter({ hasText: hostname });
