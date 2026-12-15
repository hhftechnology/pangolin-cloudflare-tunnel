import { randomUUID } from "node:crypto";
import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import {
  addRouter,
  blockOtherOrigins,
  failTraefik,
  hostnames,
  hostRow,
  ingress,
  open,
  password,
  recordFor,
  resetService,
  resetTraefik,
  signIn,
  waitForPolls,
  watchConsole,
} from "./e2e";

const tunnelTarget = "6ff42ae2-765d-4adf-8112-31c55c1551ef.cfargotunnel.com";
let checkConsole: (() => void) | undefined;
const deliberateFailures = new Set<string>();

test.beforeEach(async ({ page, baseURL }) => {
  await resetTraefik();
  await resetService(baseURL!);
  await blockOtherOrigins(page, baseURL!);
  checkConsole = watchConsole(page, (url, status) =>
    deliberateFailures.has(`${url} ${status}`),
  );
});
test.afterEach(() => {
  const check = checkConsole;
  checkConsole = undefined;
  try {
    check?.();
  } finally {
    deliberateFailures.clear();
  }
});

test("refuses the API without a session and sends strict security headers", async ({
  request,
}) => {
  const page = await request.get("/");
  expect(page.status()).toBe(200);
  const headers = page.headers();
  expect(headers["content-security-policy"]).toContain("default-src 'self'");
  expect(headers["content-security-policy"]).toContain(
    "frame-ancestors 'none'",
  );
  expect(headers["x-content-type-options"]).toBe("nosniff");
  expect(headers["x-frame-options"]).toBe("DENY");
  expect(headers["referrer-policy"]).toBe("no-referrer");

  expect((await request.get("/api/state")).status()).toBe(401);
  expect((await request.post("/api/sync", { data: {} })).status()).toBe(401);
  expect((await request.get("/healthz")).status()).toBe(200);

  const login = await request.post("/api/login", { data: { password } });
  expect(login.status()).toBe(200);
  expect(login.headers()["set-cookie"]).toMatch(/HttpOnly/i);
  expect(login.headers()["set-cookie"]).toMatch(/SameSite=Strict/i);
  // Signed in, but a write without the CSRF token is still refused.
  expect(
    (await request.put("/api/pause", { data: { paused: true } })).status(),
  ).toBe(403);
  expect((await request.get("/api/state")).status()).toBe(200);
});

test("signs in and shows the tunnel, without accessibility violations", async ({
  page,
}) => {
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
  await page.getByLabel("Password", { exact: true }).fill("not the password");
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByText("Wrong password.")).toBeVisible();
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);

  await page.getByLabel("Password", { exact: true }).fill(password);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "Dashboard", level: 1 }),
  ).toBeVisible();
  const health = page.getByRole("region", { name: "Health" });
  await expect(health.getByText("Healthy")).toBeVisible();
  await expect(health.getByText("FRA08, AMS01")).toBeVisible();
  await expect(page.getByRole("region", { name: "Summary" })).toContainText(
    "Published8",
  );
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);

  for (const tab of ["Services", "Activity", "Settings"] as const) {
    await open(page, tab);
    expect((await new AxeBuilder({ page }).analyze()).violations, tab).toEqual(
      [],
    );
  }
});

test("publishes Pangolin's routers, replaces existing records and removes stale ones", async ({
  page,
}) => {
  await expect.poll(hostnames).toContain("grafana.example.com");
  const rules = await ingress();
  expect(rules.at(-1)).toEqual({ service: "http_status:404" });
  expect(rules.find((r) => r.hostname === "grafana.example.com")).toEqual({
    hostname: "grafana.example.com",
    service: "https://gerbil:443",
    originRequest: {
      httpHostHeader: "grafana.example.com",
      originServerName: "grafana.example.com",
      noTLSVerify: true,
    },
  });
  // vault.example.com had an A record; DNS_OVERWRITE replaced it.
  expect(await recordFor("vault.example.com")).toMatchObject({
    type: "CNAME",
    content: tunnelTarget,
  });
  // A CNAME to this tunnel that no router uses any more is removed.
  await expect.poll(() => recordFor("old.example.com")).toBeUndefined();
  expect(await hostnames()).not.toContain("docs.example.com");

  await signIn(page);
  await open(page, "Services");
  await expect(hostRow(page, "grafana.example.com")).toContainText(
    "Pangolin middleware",
  );
  await expect(
    page.getByText(/cannot confirm that sign-in is required/),
  ).toBeVisible();
  await expect(hostRow(page, "grafana.example.com")).toContainText("DNS ready");
  await expect(hostRow(page, "docs.example.com")).toContainText(
    "Router disabled",
  );
  await page.getByRole("button", { name: "Needs attention" }).click();
  await expect(
    page.getByRole("region", { name: "Hostnames" }).getByRole("listitem"),
  ).toHaveCount(1);
});

test("turns a hostname off and back on", async ({ page }) => {
  await signIn(page);
  await open(page, "Services");
  await hostRow(page, "media.example.com")
    .getByRole("button", { name: "Edit media.example.com" })
    .click();
  const dialog = page.getByRole("dialog");
  await dialog
    .getByRole("switch", { name: "Publish through the tunnel" })
    .click();
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog).toBeHidden();
  await expect(hostRow(page, "media.example.com")).toContainText("Turned off");
  await expect(hostRow(page, "media.example.com")).toContainText("Customized");
  await expect.poll(hostnames).not.toContain("media.example.com");
  await expect.poll(() => recordFor("media.example.com")).toBeUndefined();

  await hostRow(page, "media.example.com")
    .getByRole("button", { name: "Edit media.example.com" })
    .click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Use defaults" })
    .click();
  await expect(page.getByRole("dialog")).toBeHidden();
  await expect.poll(hostnames).toContain("media.example.com");
  await expect
    .poll(() => recordFor("media.example.com"))
    .toMatchObject({ content: tunnelTarget });
});

test("adds and removes a hostname by hand", async ({ page }) => {
  await signIn(page);
  await open(page, "Services");
  await page.getByRole("button", { name: "Add hostname" }).first().click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("Hostname").fill("nas.example.net");
  await dialog.getByLabel("Service URL").fill("http://192.168.1.10:5000");
  await dialog.getByRole("button", { name: "Add hostname" }).click();
  await expect(
    dialog.getByText("No configured Cloudflare zone covers this hostname."),
  ).toBeVisible();
  await dialog.getByLabel("Hostname").fill("nas.example.com");
  await dialog.getByRole("button", { name: "Add hostname" }).click();
  await expect(dialog).toBeHidden();
  await expect(hostRow(page, "nas.example.com")).toContainText("Added here");
  await expect
    .poll(
      async () =>
        (await ingress()).find((r) => r.hostname === "nas.example.com")
          ?.service,
    )
    .toBe("http://192.168.1.10:5000");

  await hostRow(page, "nas.example.com")
    .getByRole("button", { name: "Remove nas.example.com" })
    .click();
  await page
    .getByRole("dialog")
    .getByRole("button", { name: "Remove" })
    .click();
  await expect(hostRow(page, "nas.example.com")).toHaveCount(0);
  await expect.poll(hostnames).not.toContain("nas.example.com");
  await expect.poll(() => recordFor("nas.example.com")).toBeUndefined();
});

test("follows router changes and leaves Cloudflare alone when Traefik fails", async ({
  page,
}) => {
  await signIn(page);
  await addRouter("9-wiki-router", "wiki.example.org", ["badger@http"]);
  await expect.poll(hostnames).toContain("wiki.example.org");
  await expect
    .poll(() => recordFor("wiki.example.org"))
    .toMatchObject({ content: tunnelTarget });

  await failTraefik(503);
  await expect(page.getByText("Traefik cannot be read")).toBeVisible();
  await waitForPolls(page);
  expect(await hostnames()).toContain("wiki.example.org");
  expect(await recordFor("wiki.example.org")).toBeDefined();

  await resetTraefik();
  await expect(page.getByText("Traefik cannot be read")).toBeHidden();
  await expect.poll(hostnames).not.toContain("wiki.example.org");
});

test("pauses syncing, previews the pending change, then applies it on resume", async ({
  page,
}) => {
  const host = "photos-" + randomUUID().slice(0, 8) + ".example.com";
  await signIn(page);
  expect(await hostnames()).not.toContain(host);
  expect(await recordFor(host)).toBeUndefined();
  await page.getByRole("button", { name: "Pause", exact: true }).click();
  await expect(page.getByText("Syncing paused", { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Sync now" })).toBeDisabled();
  await addRouter("10-photos-router", host);
  await waitForPolls(page);
  expect(await hostnames()).not.toContain(host);
  expect(await recordFor(host)).toBeUndefined();

  await open(page, "Activity");
  await page.getByRole("button", { name: "Preview changes" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByText(host).first()).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();

  await page.getByRole("button", { name: "Resume", exact: true }).click();
  await expect.poll(hostnames).toContain(host);
  await expect
    .poll(() => recordFor(host))
    .toMatchObject({ content: tunnelTarget });
  // Identify this test's own successful apply, not an earlier test's run.
  // A scheduled router poll can win the race with the queued settings trigger.
  const applied = page
    .getByRole("list", { name: "Sync history" })
    .locator("li.panel")
    .filter({ hasText: host });
  await expect(applied).toHaveCount(1);
  await expect(applied.locator("summary")).toContainText(
    /Settings changed|Routers changed/,
  );
  await expect(applied.locator("summary")).toContainText("Applied");

  await page.getByRole("button", { name: "Sync now" }).click();
  await expect(page.getByText(/already in sync|Sync finished/)).toBeVisible();
});

test("remembers the theme and signs out", async ({ page }) => {
  await signIn(page);
  await expect(page.locator("html")).toHaveClass(/dark/);
  await page.getByRole("button", { name: "Switch to light mode" }).click();
  await expect(page.locator("html")).not.toHaveClass(/dark/);
  await page.reload();
  await expect(
    page.getByRole("heading", { name: "Dashboard", level: 1 }),
  ).toBeVisible();
  await expect(page.locator("html")).not.toHaveClass(/dark/);
  await page.getByRole("button", { name: "Switch to dark mode" }).click();

  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
  expect((await page.request.get("/api/state")).status()).toBe(401);
});

test("starts and signs in while theme storage is blocked", async ({ page }) => {
  await page.addInitScript(() => {
    Object.defineProperty(window, "localStorage", {
      get() {
        throw new DOMException("Blocked", "SecurityError");
      },
      configurable: true,
    });
  });
  const loginRequests: string[] = [];
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === "/api/login")
      loginRequests.push(request.method());
  });
  await page.goto("/");
  const input = page.getByLabel("Password", { exact: true });
  const submit = page.getByRole("button", { name: "Sign in", exact: true });
  await expect(input).toBeVisible();
  await submit.click();
  expect(
    await input.evaluate(
      (node) => (node as HTMLInputElement).validity.valueMissing,
    ),
  ).toBe(true);
  expect(loginRequests).toEqual([]);
  await input.fill(password);
  await submit.click();
  await expect(
    page.getByRole("heading", { name: "Dashboard", level: 1 }),
  ).toBeVisible();
  expect(loginRequests).toEqual(["POST"]);
  await page.getByRole("button", { name: "Switch to light mode" }).click();
  await expect(page.locator("html")).not.toHaveClass(/dark/);
});

test("a failed sign-out keeps the session after reload until the server revokes it", async ({
  page,
  baseURL,
}) => {
  await signIn(page);
  const logout = new URL("/api/logout", baseURL).href;
  deliberateFailures.add(`${logout} 503`);
  await page.route(
    logout,
    (route) =>
      route.fulfill({
        status: 503,
        json: { error: "The service is restarting." },
      }),
    { times: 1 },
  );
  const signOut = page.getByRole("button", { name: "Sign out" });
  await signOut.click();
  await expect(page.getByText(/You are still signed in/)).toBeVisible();

  // The injected failure never reached the application. Reload must use the
  // still-valid HttpOnly cookie rather than a fake client-only sign-out.
  await page.reload();
  const dashboard = page.getByRole("heading", { name: "Dashboard", level: 1 });
  await expect(dashboard).toBeVisible();
  expect((await page.request.get("/api/state")).status()).toBe(200);

  await signOut.click();
  const signInHeading = page.getByRole("heading", { name: "Sign in" });
  await expect(signInHeading).toBeVisible();
  await page.reload();
  await expect(signInHeading).toBeVisible();
  expect((await page.request.get("/api/state")).status()).toBe(401);
});
