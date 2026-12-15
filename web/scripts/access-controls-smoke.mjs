import assert from "node:assert/strict";
import { mkdirSync } from "node:fs";
import { chromium, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { environmentProfile, host, state } from "../tests/fixtures.ts";

// Run the dashboard on loopback (e.g. pnpm dev --host 127.0.0.1 --port 18884),
// then run: node scripts/access-controls-smoke.mjs
// Local opt-in captures: PCT_ACCESS_CAPTURES=1 node scripts/access-controls-smoke.mjs
// Every dashboard API response comes from the fixture below; no provider traffic.
const origin = new URL(
  process.env.PCT_ACCESS_UI_URL ?? "http://127.0.0.1:18884",
);
assert(
  ["127.0.0.1", "localhost", "[::1]"].includes(origin.hostname),
  "Use a disposable loopback dashboard.",
);
const root = origin.origin;
const captureEvidence =
  process.env.PCT_ACCESS_CAPTURES === "1" && !process.env.CI;
const output =
  process.env.PCT_ACCESS_CAPTURE_DIR ?? "test-results/access-controls";
if (captureEvidence) mkdirSync(output, { recursive: true });
const browser = await chromium.launch({
  executablePath: process.env.PCT_CHROME_PATH,
});
try {
  for (const [width, height, mode] of [
    [1366, 850, "light"],
    [1366, 850, "dark"],
    [390, 844, "light"],
    [390, 844, "dark"],
    [320, 844, "light"],
    [320, 844, "dark"],
  ]) {
    const context = await browser.newContext({
      viewport: { width, height },
      colorScheme: mode,
    });
    const page = await context.newPage();
    await page.addInitScript(
      (theme) => localStorage.setItem("theme", theme),
      mode,
    );
    await page.emulateMedia({ reducedMotion: "reduce" });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const requests = [];
    const one = "library.example.com",
      two = "photos.example.org",
      retired = "vault.example.net";
    const engine = state();
    engine.settings.accessSetup = true;
    engine.status.hosts = [
      host({ hostname: one }),
      host({ hostname: two }),
      host({
        hostname: "chat.example.com",
        accessManaged: true,
        accessVerified: true,
      }),
      host({ hostname: retired, status: "disabled" }),
    ];
    let controls = {
      defaultPolicyId: "staff",
      hostModes: { [retired]: "unpublished" },
    };
    const expires = "2099-12-15T09:00:00Z";
    let review;
    await page.route("**/*", async (route) => {
      const request = route.request();
      const url = new URL(request.url());
      if (url.origin !== root) return route.abort();
      if (!url.pathname.startsWith("/api/")) return route.continue();
      const method = request.method();
      const body = request.postDataJSON();
      if (method !== "GET") requests.push([url.pathname, body]);
      const json = (data) => route.fulfill({ json: data });
      switch (url.pathname) {
        case "/api/session":
          return json({
            authenticated: true,
            authMode: "password",
            csrfToken: "local-fixture",
            version: "local-ui-fixture",
          });
        case "/api/profiles":
          return json({ enabled: false, profiles: [environmentProfile] });
        case "/api/state":
          return json(engine);
        case "/api/updates":
          return json({});
        case "/api/hostname-defaults":
          return json({
            originOptions: { connectTimeout: 31, http2Origin: true },
          });
        case "/api/access/preview":
          return json({
            id: "fake-protect-review",
            hostname: body.hostname,
            service: body.service,
            policy: "Staff team",
            expires,
            tunedOrigin: true,
          });
        case "/api/access/controls":
          return json(controls);
        case "/api/access/policies":
          return json([{ id: "staff", name: "Staff team" }]);
        case "/api/access/default":
          controls = {
            ...controls,
            defaultPolicyId: body.policyId || undefined,
          };
          return json(controls);
        case "/api/access/exclusion":
          controls = {
            ...controls,
            hostModes: {
              ...controls.hostModes,
              [body.hostname]: body.excluded ? "exclude" : undefined,
            },
          };
          return json(controls);
        case "/api/access/change-preview":
          review = {
            id: "mock-review",
            action: body.action,
            expires,
            entries: (body.hostnames ?? [body.hostname]).map((hostname) => ({
              hostname,
              policy: "Staff team",
              ...(hostname === two
                ? { issue: "Existing external Access application." }
                : {}),
            })),
          };
          return json(review);
        case "/api/access/change-apply":
          return json({
            entries: review.entries
              .filter((entry) => !entry.issue)
              .map(({ hostname }) => ({ hostname, status: "success" })),
          });
        default:
          throw new Error("Unexpected API " + url.pathname);
      }
    });
    const capture = async (name) => {
      const overflow = await page.evaluate(
        () => document.documentElement.scrollWidth > innerWidth,
      );
      assert.equal(
        await page.evaluate(() =>
          document.documentElement.classList.contains("dark"),
        ),
        mode === "dark",
      );
      assert.equal(overflow, false, "page width overflow: " + name);
      const axe = (await new AxeBuilder({ page }).analyze()).violations;
      assert.deepEqual(
        axe.map(({ id, nodes }) => ({ id, nodes: nodes.map((n) => n.target) })),
        [],
        name,
      );
      if (captureEvidence)
        await page.screenshot({
          path: output + "/" + width + "-" + mode + "-" + name + ".png",
          animations: "disabled",
        });
    };
    await page.goto(root + "/#Services");
    await page
      .getByRole("button", { name: "Review bulk Access setup" })
      .click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("checkbox", { name: one }).check();
    await dialog.getByRole("checkbox", { name: two }).check();
    await dialog
      .getByRole("button", { name: "Preview selected hostnames" })
      .click();
    await expect(
      dialog.getByText("Existing external Access application."),
    ).toBeVisible();
    await capture("bulk-preview");
    await dialog
      .getByRole("button", { name: "Apply Access to reviewed hostnames" })
      .click();
    await expect(dialog.getByText("Applied", { exact: true })).toBeVisible();
    await expect(dialog.getByText(two)).toHaveCount(0);
    await page.keyboard.press("Escape");

    await page
      .getByRole("button", { name: "Cloudflare Access for chat.example.com" })
      .click();
    await dialog
      .getByRole("button", { name: "Exclude from auto-protect" })
      .click();
    await expect(
      dialog.getByText(/Current Access and publication were not changed/),
    ).toBeVisible();
    await dialog
      .getByRole("button", { name: "Make public", exact: true })
      .click();
    await dialog.getByRole("button", { name: "Preview public access" }).click();
    await expect(
      dialog.getByRole("heading", { name: "Make public" }),
    ).toBeFocused();
    await capture("public-confirmation");
    const previousCount = requests.length;
    await dialog
      .getByLabel("Type the hostname to confirm")
      .fill("wrong.example.com");
    await dialog
      .getByRole("button", { name: "Make public", exact: true })
      .click();
    await expect(dialog.getByText(/Type the hostname exactly/)).toBeVisible();
    assert.equal(requests.length, previousCount);
    await dialog
      .getByLabel("Type the hostname to confirm")
      .fill("chat.example.com");
    await dialog
      .getByRole("button", { name: "Make public", exact: true })
      .click();
    await expect(dialog.getByText("Applied", { exact: true })).toBeVisible();
    await page.keyboard.press("Escape");
    await page
      .getByRole("button", { name: "Cloudflare Access for chat.example.com" })
      .click();
    await dialog
      .getByRole("button", { name: "Unpublish and remove Access", exact: true })
      .click();
    await dialog.getByRole("button", { name: "Preview unpublish" }).click();
    await expect(
      dialog.getByText(/Automatic sync will not republish/),
    ).toBeVisible();
    await capture("unpublish-review");
    await page.keyboard.press("Escape");

    await page.evaluate(() => {
      location.hash = "Settings";
    });
    await page.getByRole("button", { name: "Configure auto-protect" }).click();
    await expect(dialog.getByText("Auto-protect is enabled.")).toBeVisible();
    await capture("auto-protect");
    await dialog.getByRole("button", { name: "Turn off auto-protect" }).click();
    await expect(
      dialog.getByText(/Existing Access applications were not changed/),
    ).toBeVisible();
    await page.keyboard.press("Escape");
    await page.evaluate(() => {
      location.hash = "Services";
    });
    await page
      .getByRole("button", { name: "Add hostname", exact: true })
      .click();
    const editor = page.getByRole("dialog", { name: "Add a hostname" });
    await editor
      .getByLabel("Subdomain (optional)", { exact: true })
      .fill("new-protected");
    await editor
      .getByLabel("Service URL", { exact: true })
      .fill("https://fixture:8443");
    await editor.getByRole("button", { name: /^TLS\b/ }).click();
    const h2 = editor.getByRole("switch", { name: "Use HTTP/2 to origin" });
    await expect(h2).toBeChecked();
    await h2.click();
    await editor.getByLabel("TLS Timeout", { exact: true }).fill("12");
    await editor.getByRole("button", { name: /^Access\b/ }).click();
    await editor.getByRole("switch", { name: "Protect with Access" }).click();
    await editor
      .getByRole("button", { name: "Continue to Access review" })
      .click();
    const protectedEditor = page.getByRole("dialog", {
      name: "Protect a new hostname",
    });
    await expect(protectedEditor.getByLabel("New hostname")).toHaveValue(
      "new-protected.example.com",
    );
    await protectedEditor
      .getByRole("combobox", { name: "Reusable Allow policy" })
      .click();
    await page.getByRole("option", { name: "Staff team" }).click();
    await protectedEditor
      .getByRole("button", { name: "Preview protection" })
      .click();
    await expect(
      protectedEditor.getByText(/Includes the reviewed profile defaults/),
    ).toBeVisible();
    assert.deepEqual(
      requests.find(([path]) => path === "/api/access/preview")?.[1],
      {
        hostname: "new-protected.example.com",
        service: "https://fixture:8443",
        policyId: "staff",
        originOptions: { tlsTimeout: 12, http2Origin: false },
      },
    );
    assert.equal(
      requests.some(
        ([path]) => path === "/api/rules" || path === "/api/access/apply",
      ),
      false,
    );
    await capture("new-protected-origin-review");
    assert.deepEqual(errors, []);
    console.log(
      width +
        " " +
        mode +
        ": mixed bulk review/apply, exclude, exact public confirmation, unpublish review, profile default and Axe passed.",
    );
    await context.close();
  }
} finally {
  await browser.close();
}
