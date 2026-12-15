// Shared helpers for the Playwright suites. They drive the real service and
// the fake Cloudflare and Traefik APIs from cmd/fakes.
import AxeBuilder from "@axe-core/playwright";
import {
  expect,
  request,
  type APIRequestContext,
  type Page,
} from "@playwright/test";

/**
 * Axe violations on the page, with one rule set aside on one kind of element.
 *
 * YADS TreeList names each treeitem by its visible label alone, through
 * aria-labelledby, as the WAI-ARIA tree pattern does. But the treeitem <li>
 * also holds the row's rates and status badge and, when open, every child row.
 * Axe's label-content-name-mismatch (WCAG 2.5.3) compares
 * the name with all of that text and flags every such row, though speech input
 * can still say the label it sees. Only that rule, and only on treeitems, is
 * skipped; every other rule still runs on every element, the tree included.
 */
export async function axeViolations(page: Page) {
  const { violations } = await new AxeBuilder({ page }).analyze();
  return violations.flatMap((violation) => {
    if (violation.id !== "label-content-name-mismatch") return [violation];
    const nodes = violation.nodes.filter(
      (node) => !/^<li\b[^>]*\brole="treeitem"/.test(node.html),
    );
    return nodes.length > 0 ? [{ ...violation, nodes }] : [];
  });
}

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
export function watchConsole(
  page: Page,
  expectedHttpError = (_url: string, _status: number) => false,
) {
  const problems: string[] = [];
  page.on("console", (m) => {
    if (m.type() !== "error") return;
    const status = m.text().match(/status of (\d{3})/);
    if (
      status &&
      (/^40[0139]$/.test(status[1]!) ||
        expectedHttpError(m.location().url, Number(status[1])))
    )
      return;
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
  tab: "Dashboard" | "Services" | "Traffic" | "Activity" | "Settings",
) {
  const rail = page.locator("nav[data-wide-nav]");
  if (await rail.isVisible()) {
    await rail.getByRole("link", { name: tab, exact: true }).click();
  } else {
    const mobile = page.locator("nav[data-mobile-nav]");
    await mobile.locator('button[aria-haspopup="dialog"]').click();
    const sheet = page.getByRole("dialog", { name: "Dashboard", exact: true });
    await expect(sheet).toBeVisible();
    await sheet.getByRole("link", { name: tab, exact: true }).click();
    await expect(sheet).not.toBeVisible();
  }
  await expect(
    page.getByRole("heading", { name: tab, level: 1 }),
  ).toBeVisible();
}

/** The row of a hostname on the Services page. */
export const hostRow = (page: Page, hostname: string) =>
  page
    .getByRole("region", { name: "Hostnames" })
    .getByTestId("hostname-row")
    .filter({ hasText: hostname });

async function readState(context: APIRequestContext) {
  const r = await context.get("/api/state");
  expect(r.ok(), "read /api/state").toBeTruthy();
  return r.json() as Promise<{
    status: { lastPoll: string; paused: boolean };
  }>;
}

/**
 * Waits until the service has finished `count` more polls after this call,
 * so a test can check that something did NOT happen without a fixed sleep.
 * The page must be signed in.
 */
export async function waitForPolls(page: Page, count = 2) {
  let last = (await readState(page.request)).status.lastPoll;
  for (let i = 0; i < count; i++) {
    await expect
      .poll(async () => (await readState(page.request)).status.lastPoll)
      .not.toBe(last);
    last = (await readState(page.request)).status.lastPoll;
  }
}

/**
 * Puts the service back to a known state before a test, whatever an earlier
 * test left behind: syncing resumed. Each test can then run on its own.
 */
export async function resetService(baseURL: string) {
  const context = await request.newContext({ baseURL });
  try {
    const login = await context.post("/api/login", { data: { password } });
    expect(login.ok(), "sign in for reset").toBeTruthy();
    const { csrfToken } = (await login.json()) as { csrfToken: string };
    const resume = await context.put("/api/pause", {
      data: { paused: false },
      headers: { "X-CSRF-Token": csrfToken },
    });
    expect(resume.ok(), "resume syncing").toBeTruthy();
    await context.post("/api/logout", {
      headers: { "X-CSRF-Token": csrfToken },
    });
  } finally {
    await context.dispose();
  }
}

/** Waits for fonts to load and every running animation to finish. */
export async function settle(page: Page) {
  await page.evaluate(async () => {
    await document.fonts.ready;
    await Promise.all(
      document
        .getAnimations()
        .filter((a) => a.effect?.getTiming().iterations !== Infinity)
        .map((a) => a.finished.catch(() => undefined)),
    );
  });
}
