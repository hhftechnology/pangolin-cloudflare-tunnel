import { readFileSync, readdirSync } from "node:fs";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { App } from "../src/App";
import { PlanView } from "../src/Activity";
import type { Session, State } from "../src/api";
import { environmentProfile, host, state as fixture } from "./fixtures";

type Call = {
  path: string;
  method: string;
  body?: unknown;
  csrf?: string;
  signal?: AbortSignal;
};

function setup({
  session = {
    authenticated: true,
    authMode: "password",
    csrfToken: "csrf-test",
    version: "2.0.0-test",
  } as Session,
  state = fixture(),
  respond,
}: {
  session?: Session;
  state?: State;
  respond?: (call: Call) => Response | Promise<Response> | undefined;
} = {}) {
  const calls: Call[] = [];
  const fetcher = vi.fn(async (path: string, init: RequestInit) => {
    const headers = (init.headers ?? {}) as Record<string, string>;
    const call: Call = {
      path: path.replace(/^\/api/, ""),
      method: init.method ?? "GET",
      body: init.body ? JSON.parse(String(init.body)) : undefined,
      csrf: headers["X-CSRF-Token"],
      ...(init.signal && { signal: init.signal }),
    };
    calls.push(call);
    const custom = await respond?.(call);
    if (custom) return custom;
    if (call.path === "/session") return Response.json(session);
    if (call.path === "/profiles")
      return Response.json({ enabled: false, profiles: [environmentProfile] });
    if (call.path === "/state") return Response.json(state);
    if (call.path === "/sync")
      return Response.json({ ...state.history![0], result: "success" });
    if (call.path === "/pause") return Response.json(call.body);
    if (call.path === "/plan")
      return Response.json({
        hosts: [],
        ingressChanged: true,
        ingressAdded: ["new.example.com"],
        ingressRemoved: [],
        ingressKept: ["ssh.example.com"],
        dns: [
          {
            action: "create",
            zoneId: "zone-example-com",
            name: "new.example.com",
          },
        ],
        warnings: [],
      });
    if (call.method === "DELETE") return new Response(null, { status: 204 });
    return Response.json(call.body ?? {});
  });
  vi.stubGlobal("fetch", fetcher);
  render(<App />);
  const writes = () => calls.filter((c) => c.method !== "GET");
  return { calls, writes };
}

beforeEach(() => {
  history.replaceState(null, "", "/");
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
});
afterEach(() => vi.unstubAllGlobals());

it("signs in with the dashboard password and keeps the token out of storage", async () => {
  let signedIn = false;
  const { writes } = setup({
    session: {
      authenticated: false,
      authMode: "password",
      version: "2.0.0-test",
    },
    respond: (c) => {
      if (c.path === "/login") {
        const ok =
          (c.body as { password: string }).password === "correct horse battery";
        if (!ok)
          return Response.json({ error: "Wrong password." }, { status: 401 });
        signedIn = true;
        return Response.json({
          authenticated: true,
          authMode: "password",
          csrfToken: "fresh",
          version: "2",
        });
      }
    },
  });
  const user = userEvent.setup();
  await user.type(await screen.findByLabelText("Password"), "nope");
  await user.click(screen.getByRole("button", { name: "Sign in" }));
  expect(await screen.findByText("Wrong password.")).toBeDefined();
  await user.clear(screen.getByLabelText("Password"));
  await user.type(screen.getByLabelText("Password"), "correct horse battery");
  await user.click(screen.getByRole("button", { name: "Sign in" }));
  expect(
    await screen.findByRole("heading", { name: "Dashboard", level: 1 }),
  ).toBeDefined();
  expect(signedIn).toBe(true);
  expect(writes().map((c) => c.path)).toEqual(["/login", "/login"]);
  expect(JSON.stringify(localStorage)).not.toContain("fresh");
});

it("shows tunnel health, totals and recent changes on the dashboard", async () => {
  setup();
  const summary = await screen.findByRole("region", { name: "Summary" });
  expect(within(summary).getByText("6")).toBeDefined();
  const health = screen.getByRole("region", { name: "Health" });
  expect(within(health).getByText("FRA08, AMS01")).toBeDefined();
  const recent = screen.getByRole("region", { name: "Recent changes" });
  expect(within(recent).getByText("Applied")).toBeDefined();
  expect(within(recent).getByText("Routers changed")).toBeDefined();
  expect(
    within(recent).getByText(/2 changes · 5 hostnames published/),
  ).toBeDefined();
  expect(screen.getByText("2.0.0-test", { exact: false })).toBeDefined();
});

it("warns when the router source cannot be read and keeps Cloudflare untouched", async () => {
  const s = fixture();
  s.status.lastPollError = "Pangolin answered 503";
  setup({ state: s });
  expect(await screen.findByText(/Pangolin answered 503/)).toBeDefined();
});

it("filters and searches hostnames", async () => {
  history.replaceState(null, "", "/#Services");
  setup();
  const user = userEvent.setup();
  const list = await screen.findByRole("region", { name: "Hostnames" });
  expect(within(list).getAllByTestId("hostname-row")).toHaveLength(6);
  await user.click(screen.getByRole("radio", { name: "Needs attention" }));
  expect(
    within(list)
      .getAllByTestId("hostname-row")
      .map((li) => within(li).getByTestId("hostname").textContent),
  ).toEqual(["git.example.net", "nas.example.com"]);
  await user.click(screen.getByRole("radio", { name: "All" }));
  await user.type(
    screen.getByRole("searchbox", { name: "Search hostnames" }),
    "nothing-matches",
  );
  expect(within(list).getByText("No hostnames match.")).toBeDefined();
});

it("turns a discovered hostname off and keeps the TLS default when unchanged", async () => {
  history.replaceState(null, "", "/#Services");
  const { writes } = setup();
  const user = userEvent.setup();
  await user.click(
    await screen.findByRole("button", { name: "Edit grafana.example.com" }),
  );
  const dialog = await screen.findByRole("dialog");
  await user.click(
    within(dialog).getByRole("checkbox", {
      name: "Publish through the tunnel",
    }),
  );
  await user.click(within(dialog).getByRole("button", { name: "Save" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(writes()).toEqual([
    {
      path: "/hosts/grafana.example.com",
      method: "PUT",
      body: { disabled: true, noTLSVerify: null, http2Origin: false },
      csrf: "csrf-test",
    },
  ]);
});

it("resets a customised hostname to its defaults", async () => {
  history.replaceState(null, "", "/#Services");
  const { writes } = setup();
  const user = userEvent.setup();
  await user.click(
    await screen.findByRole("button", { name: "Edit vault.example.com" }),
  );
  await user.click(
    within(await screen.findByRole("dialog")).getByRole("button", {
      name: "Use defaults",
    }),
  );
  await waitFor(() => expect(writes()).toHaveLength(1));
  expect(writes()[0]).toMatchObject({
    path: "/hosts/vault.example.com",
    method: "DELETE",
    csrf: "csrf-test",
  });
});

it("adds a hostname by hand and shows the server's validation error", async () => {
  history.replaceState(null, "", "/#Services");
  let attempts = 0;
  const { writes } = setup({
    respond: (c) => {
      if (c.path === "/rules" && c.method === "POST" && attempts++ === 0)
        return Response.json(
          { error: "An external route already covers nas.example.com." },
          { status: 400 },
        );
    },
  });
  const user = userEvent.setup();
  await user.click(
    (await screen.findAllByRole("button", { name: "Add hostname" }))[0]!,
  );
  const dialog = await screen.findByRole("dialog");
  await user.type(within(dialog).getByLabelText("Subdomain (optional)"), "nas");
  await user.type(
    within(dialog).getByLabelText("Service URL"),
    "http://192.168.1.10:5000",
  );
  await user.click(
    within(dialog).getByRole("button", { name: "Add hostname" }),
  );
  expect(
    await within(dialog).findByText(
      "An external route already covers nas.example.com.",
    ),
  ).toBeDefined();
  await user.clear(within(dialog).getByLabelText("Subdomain (optional)"));
  await user.type(
    within(dialog).getByLabelText("Subdomain (optional)"),
    "files",
  );
  await user.click(
    within(dialog).getByRole("button", { name: "Add hostname" }),
  );
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(writes()[1]).toEqual({
    path: "/rules",
    method: "POST",
    body: {
      hostname: "files.example.com",
      service: "http://192.168.1.10:5000",
      noTLSVerify: false,
      http2Origin: false,
      disabled: false,
    },
    csrf: "csrf-test",
  });
});

it("removes a manual hostname only after confirmation", async () => {
  history.replaceState(null, "", "/#Services");
  const { writes } = setup();
  const user = userEvent.setup();
  await user.click(
    await screen.findByRole("button", { name: "Remove nas.example.com" }),
  );
  const dialog = await screen.findByRole("alertdialog");
  await waitFor(() =>
    expect(document.activeElement).toBe(
      within(dialog).getByRole("button", { name: "Cancel" }),
    ),
  );
  await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(writes()).toEqual([]);
  await user.click(
    screen.getByRole("button", { name: "Remove nas.example.com" }),
  );
  await user.click(
    within(await screen.findByRole("alertdialog")).getByRole("button", {
      name: "Remove nas.example.com",
    }),
  );
  await waitFor(() => expect(writes()).toHaveLength(1));
  expect(writes()[0]).toMatchObject({ path: "/rules/rule1", method: "DELETE" });
});

it("pauses, syncs and previews changes from the header", async () => {
  history.replaceState(null, "", "/#Activity");
  const { writes } = setup();
  const user = userEvent.setup();
  const pause = await screen.findByRole("button", { name: "Pause" });
  await waitFor(() =>
    expect((pause as HTMLButtonElement).disabled).toBe(false),
  );
  await user.click(pause);
  expect(
    await screen.findByText(/Syncing paused\. Cloudflare stays as it is/),
  ).toBeDefined();
  await user.click(screen.getByRole("button", { name: "Sync now" }));
  expect(await screen.findByText("Sync finished.")).toBeDefined();
  expect(writes().map((c) => [c.method, c.path, c.csrf])).toEqual([
    ["PUT", "/pause", "csrf-test"],
    ["POST", "/sync", "csrf-test"],
  ]);
  await user.click(screen.getByRole("button", { name: "Preview changes" }));
  const dialog = await screen.findByRole("complementary", {
    name: "Pending changes",
  });
  expect(
    (await within(dialog).findAllByText("new.example.com")).length,
  ).toBeGreaterThan(0);
  expect(
    within(dialog).getByText(/Routes added outside this service stay/),
  ).toBeDefined();
  expect(within(dialog).getByText("ssh.example.com")).toBeDefined();
});

it("disables sync while paused and hides sign-out without a password", async () => {
  const s = fixture();
  s.status.paused = true;
  setup({
    state: s,
    session: {
      authenticated: true,
      authMode: "none",
      csrfToken: "c",
      version: "2",
    },
  });
  expect(await screen.findByText("Syncing paused")).toBeDefined();
  expect(
    (screen.getByRole("button", { name: "Sync now" }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
  expect(screen.queryByRole("button", { name: "Sign out" })).toBeNull();
});

it("returns to sign-in when the session expires", async () => {
  let expired = false;
  setup({
    respond: (c) =>
      expired && c.path === "/state"
        ? Response.json({ error: "Sign in again." }, { status: 401 })
        : undefined,
  });
  const user = userEvent.setup();
  await screen.findByRole("heading", { name: "Dashboard", level: 1 });
  expired = true;
  await user.click(screen.getByRole("button", { name: "Refresh" }));
  expect(await screen.findByRole("heading", { name: "Sign in" })).toBeDefined();
});

it("lists configuration without secrets", async () => {
  history.replaceState(null, "", "/#Settings");
  setup();
  expect(await screen.findByText("CLOUDFLARE_ACCOUNT_ID")).toBeDefined();
  expect(document.body.textContent).not.toMatch(
    /CLOUDFLARE_API_TOKEN|DASHBOARD_PASSWORD=/,
  );
});

it("follows the YADS golden rules: semantic tokens only, no raw colors or theme overrides", () => {
  const css = readFileSync("src/layout.css", "utf8");
  expect(css).not.toMatch(
    /#[a-f0-9]{3,8}\b|(?:oklch|hsl|rgb)a?\(|--[\w-]+\s*:|\.dark\b|@theme|:root|var\(--color-/i,
  );
  expect(css).not.toMatch(/prefers-reduced-motion/);
  const themeCSS = readFileSync("yads/styles/theme.css", "utf8");
  for (const [, token] of css.matchAll(/var\((--[\w-]+)/g)) {
    expect(themeCSS, token).toContain(token + ":");
  }
  for (const [property] of css.matchAll(
    /(?:gap|padding|margin)[\w-]*:[^;]+rem[^;]*;/g,
  )) {
    for (const [, number] of property.matchAll(/(\d+(?:\.\d+)?)rem/g)) {
      expect(Number(number) * 4, property).toBe(Math.round(Number(number) * 4));
    }
  }
  const shell = readFileSync("src/App.tsx", "utf8");
  for (const name of [
    "AppShell",
    "SideNav",
    "MobileNav",
    "TopBar",
    "NavItem",
  ]) {
    expect(shell).toMatch(new RegExp("<" + name + "\\b"));
  }
  expect(css).not.toMatch(/aside nav|rail-toggle|rail-head/);

  for (const file of readdirSync("src").filter((f) => f.endsWith(".tsx"))) {
    const source = readFileSync("src/" + file, "utf8");
    expect(source, file).not.toMatch(/\bdark:|style=\{\{|#[a-f0-9]{6}\b/i);
    expect(source, file).not.toMatch(
      /\b(?:bg|text|border|ring|fill|stroke)-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-\d{2,3}\b/,
    );
  }
  const theme = readFileSync("yads/styles/theme.css", "utf8");
  expect(theme).toMatch(/prefers-reduced-motion/);
  expect(theme).toContain("@theme");
});

it("stays signed in and says so when signing out fails", async () => {
  let fail = true;
  setup({
    respond: (c) =>
      c.path === "/logout" && fail
        ? Response.json(
            { error: "The service is restarting." },
            { status: 503 },
          )
        : undefined,
  });
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "Sign out" }));
  expect(
    await screen.findByText(
      /You are still signed in\. The service is restarting\./,
    ),
  ).toBeDefined();
  expect(
    screen.getByRole("heading", { name: "Dashboard", level: 1 }),
  ).toBeDefined();
  fail = false;
  await user.click(screen.getByRole("button", { name: "Sign out" }));
  expect(await screen.findByRole("heading", { name: "Sign in" })).toBeDefined();
});

it("shows a failed reset and runs it once however often it is clicked", async () => {
  history.replaceState(null, "", "/#Services");
  let release!: () => void;
  const { writes } = setup({
    respond: (c) =>
      c.method === "DELETE"
        ? new Promise<Response>((done) => {
            release = () =>
              done(
                Response.json(
                  { error: "Cloudflare refused." },
                  { status: 502 },
                ),
              );
          })
        : undefined,
  });
  const user = userEvent.setup();
  await user.click(
    await screen.findByRole("button", { name: "Edit vault.example.com" }),
  );
  const dialog = await screen.findByRole("dialog");
  const reset = within(dialog).getByRole("button", { name: "Use defaults" });
  await user.click(reset);
  await user.click(reset);
  expect((reset as HTMLButtonElement).disabled).toBe(true);
  expect(
    (
      within(dialog).getByRole("button", {
        name: "Working…",
      }) as HTMLButtonElement
    ).disabled,
  ).toBe(true);
  release();
  expect(await within(dialog).findByText("Cloudflare refused.")).toBeDefined();
  expect(screen.getByRole("dialog")).toBeDefined();
  expect(writes()).toHaveLength(1);
});

it("never says Cloudflare matched after a failed or held run", async () => {
  history.replaceState(null, "", "/#Activity");
  const s = fixture();
  const base = s.history![1]!;
  s.history = [
    {
      ...base,
      id: "f",
      result: "failed",
      error: "Cloudflare API error 500",
      operations: null,
    },
    {
      ...base,
      id: "h",
      result: "held",
      error: "Holding back: 4 of 5 hostnames (80%) would be removed.",
      operations: [],
    },
    { ...base, id: "u", result: "unchanged", operations: null },
  ];
  setup({ state: s });
  const runs = await screen.findAllByText(
    /Nothing was changed|already matched/,
  );
  expect(runs.map((r) => r.textContent)).toEqual([
    "The sync stopped before it could change Cloudflare. Nothing was changed.",
    "Nothing was changed. Use Sync now to apply it anyway.",
    "Cloudflare already matched. 4 hostnames published.",
  ]);
  expect(screen.getAllByText("Held back").length).toBeGreaterThan(0);
});

it("shows a hostname as live only once Cloudflare has its route", async () => {
  history.replaceState(null, "", "/#Services");
  const s = fixture();
  s.status.hosts = [
    host({ hostname: "new.example.com", route: "pending", dns: "create" }),
    host({ hostname: "broken.example.com", route: "failed" }),
    host({
      hostname: "old.example.com",
      status: "removing",
      route: "removing",
      reason: "Syncing is paused",
    }),
    host({ hostname: "mixed.example.com", protectedPartly: true }),
    host({ hostname: "badger.example.com", protected: true }),
  ];
  setup({ state: s });
  const list = await screen.findByRole("region", { name: "Hostnames" });
  const row = (name: string) =>
    within(list).getByText(name).closest("tr") as HTMLElement;
  expect(
    within(row("new.example.com")).getByText("Waiting to publish"),
  ).toBeDefined();
  expect(
    within(row("broken.example.com")).getByText("Not applied"),
  ).toBeDefined();
  expect(within(row("old.example.com")).getByText("Removing")).toBeDefined();
  expect(
    within(row("mixed.example.com")).getByText("Partial middleware"),
  ).toBeDefined();
  expect(
    within(row("badger.example.com")).getByText("Pangolin middleware"),
  ).toBeDefined();
  expect(within(list).queryByText(/Pangolin auth/)).toBeNull();
  expect(
    screen.getByText(/cannot confirm that sign-in is required/),
  ).toBeDefined();
  await userEvent
    .setup()
    .click(screen.getByRole("radio", { name: "Needs attention" }));
  expect(within(list).getAllByTestId("hostname-row")).toHaveLength(1);
  await userEvent
    .setup()
    .click(screen.getByRole("link", { name: "Dashboard" }));
  expect(
    await screen.findByRole("meter", { name: "2 of 5 hostnames published" }),
  ).toBeDefined();
});

it("says when syncs only record what they would do", async () => {
  const s = fixture();
  s.settings.dryRun = true;
  s.settings.maxRemovePercent = 0;
  setup({ state: s });
  expect(await screen.findByText("Dry run is active")).toBeDefined();
  await userEvent.setup().click(screen.getByRole("link", { name: "Settings" }));
  expect(await screen.findByText("DRY_RUN")).toBeDefined();
  expect(screen.getByText("SYNC_MAX_REMOVE_PERCENT")).toBeDefined();
  expect(screen.getByText("Off")).toBeDefined();
});

it("aborts a pending preview and never shows its late answer over Services", async () => {
  history.replaceState(null, "", "/#Activity");
  let release: ((response: Response) => void) | undefined;
  const { calls } = setup({
    respond: (c) =>
      c.path === "/plan"
        ? new Promise<Response>((resolve) => {
            release = resolve;
          })
        : undefined,
  });
  const user = userEvent.setup();
  await user.click(
    await screen.findByRole("button", { name: "Preview changes" }),
  );
  expect(
    within(
      screen.getByRole("complementary", { name: "Pending changes" }),
    ).getByText("Checking pending changes…"),
  ).toBeDefined();
  const pending = calls.find((c) => c.path === "/plan")?.signal;
  expect(pending?.aborted).toBe(false);
  await user.click(screen.getByRole("link", { name: "Services" }));
  expect(pending?.aborted).toBe(true);
  await act(async () => {
    release?.(Response.json({ ingressChanged: false, dns: [] }));
  });
  expect(
    screen.getByRole("heading", { name: "Services", level: 1 }),
  ).toBeDefined();
  expect(screen.queryByRole("dialog")).toBeNull();
});

it("does not send blank required fields to the API", async () => {
  const { writes } = setup({
    session: { authenticated: false, authMode: "password", version: "2" },
  });
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "Sign in" }));
  expect(
    (screen.getByLabelText("Password") as HTMLInputElement).validity
      .valueMissing,
  ).toBe(true);
  expect(writes()).toEqual([]);
});

it("does not send a blank hostname or target from the manual route form", async () => {
  history.replaceState(null, "", "/#Services");
  const { writes } = setup();
  const user = userEvent.setup();
  await user.click(
    (await screen.findAllByRole("button", { name: "Add hostname" }))[0]!,
  );
  const form = within(await screen.findByRole("dialog"));
  const submit = form.getByRole("button", { name: "Add hostname" });
  await user.click(submit);
  expect(writes()).toEqual([]);
  expect(form.getByTestId("hostname-preview").textContent).toBe("example.com");
  await user.click(submit);
  expect(writes()).toEqual([]);
  expect(
    (form.getByLabelText("Service URL") as HTMLInputElement).validity
      .valueMissing,
  ).toBe(true);
});

it("keeps an in-memory theme when site storage is blocked", async () => {
  const blocked = () => {
    throw new DOMException("Blocked", "SecurityError");
  };
  const read = vi
    .spyOn(Storage.prototype, "getItem")
    .mockImplementation(blocked);
  const write = vi
    .spyOn(Storage.prototype, "setItem")
    .mockImplementation(blocked);
  try {
    setup();
    const user = userEvent.setup();
    await user.click(
      await screen.findByRole("button", { name: "Switch to light mode" }),
    );
    expect(document.documentElement.classList.contains("dark")).toBe(false);
    await user.click(
      screen.getByRole("button", { name: "Switch to dark mode" }),
    );
    expect(document.documentElement.classList.contains("dark")).toBe(true);
  } finally {
    read.mockRestore();
    write.mockRestore();
  }
});

it("reviews Access before applying a new hostname and reuses an existing policy", async () => {
  history.replaceState(null, "", "/#Services");
  const state = fixture();
  state.settings.accessSetup = true;
  const { writes } = setup({
    state,
    respond(c) {
      if (c.path === "/access/policies")
        return Response.json([{ id: "staff-policy", name: "Staff only" }]);
      if (c.path === "/access/preview")
        return Response.json({
          id: "preview-1",
          hostname: "private.example.com",
          service: "http://fixture:8080",
          policy: "Staff only",
          expires: "2026-12-15T03:00:00Z",
        });
      if (c.path === "/access/apply")
        return Response.json({
          hostname: "private.example.com",
          status: "access_and_publication_verified",
        });
    },
  });
  const user = userEvent.setup();
  await user.click(
    await screen.findByRole("button", { name: "Add protected hostname" }),
  );
  await user.type(
    await screen.findByLabelText("New hostname"),
    "private.example.com",
  );
  await user.type(
    screen.getByLabelText("HTTP(S) origin"),
    "http://fixture:8080",
  );
  await user.click(
    screen.getByRole("combobox", { name: "Reusable Allow policy" }),
  );
  await user.click(await screen.findByRole("option", { name: "Staff only" }));
  expect(writes()).toEqual([]);
  await user.click(screen.getByRole("button", { name: "Preview protection" }));
  expect(
    await screen.findByRole("button", {
      name: "Create Access app and publish",
    }),
  ).toBeDefined();
  expect(writes().map(({ path }) => path)).toEqual(["/access/preview"]);
  await user.click(
    screen.getByRole("button", { name: "Create Access app and publish" }),
  );
  await waitFor(() => {
    expect(
      writes().map(({ path, body, csrf }) => ({ path, body, csrf })),
    ).toEqual([
      {
        path: "/access/preview",
        body: {
          hostname: "private.example.com",
          service: "http://fixture:8080",
          policyId: "staff-policy",
        },
        csrf: "csrf-test",
      },
      {
        path: "/access/apply",
        body: { reviewId: "preview-1", confirm: true },
        csrf: "csrf-test",
      },
    ]);
  });
});

it.each(["apply", "preview"] as const)(
  "isolates late Access %s completion from a replacement editor",
  async (stage) => {
    history.replaceState(null, "", "/#Services");
    const state = fixture();
    state.settings.accessSetup = true;
    let finish: ((response: Response) => void) | undefined;
    const plan = {
      id: "preview-1",
      hostname: "private.example.com",
      service: "http://fixture:8080",
      policy: "Staff only",
      expires: "2026-12-15T03:00:00Z",
    };
    const { calls } = setup({
      state,
      respond(c) {
        if (c.path === "/access/policies")
          return Response.json([{ id: "staff-policy", name: "Staff only" }]);
        if (c.path === "/access/" + stage)
          return new Promise<Response>((resolve) => {
            finish = resolve;
          });
        if (c.path === "/access/preview") return Response.json(plan);
      },
    });
    const user = userEvent.setup();
    await user.click(
      await screen.findByRole("button", { name: "Add protected hostname" }),
    );
    await user.type(
      await screen.findByLabelText("New hostname"),
      plan.hostname,
    );
    await user.type(screen.getByLabelText("HTTP(S) origin"), plan.service);
    await user.click(
      screen.getByRole("combobox", { name: "Reusable Allow policy" }),
    );
    await user.click(await screen.findByRole("option", { name: plan.policy }));
    await user.click(
      screen.getByRole("button", { name: "Preview protection" }),
    );
    if (stage === "apply") {
      await user.click(
        await screen.findByRole("button", {
          name: "Create Access app and publish",
        }),
      );
    }
    await waitFor(() => expect(finish).toBeTypeOf("function"));
    const pending = calls.findLast((call) => call.path === "/access/" + stage);
    expect(pending).toBeDefined();
    if (stage === "preview") expect(pending?.signal?.aborted).toBe(false);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    if (stage === "preview") expect(pending?.signal?.aborted).toBe(true);
    else expect(pending?.signal).toBeUndefined();

    await user.click(
      screen.getAllByRole("button", { name: /^Add hostname$/ })[0]!,
    );
    const editor = await screen.findByRole("dialog");
    const hostname = within(editor).getByLabelText("Subdomain (optional)");
    await user.type(hostname, "unsaved");
    await act(async () => {
      finish?.(
        Response.json(
          stage === "preview"
            ? plan
            : {
                hostname: plan.hostname,
                status: "access_and_publication_verified",
              },
        ),
      );
    });
    expect(screen.getByRole("dialog")).toBe(editor);
    expect((hostname as HTMLInputElement).value).toBe("unsaved");
  },
);

it("shows an Access verification issue without counting the host as published", async () => {
  history.replaceState(null, "", "/#Services");
  const state = fixture();
  state.status.hosts = [
    host({
      hostname: "managed.example.com",
      accessManaged: true,
      accessVerified: false,
      accessIssue: "Cloudflare verification is unavailable.",
    }),
  ];
  setup({ state });
  const user = userEvent.setup();
  expect(await screen.findByText("Access unverified")).toBeDefined();
  expect(
    screen.getByText("Cloudflare verification is unavailable."),
  ).toBeDefined();
  await user.click(screen.getByRole("radio", { name: "Published" }));
  expect(screen.queryByText("managed.example.com")).toBeNull();
  await user.click(screen.getByRole("radio", { name: "Needs attention" }));
  expect(screen.getByText("managed.example.com")).toBeDefined();
});

it("shows a cached manager release without changing a deployment", async () => {
  const release = {
    version: "2.10.0",
    url: "https://github.com/hhftechnology/pangolin-cloudflare-tunnel/releases/tag/v2.10.0",
  };
  const { calls, writes } = setup({
    respond(c) {
      if (c.path === "/updates") return Response.json({ manager: release });
    },
  });
  const user = userEvent.setup();
  const link = await screen.findByRole("link", { name: /View release notes/ });
  expect(link.getAttribute("href")).toBe(release.url);
  expect(link.getAttribute("rel")).toBe("noopener noreferrer");
  expect(screen.getByText("Manager update available: 2.10.0")).toBeDefined();
  await user.click(
    screen.getByRole("button", { name: "Dismiss manager update" }),
  );
  expect(screen.queryByText("Manager update available: 2.10.0")).toBeNull();
  await user.click(screen.getByRole("link", { name: "Settings" }));
  expect(
    await screen.findByRole("heading", { name: "Settings", level: 1 }),
  ).toBeDefined();
  expect(calls.filter((c) => c.path === "/updates")).toHaveLength(1);
  expect(writes()).toEqual([]);
});

it("lets a profile-only installation recover from a catalogue error without unscoped state requests", async () => {
  let reads = 0;
  const { calls } = setup({
    respond: (c) => {
      if (c.path !== "/profiles") return undefined;
      return reads++ === 0
        ? Response.json(
            { error: "Tunnel profiles unavailable." },
            { status: 503 },
          )
        : Response.json({ enabled: true, profiles: [] });
    },
  });
  const user = userEvent.setup();
  expect(await screen.findByText("Tunnel profiles unavailable.")).toBeDefined();
  await user.click(
    screen.getByRole("button", { name: "Retry loading tunnels" }),
  );
  expect(await screen.findByText("No tunnel profiles")).toBeDefined();
  await user.click(screen.getByRole("link", { name: "Open tunnel settings" }));
  expect(
    await screen.findByRole("button", { name: "Add tunnel profile" }),
  ).toBeDefined();
  expect(calls.filter((c) => c.path === "/state")).toHaveLength(0);
});

it("accepts a write-only Analytics Read token while a profile is active", async () => {
  history.replaceState(null, "", "/#Settings");
  const profile = {
    ...environmentProfile,
    id: "analytics-profile",
    label: "Analytics profile",
    active: true,
    legacy: false,
    hasAnalyticsToken: true,
  };
  const { writes } = setup({
    respond: (c) =>
      c.path === "/profiles"
        ? Response.json({ enabled: true, profiles: [profile] })
        : undefined,
  });
  const user = userEvent.setup();
  const card = await screen.findByRole("article");
  expect(within(card).getByText("Analytics token (read-only)")).toBeDefined();
  await user.click(within(card).getByRole("button", { name: "Edit" }));
  const dialog = await screen.findByRole("dialog");
  const field = within(dialog).getByLabelText("Analytics token (read-only)");
  expect(field.getAttribute("type")).toBe("password");
  expect(field.getAttribute("value")).toBeNull();
  expect(
    within(dialog).queryByLabelText("Replacement tunnel/DNS API token"),
  ).toBeNull();
  // Deliberately synthetic credential; this never leaves the browser fixture.
  const token = "example-analytics-replacement";
  await user.type(field, token);
  await user.click(
    within(dialog).getByRole("button", { name: "Save changes" }),
  );
  await waitFor(() =>
    expect(writes()).toEqual([
      expect.objectContaining({
        path: "/profiles/analytics-profile",
        method: "PUT",
        body: { label: "Analytics profile", analyticsToken: token },
      }),
    ]),
  );
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(document.body.textContent).not.toContain(token);
  expect(JSON.stringify(localStorage)).not.toContain(token);
});

it("uses one preview warning and does not claim an unverified plan already matches", () => {
  render(
    <PlanView
      plan={{
        hosts: [],
        ingressChanged: false,
        ingressAdded: [],
        ingressRemoved: [],
        dns: [],
        warnings: [
          "An existing path must be kept.",
          "An existing path must be kept.",
        ],
        unreadableZones: ["example.com"],
        ingressHeld: ["app.example.com"],
      }}
    />,
  );
  expect(screen.getAllByText("Preview has warnings")).toHaveLength(1);
  expect(screen.getAllByText("An existing path must be kept.")).toHaveLength(1);
  expect(screen.queryByText(/Cloudflare already matches/)).toBeNull();
});

it("keeps the Cloudflare hostname sections and options in the published application order", async () => {
  history.replaceState(null, "", "/#Services");
  const { writes } = setup();
  const user = userEvent.setup();
  await user.click(
    (await screen.findAllByRole("button", { name: "Add hostname" }))[0]!,
  );
  const dialog = within(await screen.findByRole("dialog"));
  await user.type(dialog.getByLabelText("Subdomain (optional)"), "clinic");
  expect(dialog.getByTestId("hostname-preview").textContent).toBe(
    "clinic.example.com",
  );

  const path = dialog.getByLabelText("Path (optional)");
  const service = dialog.getByLabelText("Service URL");
  expect(
    path.compareDocumentPosition(service) & Node.DOCUMENT_POSITION_FOLLOWING,
  ).toBeTruthy();
  await user.type(path, "^/blog");
  await user.type(service, "https://app:8443");

  const sections = ["HTTP", "TLS", "Connection", "Access"];
  const buttons = dialog
    .getAllByRole("button")
    .filter((button) =>
      sections.includes(button.getAttribute("data-origin-section") ?? ""),
    );
  expect(
    buttons.map((button) => button.getAttribute("data-origin-section")),
  ).toEqual(sections);
  for (const button of buttons) await user.click(button);

  const fields = [
    dialog.getByLabelText("HTTP Host Header"),
    dialog.getByRole("checkbox", { name: "Disable chunked encoding" }),
    dialog.getByLabelText("Origin Server Name"),
    dialog.getByLabelText("CA Pool"),
    dialog.getByLabelText("TLS Timeout"),
    dialog.getByRole("checkbox", {
      name: "Disable TLS certificate verification",
    }),
    dialog.getByRole("checkbox", { name: "Match SNI to host" }),
    dialog.getByRole("checkbox", { name: "Use HTTP/2 to origin" }),
    dialog.getByLabelText("Connect Timeout"),
    dialog.getByLabelText("Keep-Alive Timeout"),
    dialog.getByLabelText("Keep-Alive Connections"),
    dialog.getByLabelText("TCP Keep-Alive Interval"),
    dialog.getByRole("combobox", { name: "Proxy Type" }),
    dialog.getByRole("checkbox", { name: "Disable Happy Eyeballs" }),
  ];
  for (let i = 1; i < fields.length; i++) {
    expect(
      fields[i - 1]!.compareDocumentPosition(fields[i]!) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  }
  await user.type(
    dialog.getByLabelText("HTTP Host Header"),
    "clinic.example.com",
  );
  await user.type(dialog.getByLabelText("CA Pool"), "/etc/cloudflared/ca.pem");
  await user.type(dialog.getByLabelText("TLS Timeout"), "20");
  await user.click(
    dialog.getByRole("checkbox", {
      name: "Disable TLS certificate verification",
    }),
  );
  expect(
    dialog.getByText("The connector will not verify the origin certificate"),
  ).toBeDefined();
  await user.click(
    dialog.getByRole("checkbox", {
      name: "Disable TLS certificate verification",
    }),
  );
  await user.type(dialog.getByLabelText("Keep-Alive Connections"), "0");
  await user.click(dialog.getByRole("button", { name: "Add hostname" }));
  await waitFor(() => expect(writes()).toHaveLength(1));
  expect(writes()[0]?.body).toEqual({
    hostname: "clinic.example.com",
    path: "^/blog",
    service: "https://app:8443",
    noTLSVerify: false,
    http2Origin: false,
    disabled: false,
    originOptions: {
      httpHostHeader: "clinic.example.com",
      caPool: "/etc/cloudflared/ca.pem",
      tlsTimeout: 20,
      keepAliveConnections: 0,
      noTLSVerify: false,
    },
  });
}, 15000);

it("saves hostname defaults as a profile-scoped setting without publishing", async () => {
  history.replaceState(null, "", "/#Settings");
  const { writes } = setup();
  const user = userEvent.setup();
  const defaults = within(
    await screen.findByRole("region", { name: "Default hostname options" }),
  );
  await user.click(
    await defaults.findByRole("button", { name: "Edit hostname defaults" }),
  );
  await user.click(defaults.getByRole("button", { name: /^Connection/ }));
  await user.type(defaults.getByLabelText("Connect Timeout"), "45");
  await user.click(
    defaults.getByRole("button", { name: "Save hostname defaults" }),
  );
  await waitFor(() => expect(writes()).toHaveLength(1));
  expect(writes()[0]).toMatchObject({
    path: "/hostname-defaults",
    method: "PUT",
    body: { originOptions: { connectTimeout: 45 } },
  });
  expect(
    await defaults.findByText("Customized for this profile"),
  ).toBeDefined();
});

it("redirects a protected draft into Access review without issuing an ordinary publish", async () => {
  history.replaceState(null, "", "/#Services");
  const state = fixture();
  state.settings.accessSetup = true;
  const { writes } = setup({
    state,
    respond: (c) =>
      c.path === "/access/policies"
        ? Response.json([{ id: "policy1", name: "Approved members" }])
        : undefined,
  });
  const user = userEvent.setup();
  await user.click(
    (
      await screen.findAllByRole("button", {
        name: /^Add hostname$/,
      })
    )[0]!,
  );
  const draft = within(await screen.findByRole("dialog"));
  await user.type(draft.getByLabelText("Subdomain (optional)"), "clinic");
  await user.type(draft.getByLabelText("Service URL"), "https://app:8443");
  await user.click(draft.getByRole("button", { name: /^Access/ }));
  await user.click(
    draft.getByRole("checkbox", { name: "Protect with Access" }),
  );
  await user.click(
    draft.getByRole("button", { name: "Continue to Access review" }),
  );
  const review = within(
    await screen.findByRole("dialog", { name: "Protect a new hostname" }),
  );
  expect(
    ((await review.findByLabelText("New hostname")) as HTMLInputElement).value,
  ).toBe("clinic.example.com");
  expect(
    (review.getByLabelText("HTTP(S) origin") as HTMLInputElement).value,
  ).toBe("https://app:8443");
  expect(writes()).toEqual([]);
});

it("keeps the dashboard when a later profile reload fails, with a banner to dismiss", async () => {
  let reads = 0;
  setup({
    respond: (c) => {
      if (c.path !== "/profiles") return undefined;
      return reads++ === 0
        ? Response.json({ enabled: false, profiles: [environmentProfile] })
        : Response.json({ error: "Profile list busy." }, { status: 503 });
    },
  });
  const user = userEvent.setup();
  await screen.findByRole("button", { name: "Sync now" });
  await user.click(screen.getByRole("button", { name: "Refresh" }));
  expect(await screen.findByText("Profile list busy.")).toBeDefined();
  expect(screen.queryByText("Couldn’t load tunnel profiles")).toBeNull();
  expect(screen.getByRole("button", { name: "Sync now" })).toBeDefined();
  await user.click(
    screen.getByRole("button", { name: "Dismiss profile list error" }),
  );
  await waitFor(() =>
    expect(screen.queryByText("Profile list busy.")).toBeNull(),
  );
});

it("reloads the profile list as well as the state on Refresh", async () => {
  const { calls } = setup();
  const user = userEvent.setup();
  await screen.findByRole("button", { name: "Sync now" });
  const before = calls.filter((c) => c.path === "/profiles").length;
  await user.click(screen.getByRole("button", { name: "Refresh" }));
  await waitFor(() =>
    expect(calls.filter((c) => c.path === "/profiles").length).toBe(before + 1),
  );
});

it("tells a held sync apart from a sync that failed", async () => {
  let result = "held";
  setup({
    respond: (c) =>
      c.path === "/sync"
        ? Response.json({ ...fixture().history![0], result })
        : undefined,
  });
  const user = userEvent.setup();
  const sync = await screen.findByRole("button", { name: "Sync now" });
  await waitFor(() => expect((sync as HTMLButtonElement).disabled).toBe(false));
  await user.click(sync);
  expect(
    await screen.findByText("Removals held for review. See Activity."),
  ).toBeDefined();
  expect(screen.queryByText("Sync needs attention")).toBeNull();
  result = "partial";
  await waitFor(() => expect((sync as HTMLButtonElement).disabled).toBe(false));
  await user.click(sync);
  expect(await screen.findByText("Sync needs attention")).toBeDefined();
});

it("keeps polling with a dialog open and says when the state changed", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  try {
    history.replaceState(null, "", "/#Services");
    let reads = 0;
    const { calls } = setup({
      respond: (c) => {
        if (c.path !== "/state") return undefined;
        const s = fixture();
        if (reads++ > 0) s.status.paused = true;
        return Response.json(s);
      },
    });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    await user.click(
      (await screen.findAllByRole("button", { name: "Add hostname" }))[0]!,
    );
    const dialog = await screen.findByRole("dialog");
    const before = calls.filter((c) => c.path === "/state").length;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(6000);
    });
    expect(calls.filter((c) => c.path === "/state").length).toBeGreaterThan(
      before,
    );
    expect(
      await within(dialog).findByText(
        /The tunnel changed since you opened this/,
      ),
    ).toBeDefined();
  } finally {
    vi.useRealTimers();
  }
});

it("warns on Settings that origin certificates are not checked", async () => {
  history.replaceState(null, "", "/#Settings");
  setup();
  expect(
    await screen.findByText(/without checking its certificate/),
  ).toBeDefined();
});
