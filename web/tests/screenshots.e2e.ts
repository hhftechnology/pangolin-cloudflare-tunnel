// Regenerates the README screenshots: pnpm build && pnpm screenshots
import { mkdirSync } from "node:fs";
import { expect, test } from "@playwright/test";
import {
  blockOtherOrigins,
  hostnames,
  open,
  resetTraefik,
  signIn,
} from "./e2e";

const shots = [
  ["01-dashboard", "Dashboard"],
  ["02-services", "Services"],
  ["04-activity", "Activity"],
  ["05-settings", "Settings"],
] as const;

for (const theme of ["dark", "light"] as const) {
  test(theme + " screenshots", async ({ page, baseURL }) => {
    const dir = "../docs/screenshots/" + theme;
    mkdirSync(dir, { recursive: true });
    await resetTraefik();
    await expect.poll(hostnames).toContain("grafana.example.com");
    await blockOtherOrigins(page, baseURL!);
    await page.addInitScript((t) => localStorage.setItem("theme", t), theme);
    await signIn(page);
    // Let the relative times settle and the rings finish animating.
    await page.waitForTimeout(800);
    for (const [file, tab] of shots) {
      await open(page, tab);
      if (tab === "Activity")
        await page.locator("details summary").first().click();
      await page.screenshot({ path: `${dir}/${file}.png`, fullPage: true });
      if (tab === "Services") {
        await page
          .getByRole("button", { name: "Edit grafana.example.com" })
          .click();
        await expect(page.getByRole("dialog")).toBeVisible();
        await page.screenshot({ path: `${dir}/03-edit-hostname.png` });
        await page.keyboard.press("Escape");
      }
    }
    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
    await page.screenshot({ path: `${dir}/06-sign-in.png` });
  });
}
