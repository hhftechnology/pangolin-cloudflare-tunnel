import { readFileSync, readdirSync } from "node:fs";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { App } from "../src/App";
import type { Session, State } from "../src/api";
import { state as fixture } from "./fixtures";

type Call = { path: string; method: string; body?: unknown; csrf?: string };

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
  respond?: (call: Call) => Response | undefined;
} = {}) {
  const calls: Call[] = [];
  const fetcher = vi.fn(async (path: string, init: RequestInit) => {
    const headers = (init.headers ?? {}) as Record<string, string>;
    const call: Call = {
      path: path.replace(/^\/api/, ""),
      method: init.method ?? "GET",
      body: init.body ? JSON.parse(String(init.body)) : undefined,
      csrf: headers["X-CSRF-Token"],
    };
    calls.push(call);
    const custom = respond?.(call);
    if (custom) return custom;
    if (call.path === "/session") return Response.json(session);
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
  expect(within(list).getAllByRole("listitem")).toHaveLength(6);
  await user.click(screen.getByRole("button", { name: "Needs attention" }));
  expect(
    within(list)
      .getAllByRole("listitem")
      .map((li) => li.querySelector(".hostname")?.textContent),
  ).toEqual(["git.example.net", "nas.example.com"]);
  await user.click(screen.getByRole("button", { name: "All" }));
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
    within(dialog).getByRole("switch", { name: "Publish through the tunnel" }),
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
          { error: "nas.example.net is not in a configured zone." },
          { status: 400 },
        );
    },
  });
  const user = userEvent.setup();
  await user.click(
    (await screen.findAllByRole("button", { name: "Add hostname" }))[0]!,
  );
  const dialog = await screen.findByRole("dialog");
  await user.type(within(dialog).getByLabelText("Hostname"), "nas.example.net");
  await user.type(
    within(dialog).getByLabelText("Service URL"),
    "http://192.168.1.10:5000",
  );
  await user.click(
    within(dialog).getByRole("button", { name: "Add hostname" }),
  );
  expect(
    await within(dialog).findByText(
      "nas.example.net is not in a configured zone.",
    ),
  ).toBeDefined();
  await user.clear(within(dialog).getByLabelText("Hostname"));
  await user.type(
    within(dialog).getByLabelText("Hostname"),
    "files.example.com",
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
  const dialog = await screen.findByRole("dialog");
  await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(writes()).toEqual([]);
  await user.click(
    screen.getByRole("button", { name: "Remove nas.example.com" }),
  );
  await user.click(
    within(await screen.findByRole("dialog")).getByRole("button", {
      name: "Remove",
    }),
  );
  await waitFor(() => expect(writes()).toHaveLength(1));
  expect(writes()[0]).toMatchObject({ path: "/rules/rule1", method: "DELETE" });
});

it("pauses, syncs and previews changes from the header", async () => {
  history.replaceState(null, "", "/#Activity");
  const { writes } = setup();
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "Pause" }));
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
  const dialog = await screen.findByRole("dialog");
  expect(within(dialog).getAllByText("new.example.com").length).toBeGreaterThan(
    0,
  );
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
  expect(css).toMatch(/prefers-reduced-motion/);
  for (const file of readdirSync("src").filter((f) => f.endsWith(".tsx"))) {
    const source = readFileSync("src/" + file, "utf8");
    expect(source, file).not.toMatch(/\bdark:|style=\{\{|#[a-f0-9]{6}\b/i);
    expect(source, file).not.toMatch(
      /\b(?:bg|text|border|ring|fill|stroke)-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-\d{2,3}\b/,
    );
  }
  const theme = readFileSync("yads/styles/theme.css", "utf8");
  expect(theme).toContain("@theme");
});
