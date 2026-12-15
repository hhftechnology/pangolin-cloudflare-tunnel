import { randomUUID } from "node:crypto";
import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { environmentProfile, state as dashboardFixture } from "./fixtures";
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
  await page.getByRole("radio", { name: "Needs attention" }).click();
  await expect(
    page.getByRole("region", { name: "Hostnames" }).getByTestId("hostname-row"),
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
    .getByRole("checkbox", { name: "Publish through the tunnel" })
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
  await dialog.getByRole("combobox", { name: "Domain" }).click();
  await expect(page.getByRole("option", { name: "example.com" })).toBeVisible();
  await expect(page.getByRole("option", { name: "example.org" })).toBeVisible();
  await expect(page.getByRole("option", { name: "example.net" })).toHaveCount(
    0,
  );
  await page.getByRole("option", { name: "example.com" }).click();
  await dialog.getByLabel("Subdomain (optional)").fill("nas");
  await expect(dialog.getByTestId("hostname-preview")).toHaveText(
    "nas.example.com",
  );
  await dialog.getByLabel("Service URL").fill("http://192.168.1.10:5000");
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
  const confirm = page.getByRole("alertdialog");
  await expect(confirm.getByRole("button", { name: "Cancel" })).toBeFocused();
  await page.mouse.click(5, 5);
  await expect(confirm).toBeVisible();
  await confirm.getByRole("button", { name: "Remove nas.example.com" }).click();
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
  const dialog = page.getByRole("complementary", { name: "Pending changes" });
  await expect(dialog.getByText(host).first()).toBeVisible();
  await dialog.getByRole("button", { name: "Close", exact: true }).click();
  await expect(dialog).toBeHidden();

  await page.getByRole("button", { name: "Resume", exact: true }).click();
  await expect.poll(hostnames).toContain(host);
  await expect
    .poll(() => recordFor(host))
    .toMatchObject({ content: tunnelTarget });
  // Identify this test's own successful apply, not an earlier test's run.
  // A scheduled router poll can win the race with the queued settings trigger.
  const applied = page
    .getByTestId("sync-history")
    .getByTestId("sync-run")
    .filter({ hasText: host });
  await expect(applied).toHaveCount(1);
  await expect(applied.getByTestId("sync-run-trigger")).toContainText(
    /Settings changed|Routers changed/,
  );
  await expect(applied.getByTestId("sync-run-trigger")).toContainText(
    "Applied",
  );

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

test("scopes services and previews to the selected tunnel and requires explicit activation", async ({
  page,
}) => {
  const profile = {
    ...environmentProfile,
    id: "fixture-profile",
    label: "Second tunnel",
    legacy: false,
    active: false,
  };
  const existing = [
    environmentProfile,
    ...Array.from({ length: 9 }, (_, index) => ({
      ...environmentProfile,
      id: "fixture-" + (index + 1),
      label: "Existing tunnel " + (index + 1),
      legacy: false,
    })),
  ];
  let created = false;
  let activateCalls = 0;
  let deactivateCalls = 0;
  const selectedHeaders: string[] = [];
  const scope = (route: import("@playwright/test").Route) =>
    route.request().headers()["x-pct-profile"];

  await page.route("**/api/profiles**", async (route) => {
    expect(scope(route)).toBeUndefined();
    const path = new URL(route.request().url()).pathname;
    if (path.endsWith("/deactivate")) {
      expect(path).toBe(`/api/profiles/${profile.id}/deactivate`);
      deactivateCalls++;
      profile.active = false;
      return route.fulfill({ json: profile });
    }
    if (path.endsWith("/activate")) {
      expect(path).toBe(`/api/profiles/${profile.id}/activate`);
      activateCalls++;
      profile.active = true;
      return route.fulfill({ json: profile });
    }
    if (route.request().method() === "POST") {
      expect(route.request().postDataJSON()).toEqual({
        label: profile.label,
        accountId: "a".repeat(32),
        tunnelId: "00000000-0000-0000-0000-000000000001",
        zones: [{ id: "b".repeat(32), domain: "second.example.net" }],
        token: "synthetic-ui-test-value",
      });
      created = true;
      return route.fulfill({ status: 201, json: profile });
    }
    return route.fulfill({
      json: {
        enabled: true,
        profiles: [...existing, ...(created ? [profile] : [])],
      },
    });
  });
  await page.route("**/api/state", (route) => {
    const id = scope(route) ?? "";
    selectedHeaders.push(id);
    const fixture = dashboardFixture();
    fixture.status.hosts = fixture.status.hosts.slice(0, 1).map((host) => ({
      ...host,
      hostname:
        id === profile.id ? "second.example.net" : "original.example.org",
    }));
    return route.fulfill({ json: fixture });
  });
  await page.route("**/api/hostname-defaults", (route) => {
    const id = scope(route);
    expect(["default", profile.id]).toContain(id);
    expect(route.request().method()).toBe("GET");
    return route.fulfill({
      json: id === profile.id ? { originOptions: { connectTimeout: 19 } } : {},
    });
  });
  await page.route("**/api/plan", (route) => {
    expect(scope(route)).toBe(profile.id);
    return route.fulfill({
      json: { hosts: [], ingressChanged: false, dns: [], warnings: [] },
    });
  });

  await page.setViewportSize({ width: 390, height: 840 });
  await signIn(page);
  await open(page, "Settings");
  await page.getByRole("button", { name: "Add tunnel profile" }).click();
  const modal = page.getByRole("dialog");
  await modal.getByLabel("Profile name").fill(profile.label);
  await modal.getByLabel("Cloudflare account ID").fill("a".repeat(32));
  await modal
    .getByLabel("Cloudflare tunnel ID")
    .fill("00000000-0000-0000-0000-000000000001");
  await modal.getByLabel("Zone domain 1").fill("second.example.net");
  await modal.getByLabel("Zone ID 1").fill("b".repeat(32));
  const token = modal.getByLabel("Tunnel/DNS API token", { exact: true });
  await expect(token).toHaveAttribute("type", "password");
  await token.fill("synthetic-ui-test-value");
  await modal.getByRole("button", { name: "Create inactive profile" }).click();

  const picker = page.getByRole("combobox", { name: "Tunnel profile" });
  await expect(picker).toContainText("Second tunnel (inactive)");
  await expect(page.getByText("synthetic-ui-test-value")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Sync now" })).toBeDisabled();
  expect(activateCalls).toBe(0);

  await open(page, "Services");
  await expect(
    page.getByText("second.example.net", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Add hostname", exact: true }),
  ).toHaveCount(0);
  expect(selectedHeaders).toContain(profile.id);
  await open(page, "Activity");
  await page.getByRole("button", { name: "Preview changes" }).click();
  await expect(
    page.getByRole("heading", { name: "Pending changes" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Close", exact: true }).click();

  await open(page, "Settings");
  const profileCard = page.getByRole("article").filter({
    has: page.getByRole("heading", { name: profile.label, exact: true }),
  });
  await profileCard
    .getByRole("button", { name: "Activate", exact: true })
    .click();
  expect(activateCalls).toBe(0);
  await modal
    .getByRole("button", { name: "Activate profile", exact: true })
    .click();
  await expect(page.getByRole("button", { name: "Sync now" })).toBeEnabled();
  expect(activateCalls).toBe(1);

  await profileCard
    .getByRole("button", { name: "Deactivate", exact: true })
    .click();
  await modal
    .getByRole("button", { name: "Deactivate profile", exact: true })
    .click();
  await expect(page.getByRole("button", { name: "Sync now" })).toBeDisabled();
  expect(deactivateCalls).toBe(1);
  await picker.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("option")).toHaveCount(11);
  await page.keyboard.press("Home");
  await page.keyboard.press("Enter");
  await expect(picker).toContainText("Default tunnel");
  await open(page, "Services");
  await expect(
    page.getByText("original.example.org", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("second.example.net", { exact: true }),
  ).toHaveCount(0);
  expect(selectedHeaders).toContain("default");
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
});

test("shows a verified manager image update from the cached endpoint", async ({
  page,
  baseURL,
}) => {
  const title = "Manager update available: 2.10.0";
  const releaseURL =
    "https://github.com/hhftechnology/pangolin-cloudflare-tunnel/releases/tag/v2.10.0";
  await page.route(new URL("/api/updates", baseURL).href, (route) =>
    route.fulfill({
      json: { manager: { version: "2.10.0", url: releaseURL } },
    }),
  );
  await signIn(page);
  await expect(page.getByText(title)).toBeVisible();
  await expect(
    page.getByRole("link", { name: /View release notes/ }),
  ).toHaveAttribute("href", releaseURL);
  await page.getByRole("button", { name: "Dismiss manager update" }).click();
  await expect(page.getByText(title)).toHaveCount(0);
  await open(page, "Settings");
  await expect(page.getByText(title)).toHaveCount(0);
});

test("YADS navigation, reflow, and deferred hostname controls", async ({
  page,
}, testInfo) => {
  test.setTimeout(120_000);
  await signIn(page);
  test.setTimeout(120_000);
  const captures = process.env.PCT_YADS_SCREENSHOTS === "1" && !process.env.CI;
  const widths = captures ? [1366, 390, 320] : [320];
  const themes = ["dark", "light"] as const;
  for (const theme of themes) {
    const toggle = page.getByRole("button", {
      name: "Switch to " + theme + " mode",
    });
    if (await toggle.isVisible()) await toggle.click();
    for (const width of widths) {
      await page.setViewportSize({ width, height: width > 1000 ? 850 : 844 });
      for (const tab of [
        "Dashboard",
        "Services",
        "Traffic",
        "Activity",
        "Settings",
      ] as const) {
        await open(page, tab);
        if (width >= 768) {
          const rail = page.locator("nav[data-wide-nav]");
          const navLink = rail.getByRole("link", { name: tab, exact: true });
          await expect(navLink).toHaveAttribute("aria-current", "page");
          await expect(navLink.locator("svg")).toHaveCount(0);
          await expect(navLink).toHaveCSS("text-decoration-line", "none");
        } else {
          await expect(page.locator("nav[data-wide-nav]")).not.toBeVisible();
          await expect(
            page
              .locator("nav[data-mobile-nav]")
              .getByRole("button", { name: tab, exact: true }),
          ).toHaveAttribute("aria-expanded", "false");
        }
        expect(
          await page.evaluate(() => document.documentElement.scrollWidth),
        ).toBeLessThanOrEqual(width);
        expect(
          (await new AxeBuilder({ page }).analyze()).violations,
          theme + " " + width + "px " + tab,
        ).toEqual([]);
        expect(
          await page.getByRole("main").evaluate((el) => el.scrollTop),
        ).toBe(0);
        if (captures) {
          await page.screenshot({
            path: testInfo.outputPath(
              theme + "-" + width + "-" + tab.toLowerCase() + ".png",
            ),
            fullPage: true,
            animations: "disabled",
          });
        }
      }
      await open(page, "Services");
      await expect(
        page.getByRole("columnheader", { name: "Hostname" }),
      ).toHaveCount(1);
      const filter = page.getByRole("radio", { name: "All", exact: true });
      const group = page.getByRole("radiogroup", { name: "Filter hostnames" });
      const track = await group.boundingBox();
      const last = await group
        .getByRole("radio", { name: "Needs attention" })
        .boundingBox();
      expect(
        track && last && last.y + last.height <= track.y + track.height,
      ).toBe(true);
      await filter.focus();
      await page.keyboard.press("ArrowRight");
      await expect(
        page.getByRole("radio", { name: "Published", exact: true }),
      ).toBeChecked();
      await filter.click();
      await page
        .getByRole("button", { name: "Edit grafana.example.com" })
        .click();
      const dialog = page.getByRole("dialog");
      await expect(
        dialog.getByRole("checkbox", { name: "Publish through the tunnel" }),
      ).toBeChecked();
      if (width === 320) {
        expect(
          (await new AxeBuilder({ page }).analyze()).violations,
          theme + " edit dialog",
        ).toEqual([]);
      }
      if (captures) {
        await page.screenshot({
          path: testInfo.outputPath(theme + "-" + width + "-edit-hostname.png"),
          animations: "disabled",
        });
      }
      await page.keyboard.press("Escape");
    }
  }
});

test("the native desktop rail and phone sheet preserve navigation and keyboard focus", async ({
  page,
}, testInfo) => {
  const captures = process.env.PCT_YADS_SCREENSHOTS === "1" && !process.env.CI;
  await signIn(page);
  const rail = page.locator("nav[data-wide-nav]");
  const traffic = rail.getByRole("link", { name: "Traffic", exact: true });
  await expect(traffic.locator("svg")).toHaveCount(0);
  const logo = rail.getByRole("img", { name: "Pangolin Tunnel" });
  const anchoredX = (await logo.boundingBox())!.x;
  const motion = () =>
    rail.evaluate((element) => {
      const style = getComputedStyle(element);
      return {
        property: style.transitionProperty,
        duration: Math.max(
          ...style.transitionDuration
            .split(",")
            .map((value) =>
              value.trim().endsWith("ms")
                ? parseFloat(value)
                : parseFloat(value) * 1000,
            ),
        ),
      };
    });
  await expect
    .poll(() => rail.evaluate((element) => element.clientWidth))
    .toBe(224);
  if (captures)
    await rail.screenshot({ path: testInfo.outputPath("rail-expanded.png") });
  const normal = await motion();
  expect(normal.property).toContain("width");
  expect(normal.duration).toBeGreaterThan(100);
  await rail.getByRole("button", { name: "Collapse", exact: true }).click();
  await expect(
    rail.getByRole("button", { name: "Expand", exact: true }),
  ).toHaveAttribute("aria-expanded", "false");
  await expect(traffic.locator("svg")).toHaveCount(1);
  await expect
    .poll(() => rail.evaluate((element) => element.clientWidth))
    .toBe(56);
  expect((await logo.boundingBox())!.x).toBe(anchoredX);
  if (captures)
    await rail.screenshot({ path: testInfo.outputPath("rail-collapsed.png") });
  await page.emulateMedia({ reducedMotion: "reduce" });
  await expect
    .poll(async () => (await motion()).duration)
    .toBeLessThan(normal.duration);

  await rail.getByRole("button", { name: "Expand", exact: true }).click();

  await page.setViewportSize({ width: 320, height: 844 });
  const phone = page.locator("nav[data-mobile-nav]");
  await expect(rail).not.toBeVisible();
  const home = phone.getByRole("button", { name: "Dashboard", exact: true });
  await home.focus();
  await page.keyboard.press("Enter");
  const sheet = page.getByRole("dialog", { name: "Dashboard", exact: true });
  await expect(sheet).toBeVisible();
  await expect(
    sheet.getByRole("link", { name: "Dashboard", exact: true }),
  ).toHaveAttribute("aria-current", "page");
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  if (captures)
    await page.screenshot({
      path: testInfo.outputPath("mobile-sheet-open.png"),
      animations: "disabled",
    });
  await page.keyboard.press("Escape");
  await expect(home).toBeFocused();
  await home.press("Enter");
  await sheet
    .getByRole("link", { name: "Settings", exact: true })
    .press("Enter");
  await expect(sheet).not.toBeVisible();
  await expect(
    phone.getByRole("button", { name: "Settings", exact: true }),
  ).toBeFocused();
  await expect(
    page.getByRole("heading", { name: "Settings", level: 1 }),
  ).toBeVisible();
  await page.goBack();
  await expect(
    page.getByRole("heading", { name: "Dashboard", level: 1 }),
  ).toBeVisible();
});

test("sign-in, loading, empty and recoverable page errors follow the dashboard shell", async ({
  page,
  baseURL,
}, testInfo) => {
  const captures = process.env.PCT_YADS_SCREENSHOTS === "1" && !process.env.CI;
  const capture = async (name: string) => {
    if (captures) {
      await page.screenshot({
        path: testInfo.outputPath(name + ".png"),
        animations: "disabled",
      });
    }
  };
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  await capture("mobile-sign-in");

  let release: () => void = () => {};
  const initial = new Promise<void>((resolve) => {
    release = resolve;
  });
  let failing = false;
  let loadComplete = false;
  const empty = dashboardFixture();
  empty.status.hosts = [];
  empty.rules = [];
  await page.route("**/api/state", async (route) => {
    if (!loadComplete) await initial;
    if (failing) {
      deliberateFailures.add(baseURL + "/api/state 503");
      return route.fulfill({
        status: 503,
        json: { error: "Router service is restarting." },
      });
    }
    return route.fulfill({ json: empty });
  });
  await page.getByLabel("Password", { exact: true }).fill(password);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  try {
    await expect(
      page.getByRole("status").filter({ hasText: "Loading dashboard…" }),
    ).toHaveCount(1);
    await capture("mobile-loading");
  } finally {
    loadComplete = true;
    release();
  }
  await open(page, "Services");
  await expect(page.getByText("No hostnames yet")).toBeVisible();
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  await capture("mobile-empty");

  failing = true;
  await page.getByRole("button", { name: "Refresh", exact: true }).click();
  await expect(page.getByText("Router service is restarting.")).toBeVisible();
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  await capture("mobile-recoverable-error");
  failing = false;
  await page.getByRole("button", { name: "Refresh", exact: true }).click();
  await expect(
    page.getByText("Router service is restarting."),
  ).not.toBeVisible();
});

test("page motion keeps content visible and the native Activity panel pushes and stacks", async ({
  page,
}, testInfo) => {
  await signIn(page);
  await page.emulateMedia({ reducedMotion: "no-preference" });
  const nav = page.locator("nav[data-wide-nav]");
  const activity = nav.getByRole("link", { name: "Activity" });
  await activity.click();
  const route = page.locator("main > .route-enter").filter({
    has: page.getByRole("heading", { name: "Sync history" }),
  });
  await expect(route).toHaveCSS("animation-name", "route-enter");
  expect(
    await route.evaluate((el) => {
      const style = getComputedStyle(el);
      const root = getComputedStyle(document.documentElement);
      const duration = root
        .getPropertyValue("--transition-duration-fast")
        .trim();
      const milliseconds = (value: string) =>
        parseFloat(value) * (value.endsWith("ms") ? 1 : 1000);
      return [
        milliseconds(style.animationDuration) === milliseconds(duration),
        style.opacity,
      ];
    }),
  ).toEqual([true, "1"]);
  const trigger = page.getByRole("button", { name: "Preview changes" });
  let release = () => {};
  const delayed = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/api/plan", async (route) => {
    await delayed;
    await route.fulfill({ json: { dns: [], ingressChanged: false } });
  });
  const panel = page.getByRole("complementary", { name: "Pending changes" });
  const width = await page.getByRole("main").evaluate((el) => el.clientWidth);
  try {
    await trigger.click();
    const loading = panel
      .getByRole("status")
      .filter({ hasText: "Checking pending changes…" });
    await expect(loading).toHaveCount(1);
    await expect(
      panel.locator('[aria-busy="true"] .animate-skeleton-pulse').first(),
    ).toBeVisible();
    await expect
      .poll(() => page.getByRole("main").evaluate((el) => el.clientWidth))
      .toBeLessThan(width);
    await expect(panel).toBeFocused();
    if (process.env.PCT_YADS_SCREENSHOTS === "1" && !process.env.CI)
      await page.screenshot({
        path: testInfo.outputPath("desktop-panel-loading.png"),
      });
  } finally {
    release();
  }
  await expect(
    panel.getByRole("status").filter({ hasText: "Checking pending changes…" }),
  ).toHaveCount(0);
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
  await expect(trigger).toBeFocused();
  expect(await page.getByRole("main").evaluate((el) => el.clientWidth)).toBe(
    width,
  );

  await page.emulateMedia({ reducedMotion: "reduce" });
  await nav.getByRole("link", { name: "Settings" }).click();
  await expect(page.locator("main > .route-enter:visible")).toHaveCSS(
    "animation-name",
    "none",
  );
  await page.goBack();
  await expect(trigger).toBeVisible();
  await page.setViewportSize({ width: 390, height: 844 });
  await trigger.click();
  await expect(panel).toBeVisible();
  const [mainBounds, panelBounds] = await Promise.all([
    page.getByRole("main").boundingBox(),
    panel.boundingBox(),
  ]);
  expect(panelBounds!.y).toBeGreaterThanOrEqual(
    mainBounds!.y + mainBounds!.height,
  );
  expect(panelBounds!.width).toBeGreaterThan(330);
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  if (process.env.PCT_YADS_SCREENSHOTS === "1" && !process.env.CI)
    await page.screenshot({
      path: testInfo.outputPath("mobile-panel-open.png"),
    });
});

test("edits hostname options on a narrow viewport and applies profile defaults to new routes", async ({
  page,
}, testInfo) => {
  await page.setViewportSize({ width: 320, height: 800 });
  await signIn(page);
  await open(page, "Settings");
  const defaults = page.getByRole("region", {
    name: "Default hostname options",
  });
  await defaults
    .getByRole("button", { name: "Edit hostname defaults" })
    .click();
  await defaults.getByRole("button", { name: /^Connection\b/ }).click();
  await defaults.getByLabel("Connect Timeout", { exact: true }).fill("31");
  await defaults.getByRole("button", { name: /^TLS\b/ }).click();
  await defaults
    .getByRole("checkbox", { name: "Use HTTP/2 to origin" })
    .click();
  await defaults
    .getByRole("button", { name: "Save hostname defaults" })
    .click();
  await expect(defaults.getByText("Customized for this profile")).toBeVisible();

  try {
    await open(page, "Services");
    await page
      .getByRole("button", { name: "Add hostname", exact: true })
      .click();
    const dialog = page.getByRole("dialog", { name: "Add a hostname" });
    const id = "origin-" + randomUUID().slice(0, 8);
    const hostname = id + ".example.com";
    await dialog.getByLabel("Subdomain (optional)", { exact: true }).fill(id);
    await expect(dialog.getByTestId("hostname-preview")).toHaveText(hostname);
    await dialog.getByLabel("Path (optional)", { exact: true }).fill("^/blog");
    await dialog
      .getByLabel("Service URL", { exact: true })
      .fill("https://app:8443");
    await dialog.getByRole("button", { name: /^TLS\b/ }).click();
    await dialog
      .getByLabel("Origin Server Name", { exact: true })
      .fill("app.example.com");
    await dialog
      .getByLabel("CA Pool", { exact: true })
      .fill("/etc/cloudflared/ca.pem");
    await dialog.getByLabel("TLS Timeout", { exact: true }).fill("12");
    const http2 = dialog.getByRole("checkbox", {
      name: "Use HTTP/2 to origin",
    });
    await expect(http2).toBeChecked();
    await http2.click();
    await expect(http2).not.toBeChecked();
    await dialog.getByRole("button", { name: /^Access\b/ }).click();
    await expect(
      dialog.getByText(
        "Cloudflare Access setup is not enabled for this tunnel profile.",
      ),
    ).toBeVisible();
    expect(
      await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth),
    ).toBe(true);
    expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
    if (process.env.PCT_YADS_SCREENSHOTS === "1" && !process.env.CI) {
      await dialog
        .getByRole("button", { name: /^TLS\b/ })
        .scrollIntoViewIfNeeded();
      await page.screenshot({
        path: testInfo.outputPath("hostname-options-mobile.png"),
        animations: "disabled",
      });
    }
    await dialog.getByRole("button", { name: "Add hostname" }).click();
    await expect(dialog).toBeHidden();
    await expect
      .poll(async () =>
        (await ingress()).find((route) => route.hostname === hostname),
      )
      .toMatchObject({
        path: "^/blog",
        service: "https://app:8443",
        originRequest: {
          originServerName: "app.example.com",
          caPool: "/etc/cloudflared/ca.pem",
          tlsTimeout: 12,
          http2Origin: false,
          connectTimeout: 31,
        },
      });
    await hostRow(page, hostname)
      .getByRole("button", { name: "Edit " + hostname })
      .click();
    const edit = page.getByRole("dialog", { name: "Edit " + hostname });
    await edit
      .getByRole("button", { name: "Use saved hostname defaults" })
      .click();
    await expect(
      edit.getByLabel("Path (optional)", { exact: true }),
    ).toHaveValue("^/blog");
    await edit.getByRole("button", { name: "Save", exact: true }).click();
    await expect(edit).toBeHidden();
    await expect
      .poll(
        async () =>
          (await ingress()).find((route) => route.hostname === hostname)
            ?.originRequest ?? {},
      )
      .toEqual({ connectTimeout: 31, http2Origin: true });
  } finally {
    if (await page.getByRole("dialog").count())
      await page.keyboard.press("Escape");
    await open(page, "Settings");
    await defaults
      .getByRole("button", { name: "Edit hostname defaults" })
      .click();
    await defaults
      .getByRole("button", { name: "Clear custom options" })
      .click();
    await defaults
      .getByRole("button", { name: "Save hostname defaults" })
      .click();
    await expect(defaults.getByText("Using tunnel defaults")).toBeVisible();
  }
});

test("hostname editor controls align above their help and stack cleanly on mobile", async ({
  page,
}, testInfo) => {
  await signIn(page);
  await open(page, "Services");

  async function fieldBox(control: import("@playwright/test").Locator) {
    await expect(control).toBeVisible();
    return control.evaluate((node) => {
      const description = (node.getAttribute("aria-describedby") ?? "")
        .split(/\s+/)
        .map((id) => node.ownerDocument.getElementById(id))
        .find((part) => part?.textContent?.trim());
      if (!description) throw new Error("Control is missing associated help");
      const box = node.getBoundingClientRect();
      const helper = description.getBoundingClientRect();
      return {
        x: box.x,
        y: box.y,
        width: box.width,
        bottom: box.bottom,
        helpY: helper.y,
        helpBottom: helper.bottom,
      };
    });
  }

  async function checkPair(
    a: import("@playwright/test").Locator,
    b: import("@playwright/test").Locator,
    stacked = false,
  ) {
    const [left, right] = await Promise.all([fieldBox(a), fieldBox(b)]);
    expect(left.helpY).toBeGreaterThanOrEqual(left.bottom);
    expect(right.helpY).toBeGreaterThanOrEqual(right.bottom);
    if (stacked) {
      expect(right.y).toBeGreaterThan(left.helpBottom);
      expect(Math.abs(left.x - right.x)).toBeLessThanOrEqual(1);
    } else {
      expect(right.x).toBeGreaterThan(left.x);
      expect(Math.abs(left.y - right.y)).toBeLessThanOrEqual(1);
      // YADS Input measures inside its one-pixel frame; Select owns its border.
      expect(Math.abs(left.width - right.width)).toBeLessThanOrEqual(2);
    }
  }

  const screenshot = async (name: string) => {
    if (process.env.PCT_YADS_SCREENSHOTS === "1" && !process.env.CI)
      await page.screenshot({
        path: testInfo.outputPath(name),
        animations: "disabled",
      });
  };
  const dialog = page.getByRole("dialog");
  const field = (name: string) => dialog.getByLabel(name, { exact: true });
  await page.getByRole("button", { name: "Add hostname", exact: true }).click();
  await checkPair(
    field("Subdomain (optional)"),
    dialog.getByRole("combobox", { name: "Domain" }),
  );
  await checkPair(field("Path (optional)"), field("Service URL"));
  await screenshot("hostname-alignment-add-desktop.png");
  await page.keyboard.press("Escape");

  await hostRow(page, "media.example.com")
    .getByRole("button", { name: "Edit media.example.com" })
    .click();
  await checkPair(field("Path (optional)"), field("Service URL"));
  await dialog.getByRole("button", { name: /^Connection\b/ }).click();
  const pairs = [
    ["Connect Timeout", "Keep-Alive Timeout"],
    ["Keep-Alive Connections", "TCP Keep-Alive Interval"],
  ] as const;
  for (const [left, right] of pairs) await checkPair(field(left), field(right));
  expect(
    Math.abs(
      (await fieldBox(dialog.getByRole("combobox", { name: "Proxy Type" })))
        .width - (await fieldBox(field("Connect Timeout"))).width,
    ),
  ).toBeLessThanOrEqual(2);
  await field("Connect Timeout").scrollIntoViewIfNeeded();
  await screenshot("hostname-alignment-connection-desktop.png");
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);

  for (const width of [390, 320]) {
    await page.setViewportSize({ width, height: 844 });
    await checkPair(field("Path (optional)"), field("Service URL"), true);
    for (const [left, right] of pairs)
      await checkPair(field(left), field(right), true);
    expect(
      await dialog.evaluate(
        (element) => element.scrollWidth <= element.clientWidth,
      ),
    ).toBe(true);
  }
  await field("Connect Timeout").scrollIntoViewIfNeeded();
  await screenshot("hostname-alignment-connection-mobile.png");
  await page.keyboard.press("Escape");

  await page.setViewportSize({ width: 1366, height: 850 });
  await open(page, "Settings");
  const defaults = page.getByRole("region", {
    name: "Default hostname options",
  });
  await defaults
    .getByRole("button", { name: "Edit hostname defaults" })
    .click();
  await defaults.getByRole("button", { name: /^Connection\b/ }).click();
  for (const [left, right] of pairs)
    await checkPair(
      defaults.getByLabel(left, { exact: true }),
      defaults.getByLabel(right, { exact: true }),
    );
});
