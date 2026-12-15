// A recorded tour of the dashboard, kept as evidence of each step working:
// a video, a trace and one still per step. It runs against any stack:
//
//   pnpm walkthrough                    # the real service with the fakes
//   E2E_BASE_URL=http://127.0.0.1:18490 E2E_PASSWORD=... pnpm walkthrough
//
// Each step checks what it shows with web-first assertions. The pauses
// between steps (WALKTHROUGH_DWELL_MS) only give a viewer time to read the
// recording; no check depends on them.
//
// With WALKTHROUGH_FAKES=1 it also changes the fake Traefik to show a new
// router being published and a Traefik outage. With WALKTHROUGH_PANGOLIN_API
// and the admin login it creates and deletes a resource in a real Pangolin.
import { expect, request, test, type Page } from "@playwright/test";
import {
  addRouter,
  blockOtherOrigins,
  failTraefik,
  hostRow,
  hostnames,
  open,
  password,
  resetTraefik,
  settle,
  waitForPolls,
} from "./e2e";

const label = process.env.WALKTHROUGH_LABEL ?? "fakes";
const dwell = Number(process.env.WALKTHROUGH_DWELL_MS ?? 3000);
const fakes = process.env.WALKTHROUGH_FAKES === "1";
const pangolin = process.env.WALKTHROUGH_PANGOLIN_API;
const domain = process.env.WALKTHROUGH_DOMAIN ?? "example.com";

test.setTimeout(15 * 60_000);
test.use({ colorScheme: "dark" });

test(`walkthrough (${label})`, async ({ page, baseURL }, info) => {
  let n = 0;
  async function step(name: string, run: () => Promise<void>) {
    await test.step(name, async () => {
      await run();
      await settle(page);
      n++;
      await page.screenshot({
        path: info.outputPath(
          `${String(n).padStart(2, "0")}-${name.replace(/\W+/g, "-")}.png`,
        ),
        animations: "disabled",
      });
      // Viewing time for the recording only.
      await page.waitForTimeout(dwell);
    });
  }

  if (fakes) await resetTraefik();
  await blockOtherOrigins(page, baseURL!);

  await step("sign-in page", async () => {
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
  });
  await step("wrong password is refused", async () => {
    await page.getByLabel("Password", { exact: true }).fill("not the password");
    await page.getByRole("button", { name: "Sign in", exact: true }).click();
    await expect(page.getByText("Wrong password.")).toBeVisible();
  });
  await step("signed in to the dashboard", async () => {
    await page.getByLabel("Password", { exact: true }).fill(password);
    await page.getByRole("button", { name: "Sign in", exact: true }).click();
    await expect(
      page.getByRole("heading", { name: "Dashboard", level: 1 }),
    ).toBeVisible();
    await expect(page.getByRole("region", { name: "Summary" })).toBeVisible();
  });
  await step("tunnel health", async () => {
    await page.getByRole("region", { name: "Health" }).scrollIntoViewIfNeeded();
  });
  await step("recent changes", async () => {
    await page
      .getByRole("region", { name: "Recent changes" })
      .scrollIntoViewIfNeeded();
  });

  await step("services list", async () => {
    await open(page, "Services");
    await expect(
      page.getByRole("region", { name: "Hostnames" }).getByRole("listitem"),
    ).not.toHaveCount(0);
  });
  for (const filter of ["Published", "Not published", "Needs attention"]) {
    await step(`filter ${filter}`, async () => {
      await page.getByRole("button", { name: filter, exact: true }).click();
      await expect(
        page.getByRole("button", { name: filter, exact: true }),
      ).toHaveAttribute("aria-pressed", "true");
    });
  }
  await step("all hostnames", async () => {
    await page.getByRole("button", { name: "All", exact: true }).click();
  });
  const first = await firstPublished(page);
  await step("search", async () => {
    await page
      .getByRole("searchbox", { name: "Search hostnames" })
      .fill(first.split(".")[0]!);
    await expect(hostRow(page, first)).toBeVisible();
  });
  await step("hostname settings", async () => {
    await page.getByRole("searchbox", { name: "Search hostnames" }).fill("");
    await hostRow(page, first)
      .getByRole("button", { name: "Edit " + first })
      .click();
    await expect(page.getByRole("dialog")).toBeVisible();
  });
  await step("closed without saving", async () => {
    await page
      .getByRole("dialog")
      .getByRole("button", { name: "Cancel" })
      .click();
    await expect(page.getByRole("dialog")).toBeHidden();
  });
  await step("add hostname form", async () => {
    await page.getByRole("button", { name: "Add hostname" }).first().click();
    await expect(page.getByRole("dialog")).toBeVisible();
  });
  await step("add hostname closed", async () => {
    await page
      .getByRole("dialog")
      .getByRole("button", { name: "Cancel" })
      .click();
    await expect(page.getByRole("dialog")).toBeHidden();
  });

  if (fakes) {
    await step("a new Traefik router is published", async () => {
      await addRouter("90-wiki-router", "wiki.example.com", ["badger@http"]);
      await expect(hostRow(page, "wiki.example.com")).toContainText(
        "Published",
      );
      await expect(hostRow(page, "wiki.example.com")).toContainText(
        "DNS ready",
      );
    });
    await step("Traefik outage leaves Cloudflare alone", async () => {
      await failTraefik(503);
      await open(page, "Dashboard");
      await expect(page.getByText("Traefik cannot be read")).toBeVisible();
      await waitForPolls(page);
      await expect.poll(hostnames).toContain("wiki.example.com");
    });
    await step("Traefik back, stale route removed", async () => {
      await resetTraefik();
      await expect(page.getByText("Traefik cannot be read")).toBeHidden();
      await expect.poll(hostnames).not.toContain("wiki.example.com");
      await open(page, "Services");
      await expect(hostRow(page, "wiki.example.com")).toHaveCount(0);
    });
  }

  if (pangolin) {
    const api = await pangolinSession(pangolin);
    let id = 0;
    try {
      await step("resource created in Pangolin is published", async () => {
        id = await api.createResource("wiki");
        const host = "wiki." + domain;
        await expect(hostRow(page, host)).toContainText("Published", {
          timeout: 60_000,
        });
        await expect(hostRow(page, host)).toContainText("DNS ready", {
          timeout: 60_000,
        });
      });
      await step("resource deleted in Pangolin is removed", async () => {
        await api.deleteResource(id);
        id = 0;
        const host = "wiki." + domain;
        await expect(hostRow(page, host)).toHaveCount(0, { timeout: 60_000 });
      });
    } finally {
      if (id) await api.deleteResource(id);
      await api.dispose();
    }
  }

  await step("activity history", async () => {
    await open(page, "Activity");
    await expect(
      page.getByRole("list", { name: "Sync history" }),
    ).toBeVisible();
  });
  await step("one run opened", async () => {
    await page.locator("details summary").first().click();
  });
  await step("preview of the next sync", async () => {
    await page.getByRole("button", { name: "Preview changes" }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
  });
  await step("preview closed", async () => {
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toBeHidden();
  });

  await step("syncing paused", async () => {
    await page.getByRole("button", { name: "Pause", exact: true }).click();
    await expect(
      page.getByText("Syncing paused", { exact: true }),
    ).toBeVisible();
    await expect(page.getByRole("button", { name: "Sync now" })).toBeDisabled();
  });
  await step("syncing resumed", async () => {
    await page.getByRole("button", { name: "Resume", exact: true }).click();
    await expect(page.getByText("Syncing resumed.")).toBeVisible();
  });
  await step("sync now", async () => {
    await page.getByRole("button", { name: "Sync now" }).click();
    await expect(
      page.getByText(/already in sync|Sync finished/).first(),
    ).toBeVisible();
  });

  await step("settings", async () => {
    await open(page, "Settings");
    await expect(page.getByText("SYNC_MAX_REMOVE_PERCENT")).toBeVisible();
  });
  await step("settings, lower half", async () => {
    await page.mouse.wheel(0, 2000);
  });
  await step("light mode", async () => {
    await page.getByRole("button", { name: "Switch to light mode" }).click();
    await expect(page.locator("html")).not.toHaveClass(/dark/);
  });
  await step("dashboard in light mode", async () => {
    await open(page, "Dashboard");
  });
  await step("services in light mode", async () => {
    await open(page, "Services");
  });
  await step("dark mode", async () => {
    await page.getByRole("button", { name: "Switch to dark mode" }).click();
    await expect(page.locator("html")).toHaveClass(/dark/);
  });
  await step("signed out", async () => {
    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
  });
});

// The first published hostname that is not a wildcard, to search for.
async function firstPublished(page: Page) {
  const rows = page
    .getByRole("region", { name: "Hostnames" })
    .getByRole("listitem")
    .filter({ hasText: "Published" });
  await expect(rows.first()).toBeVisible();
  const names = await rows.locator(".hostname").allTextContents();
  const host = names.map((n) => n.trim()).find((n) => !n.startsWith("*"));
  expect(host, "a published hostname that is not a wildcard").toBeDefined();
  return host!;
}

// A session on Pangolin's API. Pangolin marks its cookie Secure and the
// test stack is plain HTTP on loopback, so the cookie is carried by hand.
async function pangolinSession(base: string) {
  const email = process.env.WALKTHROUGH_PANGOLIN_EMAIL!;
  const secret = process.env.WALKTHROUGH_PANGOLIN_PASSWORD!;
  const org = process.env.WALKTHROUGH_PANGOLIN_ORG!;
  const context = await request.newContext();
  const headers: Record<string, string> = {
    "X-CSRF-Token": "x-csrf-protection",
  };
  const call = async (method: string, path: string, data?: unknown) => {
    const r = await context.fetch(base + path, { method, data, headers });
    const cookies = r
      .headersArray()
      .filter((h) => h.name.toLowerCase() === "set-cookie")
      .map((h) => h.value.split(";")[0]!)
      .filter((c) => !c.endsWith("="));
    if (cookies.length) headers.Cookie = cookies.join("; ");
    expect(r.status(), `Pangolin ${method} ${path}`).toBeLessThan(300);
    return (await r.json()).data;
  };
  await call("POST", "/auth/login", { email, password: secret });
  const { sites } = await call("GET", `/org/${org}/sites`);
  const siteId = sites[0].siteId as number;
  return {
    async createResource(name: string) {
      const res = await call("PUT", `/org/${org}/resource`, {
        name,
        subdomain: name,
        domainId: "domain1",
        mode: "http",
      });
      await call("PUT", `/resource/${res.resourceId}/target`, {
        siteId,
        ip: "10.20.30.40",
        port: 8080,
        method: "http",
        enabled: true,
      });
      return res.resourceId as number;
    },
    deleteResource: (id: number) => call("DELETE", `/resource/${id}`),
    dispose: () => context.dispose(),
  };
}
