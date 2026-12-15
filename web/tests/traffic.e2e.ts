import { expect, test, type Page } from "@playwright/test";
import { axeViolations, blockOtherOrigins, signIn } from "./e2e";
import { trafficBuckets, trafficTree } from "./traffic.fixture";

// A tree row is its own <li>, which also holds an open parent's children, so
// clicks go to the row itself and toggles to the row's own chevron.
function row(page: Page, name: string) {
  return page
    .getByRole("treeitem", { name, exact: true })
    .locator(":scope > [data-tree-row]");
}

function toggle(page: Page, name: string) {
  return page
    .getByRole("treeitem", { name, exact: true })
    .getByRole("button", { name: "Toggle children" })
    .first();
}

async function supplySnapshot(page: Page) {
  await page.route("**/api/traffic?*", (route) => {
    expect(route.request().headers()["x-pct-profile"]).toBeUndefined();
    return route.fulfill({ json: trafficTree, headers: { ETag: '"tree"' } });
  });
  await page.route("**/api/traffic/series?*", (route) =>
    route.fulfill({
      json: { buckets: trafficBuckets },
      headers: { ETag: '"series"' },
    }),
  );
}

test("traffic dashboard reads all profiles, changes scope and time window, and is keyboard accessible", async ({
  page,
  baseURL,
}) => {
  await blockOtherOrigins(page, baseURL!);
  await supplySnapshot(page);
  await signIn(page);
  const traffic = page
    .locator("nav[data-wide-nav]")
    .getByRole("link", { name: "Traffic" });
  await traffic.focus();
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("img", { name: "Cloudflare edge traffic for All tunnels" }),
  ).toBeVisible();
  await expect(page.getByText("Estimate", { exact: true })).toBeVisible();
  await expect(page.getByText(/Partial totals/)).toBeVisible();
  await expect(
    page.getByRole("combobox", { name: "Tunnel profile" }),
  ).toHaveCount(0);
  expect(await axeViolations(page)).toEqual([]);

  // Walk the tree by keyboard: Right opens example.com, Down steps into it,
  // and Enter chooses grafana.example.com.
  const domain = page.getByRole("treeitem", {
    name: "example.com",
    exact: true,
  });
  await domain.focus();
  await page.keyboard.press("ArrowRight");
  await expect(domain).toHaveAttribute("aria-expanded", "true");
  await page.keyboard.press("ArrowDown");
  const host = page.getByRole("treeitem", { name: "grafana.example.com" });
  await expect(host).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(host).toHaveAttribute("aria-selected", "true");
  await expect(
    page.getByRole("img", {
      name: "Cloudflare edge traffic for grafana.example.com",
    }),
  ).toBeVisible();
  expect(await axeViolations(page)).toEqual([]);
  const change = page.waitForRequest((r) =>
    r.url().includes("traffic/series?window=7d"),
  );
  await page.getByRole("radio", { name: "Last 7 days" }).click();
  expect(new URL((await change).url()).searchParams.get("node")).toBe(
    "prod:com:grafana",
  );

  await page.setViewportSize({ width: 320, height: 844 });
  const windowPicker = page.getByRole("radiogroup", {
    name: "Traffic time window",
  });
  expect(
    await windowPicker.evaluate((el) => el.scrollWidth <= el.clientWidth),
  ).toBe(true);
  await expect(
    windowPicker.getByRole("radio", { name: "Last 7 days" }),
  ).toBeInViewport();
  await page.getByRole("button", { name: "Interval data" }).press("Enter");
  await expect(
    page.getByRole("table", { name: "Intervals for grafana.example.com" }),
  ).toBeVisible();
  await expect(
    page.getByRole("img", {
      name: "Cloudflare edge traffic for grafana.example.com",
    }),
  ).toBeVisible();
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  expect(await axeViolations(page)).toEqual([]);
});

test("revisiting Traffic keeps its scope, chart and loaded time window during revalidation", async ({
  page,
  baseURL,
}, testInfo) => {
  await blockOtherOrigins(page, baseURL!);
  let finish = () => {};
  const pausedResponse = new Promise<void>((resolve) => {
    finish = resolve;
  });
  let delay = true;
  await page.route("**/api/traffic?*", async (route) => {
    if (delay) await pausedResponse;
    await route.fulfill({ json: trafficTree, headers: { ETag: '"tree"' } });
  });
  await page.route("**/api/traffic/series?*", (route) =>
    route.fulfill({
      json: { buckets: trafficBuckets },
      headers: { ETag: '"series"' },
    }),
  );
  await signIn(page);
  const nav = page.locator("nav[data-wide-nav]");
  await nav.getByRole("link", { name: "Traffic" }).click();
  try {
    await expect(
      page.getByRole("status").filter({ hasText: "Loading traffic…" }),
    ).toHaveCount(1);
    await expect(page.locator(".traffic-chart-placeholder")).toBeVisible();
    if (process.env.TRAFFIC_SCREENSHOTS === "1" && !process.env.CI)
      await page.screenshot({
        path: testInfo.outputPath("traffic-first-load.png"),
      });
  } finally {
    delay = false;
    finish();
  }
  await expect(
    page.getByRole("img", { name: "Cloudflare edge traffic for All tunnels" }),
  ).toBeVisible();
  await toggle(page, "example.com").click();
  await row(page, "grafana.example.com").click();
  await page.getByRole("radio", { name: "Last 7 days" }).click();
  const chart = page.getByRole("img", {
    name: "Cloudflare edge traffic for grafana.example.com",
  });
  await expect(chart).toBeVisible();
  await nav.getByRole("link", { name: "Settings" }).click();
  await expect(chart).toBeHidden();
  const recheck = new Promise<void>((resolve) => {
    finish = resolve;
  });
  await page.route("**/api/traffic?*", async (route) => {
    await recheck;
    await route.fulfill({ json: trafficTree });
  });
  await page.route("**/api/traffic/series?*", async (route) => {
    await recheck;
    await route.fulfill({ json: { buckets: trafficBuckets } });
  });
  try {
    await page.goBack();
    await expect(chart).toBeVisible();
    await expect(
      page.getByRole("radio", { name: "Last 7 days" }),
    ).toBeChecked();
    await expect(
      page.getByRole("status").filter({ hasText: "Loading traffic…" }),
    ).toHaveCount(0);
  } finally {
    finish();
  }
});

if (process.env.TRAFFIC_SCREENSHOTS === "1" && !process.env.CI) {
  for (const theme of ["light", "dark"] as const) {
    test(`traffic private captures in ${theme}`, async ({
      page,
      baseURL,
    }, testInfo) => {
      await blockOtherOrigins(page, baseURL!);
      await supplySnapshot(page);
      await page.addInitScript(
        (value) => localStorage.setItem("theme", value),
        theme,
      );
      await page.emulateMedia({ reducedMotion: "reduce" });
      await page.setViewportSize({ width: 1440, height: 900 });
      await signIn(page);
      await page
        .locator("nav[data-wide-nav]")
        .getByRole("link", { name: "Traffic" })
        .click();
      await expect(
        page.getByRole("img", {
          name: "Cloudflare edge traffic for All tunnels",
        }),
      ).toBeVisible();
      await toggle(page, "example.com").click();
      await page.screenshot({
        path: testInfo.outputPath(`traffic-${theme}-desktop.png`),
        fullPage: true,
        animations: "disabled",
      });
      await page.setViewportSize({ width: 390, height: 844 });
      await page.screenshot({
        path: testInfo.outputPath(`traffic-${theme}-mobile.png`),
        fullPage: true,
        animations: "disabled",
      });
    });
  }
}
