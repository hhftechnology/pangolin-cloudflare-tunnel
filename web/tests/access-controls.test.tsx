import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { render, screen, within, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { App } from "../src/App";
import type { AccessAction, AccessControls, Host } from "../src/api";
import { environmentProfile, host, state } from "./fixtures";

type AccessCall = {
  path: string;
  method: string;
  body?: unknown;
  csrf?: string;
  profile?: string;
};

const name = "library.example.com";
const other = "photos.example.org";
const policy = { id: "staff", name: "Staff team" };
const expiry = "2099-10-10T10:00:00Z";

function setup({
  hosts = [host({ hostname: name }), host({ hostname: other })],
  access = { defaultPolicyId: policy.id, hostModes: {} },
  view = "Services",
  active = true,
  together = "issue",
  failApply = false,
}: {
  hosts?: Host[];
  access?: AccessControls;
  view?: string;
  active?: boolean;
  together?: "issue" | "pass";
  failApply?: boolean;
} = {}) {
  history.replaceState(null, "", "/#" + view);
  const engine = state();
  engine.status.hosts = hosts;
  engine.settings.accessSetup = true;
  const calls: AccessCall[] = [];
  let selected: { hostname: string; issue?: string }[] = [];
  let scope = "default";
  const fetcher = vi.fn(async (url: string, init: RequestInit) => {
    const path = url.replace(/^\/api/, "");
    const headers = new Headers(init.headers);
    const method = init.method ?? "GET";
    const body: unknown = init.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({
      path,
      method,
      body,
      csrf: headers.get("X-CSRF-Token") ?? undefined,
      profile: headers.get("X-PCT-Profile") ?? undefined,
    });
    switch (path) {
      case "/session":
        return Response.json({
          authenticated: true,
          authMode: "password",
          csrfToken: "test-fixture",
          version: "test",
        });
      case "/profiles":
        return Response.json({
          enabled: false,
          profiles: [{ ...environmentProfile, active }],
        });
      case "/state":
        scope = headers.get("X-PCT-Profile") ?? "";
        return Response.json(engine);
      case "/updates":
        return Response.json({});
      case "/access/controls":
        return Response.json(access);
      case "/access/policies":
        return Response.json([policy]);
      case "/access/default": {
        const choice = body as { policyId: string };
        access = { ...access, defaultPolicyId: choice.policyId || undefined };
        return Response.json(access);
      }
      case "/access/exclusion": {
        const input = body as { hostname: string; excluded: boolean };
        const hostModes = { ...access.hostModes };
        if (input.excluded) hostModes[input.hostname] = "exclude";
        else delete hostModes[input.hostname];
        access = { ...access, hostModes };
        return Response.json(access);
      }
      case "/access/change-preview": {
        const input = body as {
          action: AccessAction;
          hostname?: string;
          hostnames?: string[];
        };
        selected = (input.hostnames ?? [input.hostname ?? ""]).map(
          (hostname, index) => ({
            hostname,
            ...(together === "issue" && index === 1
              ? { issue: "Existing external Access application." }
              : {}),
          }),
        );
        return Response.json({
          action: input.action,
          id: "review-fixture",
          entries: selected.map((entry) => ({ ...entry, policy: policy.name })),
          expires: expiry,
        });
      }
      case "/access/change-apply":
        if (failApply)
          return Response.json(
            { error: "Review has changed." },
            { status: 409 },
          );
        return Response.json({
          entries: selected
            .filter((entry) => !entry.issue)
            .map(({ hostname }) => ({ hostname, status: "success" })),
        });
      default:
        throw new Error("Unexpected request: " + path + " on " + scope);
    }
  });
  vi.stubGlobal("fetch", fetcher);
  render(<App />);
  return { writes: () => calls.filter((call) => call.method !== "GET"), calls };
}

beforeEach(() => {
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

async function openHost(user: ReturnType<typeof userEvent.setup>) {
  await user.click(
    await screen.findByRole("button", {
      name: "Cloudflare Access for " + name,
    }),
  );
  const dialog = await screen.findByRole("dialog", {
    name: "Cloudflare Access",
  });
  await within(dialog).findByRole("heading", { name: "Hostname protection" });
  return within(dialog);
}

it("previews one existing hostname and applies only its reviewed change", async () => {
  const { writes } = setup();
  const user = userEvent.setup();
  const sheet = await openHost(user);
  expect(sheet.getByText(/This does not mean it is public/)).toBeDefined();
  await user.click(
    sheet.getByRole("button", { name: "Require Cloudflare Access" }),
  );
  await user.click(
    await sheet.findByRole("button", { name: "Preview protection" }),
  );
  await sheet.findByText("Ready");
  expect(writes()).toEqual([
    {
      path: "/access/change-preview",
      method: "POST",
      csrf: "test-fixture",
      profile: "default",
      body: { action: "protect", hostname: name, policyId: "staff" },
    },
  ]);
  await user.click(
    sheet.getByRole("button", { name: "Apply Cloudflare Access" }),
  );
  expect(await sheet.findByText("Applied")).toBeDefined();
  expect(writes().at(-1)?.body).toEqual({
    reviewId: "review-fixture",
    confirm: true,
  });
});

it("treats exclusions as settings only, never removing a protected app", async () => {
  const { writes } = setup({
    hosts: [
      host({ hostname: name, accessManaged: true, accessVerified: true }),
    ],
  });
  const user = userEvent.setup();
  const sheet = await openHost(user);
  await user.click(
    sheet.getByRole("button", { name: "Exclude from auto-protect" }),
  );
  expect(
    await sheet.findByText(/Current Access and publication were not changed/),
  ).toBeDefined();
  expect(sheet.getByText("Managed Access is verified.")).toBeDefined();
  await user.click(
    sheet.getByRole("button", { name: "Follow tunnel default" }),
  );
  await waitFor(() => expect(writes()).toHaveLength(2));
  expect(writes().map(({ path, body }) => [path, body])).toEqual([
    ["/access/exclusion", { hostname: name, excluded: true }],
    ["/access/exclusion", { hostname: name, excluded: false }],
  ]);
});

it("offers distinct retirement actions and requires the exact hostname to make one public", async () => {
  const { writes } = setup({
    hosts: [
      host({ hostname: name, accessManaged: true, accessVerified: true }),
    ],
  });
  const user = userEvent.setup();
  const sheet = await openHost(user);
  expect(
    sheet.getByRole("button", { name: "Unpublish and remove Access" }),
  ).toBeDefined();
  await user.click(sheet.getByRole("button", { name: "Make public" }));
  await user.click(
    sheet.getByRole("button", { name: "Preview public access" }),
  );
  const input = await sheet.findByLabelText("Type the hostname to confirm");
  await user.type(input, other);
  await user.click(sheet.getByRole("button", { name: "Make public" }));
  expect(await sheet.findByText(/Type the hostname exactly/)).toBeDefined();
  expect(writes()).toHaveLength(1);
  await user.clear(input);
  await user.type(input, name);
  await user.click(sheet.getByRole("button", { name: "Make public" }));
  expect(await sheet.findByText("Applied")).toBeDefined();
  expect(writes().map(({ path, body }) => [path, body])).toEqual([
    ["/access/change-preview", { action: "make-public", hostname: name }],
    [
      "/access/change-apply",
      { reviewId: "review-fixture", confirm: true, confirmHostname: name },
    ],
  ]);
});

it("unpublishes one reviewed hostname without a public confirmation payload", async () => {
  const { writes } = setup({
    hosts: [
      host({ hostname: name, accessManaged: true, accessVerified: true }),
    ],
  });
  const user = userEvent.setup();
  const sheet = await openHost(user);
  await user.click(
    sheet.getByRole("button", { name: "Unpublish and remove Access" }),
  );
  await user.click(sheet.getByRole("button", { name: "Preview unpublish" }));
  expect(
    await sheet.findByText(/Automatic sync will not republish/),
  ).toBeDefined();
  await user.click(
    sheet.getByRole("button", { name: "Unpublish and remove Access" }),
  );
  expect(await sheet.findByText("Applied")).toBeDefined();
  expect(writes().map(({ body }) => body)).toEqual([
    { action: "unpublish", hostname: name },
    { reviewId: "review-fixture", confirm: true },
  ]);
});

it("bulk reviews only selected hosts and displays held entries before apply", async () => {
  const { writes } = setup({
    hosts: [
      host({ hostname: name }),
      host({ hostname: other }),
      host({ hostname: "already.example.org", accessManaged: true }),
      host({ hostname: "excepted.example.org" }),
    ],
    access: {
      defaultPolicyId: "staff",
      hostModes: { "excepted.example.org": "exclude" },
    },
  });
  const user = userEvent.setup();
  await user.click(
    await screen.findByRole("button", { name: "Review bulk Access setup" }),
  );
  const sheet = within(
    await screen.findByRole("dialog", {
      name: "Review bulk Access",
    }),
  );
  const first = await sheet.findByRole("checkbox", { name });
  expect(
    sheet.queryByRole("checkbox", { name: "already.example.org" }),
  ).toBeNull();
  expect(
    sheet.queryByRole("checkbox", { name: "excepted.example.org" }),
  ).toBeNull();
  await user.click(first);
  await user.click(sheet.getByRole("checkbox", { name: other }));
  await user.click(
    sheet.getByRole("button", { name: "Preview selected hostnames" }),
  );
  expect(
    await sheet.findByText("Existing external Access application."),
  ).toBeDefined();
  await user.click(
    sheet.getByRole("button", { name: "Apply Access to reviewed hostnames" }),
  );
  expect(await sheet.findByText("Applied")).toBeDefined();
  expect(sheet.queryByText(other)).toBeNull();
  expect(writes().map(({ body }) => body)).toEqual([
    { action: "bulk-protect", hostnames: [name, other], policyId: "staff" },
    { reviewId: "review-fixture", confirm: true },
  ]);
});

it("disables auto-protect per profile without previewing or removing existing Access", async () => {
  const { writes } = setup({ view: "Settings" });
  const user = userEvent.setup();
  await user.click(
    await screen.findByRole("button", { name: "Configure auto-protect" }),
  );
  const sheet = within(
    await screen.findByRole("dialog", {
      name: "Default Cloudflare Access",
    }),
  );
  await user.click(
    await sheet.findByRole("button", { name: "Turn off auto-protect" }),
  );
  expect(
    await sheet.findByText(/Existing Access applications were not changed/),
  ).toBeDefined();
  expect(writes().map(({ path, body }) => [path, body])).toEqual([
    ["/access/default", { policyId: "" }],
  ]);
});

it("hides changes in inactive profiles and does not request Access controls", async () => {
  const { calls } = setup({ active: false });
  await screen.findByText(name);
  expect(
    screen.queryByRole("button", { name: "Cloudflare Access for " + name }),
  ).toBeNull();
  expect(
    screen.queryByRole("button", { name: "Review bulk Access setup" }),
  ).toBeNull();
  expect(calls.some(({ path }) => path.startsWith("/access/"))).toBe(false);
});

it("shows rejected apply errors and requires a fresh review before retry", async () => {
  const { writes } = setup({ failApply: true });
  const user = userEvent.setup();
  const sheet = await openHost(user);
  await user.click(
    sheet.getByRole("button", { name: "Require Cloudflare Access" }),
  );
  await user.click(
    await sheet.findByRole("button", { name: "Preview protection" }),
  );
  await user.click(
    await sheet.findByRole("button", { name: "Apply Cloudflare Access" }),
  );
  expect(await sheet.findByText(/Review has changed/)).toBeDefined();
  expect(
    sheet.queryByRole("button", { name: "Apply Cloudflare Access" }),
  ).toBeNull();
  expect(
    sheet.getByRole("button", { name: "Preview protection" }),
  ).toBeDefined();
  expect(writes()).toHaveLength(2);
});

it("caps selection at ten while allowing any selected hostname to be deselected", async () => {
  const names = Array.from(
    { length: 11 },
    (_, i) => "site-" + String(i).padStart(2, "0") + ".example.com",
  );
  setup({ hosts: names.map((hostname) => host({ hostname })) });
  const user = userEvent.setup();
  await user.click(
    await screen.findByRole("button", { name: "Review bulk Access setup" }),
  );
  const sheet = within(
    await screen.findByRole("dialog", {
      name: "Review bulk Access",
    }),
  );
  await user.click(
    await sheet.findByRole("button", { name: "Select up to 10 shown" }),
  );
  expect(sheet.getByText("10 of 10 selected")).toBeDefined();
  const last = sheet.getByRole("checkbox", { name: names[10] });
  expect(last.getAttribute("aria-disabled")).toBe("true");
  await user.click(sheet.getByRole("checkbox", { name: names[0] }));
  await user.click(last);
  expect(sheet.getByText("10 of 10 selected")).toBeDefined();
  expect(last.getAttribute("aria-checked")).toBe("true");
});

it("resumes an interrupted manual conversion using its original policy in the existing-host review", async () => {
  const { writes } = setup({
    hosts: [
      host({
        hostname: name,
        accessManaged: true,
        accessSourceBound: true,
        accessPolicyId: "staff",
        status: "disabled",
      }),
    ],
  });
  const user = userEvent.setup();
  const sheet = await openHost(user);
  expect(sheet.queryByRole("button", { name: "Make public" })).toBeNull();
  await user.click(sheet.getByRole("button", { name: "Resume Access setup" }));
  await user.click(
    await sheet.findByRole("button", { name: "Preview protection" }),
  );
  expect(await sheet.findByText("Ready")).toBeDefined();
  expect(writes().map(({ path, body }) => [path, body])).toEqual([
    [
      "/access/change-preview",
      { action: "protect", hostname: name, policyId: "staff" },
    ],
  ]);
});

it("offers only the reviewed retirement during recovery", async () => {
  setup({
    hosts: [
      host({
        hostname: name,
        accessManaged: true,
        accessRetirement: "unpublish",
        status: "disabled",
      }),
    ],
  });
  const user = userEvent.setup();
  await user.click(
    await screen.findByRole("button", {
      name: "Cloudflare Access for " + name,
    }),
  );
  const sheet = within(
    await screen.findByRole("dialog", {
      name: "Cloudflare Access",
    }),
  );
  expect(
    await sheet.findByRole("button", { name: "Resume unpublishing" }),
  ).toBeDefined();
  expect(
    sheet.queryByRole("button", {
      name: /make public|exclude|resume Access setup/i,
    }),
  ).toBeNull();
});

it("reports an automatic hold without offering manual resume or public removal", async () => {
  setup({
    hosts: [
      host({
        hostname: name,
        accessManaged: true,
        accessAutomatic: true,
        status: "disabled",
      }),
    ],
  });
  const user = userEvent.setup();
  const sheet = await openHost(user);
  expect(await sheet.findByText(/Auto-protect has not verified/)).toBeDefined();
  expect(
    sheet.queryByRole("button", { name: /make public|resume/i }),
  ).toBeNull();
});
