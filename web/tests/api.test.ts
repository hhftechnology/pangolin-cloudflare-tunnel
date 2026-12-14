import { afterEach, expect, it, vi } from "vitest";
import { ApiError, client } from "../src/api";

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
