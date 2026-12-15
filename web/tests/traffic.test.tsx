import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { client } from "../src/api";
import {
  formatBytes,
  formatRate,
  formatReason,
  TRAFFIC_INTERVAL,
} from "../src/traffic";
import { Traffic } from "../src/Traffic";
import { trafficBuckets, trafficNode, trafficTree } from "./traffic.fixture";

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

// A tree row is its own <li>, which also holds an open parent's children, so
// clicks go to the row itself and toggles to the row's own chevron.
function row(name: string) {
  return screen
    .getByRole("treeitem", { name })
    .querySelector<HTMLElement>(":scope > [data-tree-row]")!;
}

function toggle(name: string) {
  return within(screen.getByRole("treeitem", { name })).getAllByRole("button", {
    name: "Toggle children",
  })[0]!;
}

function fixtureFetch() {
  const fetcher = vi.fn(async (url: string) =>
    url.startsWith("/api/traffic/series")
      ? Response.json(
          { buckets: trafficBuckets },
          { headers: { ETag: '"series"' } },
        )
      : Response.json(trafficTree, { headers: { ETag: '"tree"' } }),
  );
  vi.stubGlobal("fetch", fetcher);
  return fetcher;
}

it("shows the edge scope, sampled/partial status and chart, and allows changing the domain and time window", async () => {
  const fetcher = fixtureFetch();
  const user = userEvent.setup();
  render(
    <Traffic api={client("example-csrf", undefined, "existing-profile")} />,
  );
  expect(
    await screen.findByRole("img", {
      name: "Cloudflare edge traffic for All tunnels",
    }),
  ).toBeDefined();
  expect(screen.getByText("Estimate")).toBeDefined();
  expect(screen.getByText(/Partial totals/)).toBeDefined();
  expect(
    screen.getByText("Cache hits and blocked requests never reach Pangolin.", {
      exact: false,
    }),
  ).toBeDefined();
  expect(
    screen.queryByRole("treeitem", { name: "grafana.example.com" }),
  ).toBeNull();
  await user.click(toggle("example.com"));
  await user.click(row("grafana.example.com"));
  expect(
    screen
      .getByRole("treeitem", { name: "grafana.example.com" })
      .getAttribute("aria-selected"),
  ).toBe("true");
  expect(
    await screen.findByRole("img", {
      name: "Cloudflare edge traffic for grafana.example.com",
    }),
  ).toBeDefined();
  await user.click(screen.getByRole("radio", { name: "Last 24 hours" }));
  expect(
    await screen.findByRole("img", {
      name: "Cloudflare edge traffic for grafana.example.com",
    }),
  ).toBeDefined();
  expect(fetcher.mock.calls.map(([url]) => url)).toContain(
    "/api/traffic/series?window=24h&node=prod%3Acom%3Agrafana",
  );
});

it("distinguishes no traffic, stale, unavailable, loading, and unavailable cache data", async () => {
  fixtureFetch();
  const user = userEvent.setup();
  render(<Traffic api={client()} />);
  expect(screen.getByRole("status").textContent).toContain("Loading traffic…");
  await screen.findByRole("tree", { name: "Tunnels and hostnames" });
  await user.click(row("Staging"));
  let detail = screen.getByRole("region", { name: "Staging" });
  expect(within(detail).getByText("Unavailable")).toBeDefined();
  expect(within(detail).getByText("Add an Analytics Read token")).toBeDefined();
  await user.click(row("example.net"));
  detail = screen.getByRole("region", { name: "example.net" });
  expect(within(detail).getByText("Stale")).toBeDefined();
  expect(within(detail).getByText(/Last updated/)).toBeDefined();
  // Choosing a parent row also folds it, as YADS TreeList does.
  await user.click(row("Home lab"));
  expect(
    within(screen.getByRole("region", { name: "Home lab" })).getByText(
      "Cache-hit share unavailable.",
    ),
  ).toBeDefined();
  expect(screen.queryByRole("treeitem", { name: "example.org" })).toBeNull();
  await user.click(toggle("Home lab"));
  await user.click(toggle("example.org"));
  await user.click(row("files.example.org"));
  expect(
    within(screen.getByRole("region", { name: "files.example.org" })).getByText(
      "No requests in this window.",
    ),
  ).toBeDefined();
});

it("sends ETags, omits profile scope, and suspends requests when hidden", async () => {
  vi.useFakeTimers();
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
  const fetcher = vi.fn(async (url: string, init: RequestInit) => {
    const headers = new Headers(init.headers);
    expect(headers.has("X-PCT-Profile")).toBe(false);
    if (headers.get("If-None-Match") === '"cached"')
      return new Response(null, { status: 304 });
    return Response.json(
      url.includes("/series")
        ? { buckets: [] }
        : {
            nodes: [
              trafficNode("all", "All tunnels", "all", { state: "no-traffic" }),
            ],
          },
      { headers: { ETag: '"cached"' } },
    );
  });
  vi.stubGlobal("fetch", fetcher);
  render(<Traffic api={client("example", undefined, "scope-ignored")} />);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(fetcher).toHaveBeenCalledTimes(2);

  await act(async () => {
    await vi.advanceTimersByTimeAsync(TRAFFIC_INTERVAL);
  });
  expect(fetcher).toHaveBeenCalledTimes(3);
  expect(
    fetcher.mock.calls
      .slice(2)
      .every(
        ([, init]) =>
          new Headers(init.headers).get("If-None-Match") === '"cached"',
      ),
  ).toBe(true);
  expect(screen.getByText("No requests in this window.")).toBeDefined();
  hidden.mockReturnValue(true);
  document.dispatchEvent(new Event("visibilitychange"));
  await act(async () => {
    await vi.advanceTimersByTimeAsync(TRAFFIC_INTERVAL * 30);
  });
  expect(fetcher).toHaveBeenCalledTimes(3);
  hidden.mockReturnValue(false);
  document.dispatchEvent(new Event("visibilitychange"));
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(fetcher).toHaveBeenCalledTimes(5);
});

it("formats decimal bytes and does not round small nonzero rates to zero", () => {
  expect(formatBytes(0)).toBe("0 B");
  expect(formatBytes(2_250_000)).toBe("2.25 MB");
  expect(formatRate(0, "Mbps")).toBe("0 Mbps");
  expect(formatRate(0.0001, "Mbps")).toBe("<0.01 Mbps");
});

it("drops a disappeared hostname and cancels its chart before loading the All view", async () => {
  vi.useFakeTimers();
  vi.spyOn(document, "hidden", "get").mockReturnValue(false);
  let removed = false;
  let requestSignal: AbortSignal | null | undefined;
  const fetcher = vi.fn(async (url: string, init: RequestInit) => {
    const request = new URL(url, "http://localhost");
    if (request.pathname === "/api/traffic/series") {
      const node = request.searchParams.get("node");
      if (node === "prod:com:grafana") {
        requestSignal = init.signal;
        return new Promise<Response>(() => {});
      }
      return Response.json({ buckets: trafficBuckets });
    }
    return Response.json({
      nodes: removed
        ? trafficTree.nodes.filter((node) => node.id !== "prod:com:grafana")
        : trafficTree.nodes,
    });
  });
  vi.stubGlobal("fetch", fetcher);
  render(<Traffic api={client()} />);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
  act(() => {
    toggle("example.com").click();
  });
  act(() => {
    row("grafana.example.com").click();
  });
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(requestSignal?.aborted).toBe(false);
  removed = true;
  await act(async () => {
    await vi.advanceTimersByTimeAsync(TRAFFIC_INTERVAL);
  });
  expect(requestSignal?.aborted).toBe(true);
  expect(
    screen.queryByRole("treeitem", { name: "grafana.example.com" }),
  ).toBeNull();
  expect(screen.getByRole("region", { name: "All tunnels" })).toBeDefined();
  expect(
    fetcher.mock.calls.filter(
      ([url]) =>
        new URL(url, "http://localhost").searchParams.get("node") ===
        "prod:com:grafana",
    ),
  ).toHaveLength(1);
});

it("says when a rate-limited scope will be read again, in local time", async () => {
  const retryAt = "2026-12-15T05:12:00Z";
  const local = new Date(retryAt).toLocaleTimeString(undefined, {
    timeStyle: "short",
  });
  const reason = "Cloudflare analytics rate limited";
  expect(formatReason({ reason, retryAt })).toBe(
    reason + ", retrying after " + local,
  );
  expect(formatReason({ reason })).toBe(reason);
  expect(formatReason({ reason, retryAt: "not a time" })).toBe(reason);

  const tree = {
    nodes: trafficTree.nodes.map((n) =>
      n.id === "staging" ? { ...n, reason, retryAt } : n,
    ),
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string) =>
      url.startsWith("/api/traffic/series")
        ? Response.json({ buckets: trafficBuckets })
        : Response.json(tree),
    ),
  );
  const user = userEvent.setup();
  render(<Traffic api={client()} />);
  await screen.findByRole("tree", { name: "Tunnels and hostnames" });
  await user.click(row("Staging"));
  const detail = screen.getByRole("region", { name: "Staging" });
  expect(
    within(detail).getByText(reason + ", retrying after " + local),
  ).toBeDefined();
});
