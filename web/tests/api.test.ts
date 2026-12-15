import { afterEach, expect, it, vi } from "vitest";
import { ApiError, client, startPolling } from "../src/api";

afterEach(() => vi.unstubAllGlobals());

function stub(response: Response | Error) {
  const fetcher = vi.fn(async () => {
    if (response instanceof Error) throw response;
    return response;
  });
  vi.stubGlobal("fetch", fetcher);
  return fetcher;
}

it("sends the CSRF token and JSON body on writes only", async () => {
  const fetcher = stub(Response.json({ paused: true }));
  await client("tok").pause(true);
  const [url, init] = fetcher.mock.calls[0] as unknown as [string, RequestInit];
  expect(url).toBe("/api/pause");
  expect(init.method).toBe("PUT");
  expect(init.headers).toEqual({
    "Content-Type": "application/json",
    "X-CSRF-Token": "tok",
  });
  expect(init.body).toBe('{"paused":true}');
  expect(init.redirect).toBe("error");
  expect(init.credentials).toBe("same-origin");

  fetcher.mockResolvedValueOnce(Response.json({}));
  await client("tok").state();
  const [, get] = fetcher.mock.calls[1] as unknown as [string, RequestInit];
  expect(get.headers).toEqual({});
});

it("encodes hostnames and rule ids in paths", async () => {
  const fetcher = stub(new Response(null, { status: 204 }));
  await client("t").resetHost("a b/../c.example.com");
  await client("t").deleteRule("x/y");
  expect(fetcher.mock.calls.map((c) => (c as unknown[])[0])).toEqual([
    "/api/hosts/a%20b%2F..%2Fc.example.com",
    "/api/rules/x%2Fy",
  ]);
});

it("surfaces the server's error message and status", async () => {
  stub(Response.json({ error: "Syncing is paused." }, { status: 409 }));
  const error = await client("t")
    .sync()
    .catch((e: unknown) => e);
  expect(error).toBeInstanceOf(ApiError);
  expect((error as ApiError).message).toBe("Syncing is paused.");
  expect((error as ApiError).status).toBe(409);
});

it("falls back to a generic message for non-JSON errors", async () => {
  stub(new Response("bad gateway", { status: 502 }));
  await expect(client().state()).rejects.toThrow(
    "The request failed (502). Try again.",
  );
});

it("reports a network failure without leaking details", async () => {
  stub(new TypeError("Failed to fetch"));
  await expect(client().session()).rejects.toThrow(
    "Could not reach the service. Check that it is running.",
  );
});

it("ends the session on 401 for signed-in requests", async () => {
  stub(Response.json({ error: "Sign in again." }, { status: 401 }));
  const expire = vi.fn();
  await expect(client("t", expire).state()).rejects.toThrow("Sign in again.");
  expect(expire).toHaveBeenCalledOnce();
  stub(Response.json({ error: "Wrong password." }, { status: 401 }));
  await expect(client(undefined, expire).login("x")).rejects.toThrow(
    "Wrong password.",
  );
  expect(expire).toHaveBeenCalledOnce();
});

it("passes a cancel signal through and reports a cancelled read as such", async () => {
  const fetcher = vi.fn(
    (_: string, init: RequestInit) =>
      new Promise<Response>((_, fail) =>
        init.signal!.addEventListener("abort", () =>
          fail(new DOMException("aborted", "AbortError")),
        ),
      ),
  );
  vi.stubGlobal("fetch", fetcher);
  const expire = vi.fn();
  const request = new AbortController();
  const read = client("t", expire).state(request.signal);
  request.abort();
  await expect(read).rejects.toMatchObject({ name: "AbortError" });
  expect(expire).not.toHaveBeenCalled();
});

it("polls again only after the last read has settled", async () => {
  vi.useFakeTimers();
  try {
    const pending: (() => void)[] = [];
    const load = vi.fn(() => new Promise<void>((done) => pending.push(done)));
    const stop = startPolling(load, 5000, () => true);
    expect(load).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(30000); // a slow service
    expect(load).toHaveBeenCalledTimes(1);
    pending.shift()!();
    await vi.advanceTimersByTimeAsync(4999);
    expect(load).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(load).toHaveBeenCalledTimes(2);
    stop();
    pending.shift()!();
    await vi.advanceTimersByTimeAsync(60000);
    expect(load).toHaveBeenCalledTimes(2);
  } finally {
    vi.useRealTimers();
  }
});

it("keeps polling after a failed read and skips reads while hidden", async () => {
  vi.useFakeTimers();
  try {
    let visible = false;
    const load = vi.fn(async () => {
      throw new Error("down");
    });
    const stop = startPolling(load, 1000, () => visible);
    await vi.advanceTimersByTimeAsync(3000);
    expect(load).not.toHaveBeenCalled();
    visible = true;
    await vi.advanceTimersByTimeAsync(2000);
    expect(load).toHaveBeenCalledTimes(2);
    stop();
  } finally {
    vi.useRealTimers();
  }
});

it("isolates scoped requests and keeps the profile catalogue and its edits global", async () => {
  const fetcher = vi.fn(async (_: string, __: RequestInit) =>
    Response.json({}),
  );
  vi.stubGlobal("fetch", fetcher);
  const api = client("fixture-csrf", undefined, "profile-2");
  await api.state();
  await api.plan();
  await api.pause(true);
  await api.profiles();
  await api.updateProfile("profile-3", { label: "Renamed" });
  await api.setProfileActive("profile-3", false);
  await api.session();
  expect(
    fetcher.mock.calls.map(([path, init]) => [
      path,
      init.method,
      new Headers(init.headers).get("X-PCT-Profile"),
    ]),
  ).toEqual([
    ["/api/state", "GET", "profile-2"],
    ["/api/plan", "GET", "profile-2"],
    ["/api/pause", "PUT", "profile-2"],
    ["/api/profiles", "GET", null],
    ["/api/profiles/profile-3", "PUT", null],
    ["/api/profiles/profile-3/deactivate", "POST", null],
    ["/api/session", "GET", null],
  ]);
  expect(JSON.parse(String(fetcher.mock.calls[4]?.[1].body))).toEqual({
    label: "Renamed",
  });
  expect(
    new Headers(fetcher.mock.calls[5]?.[1].headers).get("X-CSRF-Token"),
  ).toBe("fixture-csrf");
});
