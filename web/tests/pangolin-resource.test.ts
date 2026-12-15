import { expect, it, vi } from "vitest";
import { createPangolinResource } from "./pangolin-resource";

it("deletes the just-created resource when adding its target fails", async () => {
  const failure = new Error("target unavailable");
  const call = vi.fn(async (method: string, path: string) => {
    if (method === "PUT" && path.endsWith("/target")) throw failure;
    return { resourceId: 42 };
  });
  await expect(createPangolinResource(call, "fixture", 5, "wiki")).rejects.toBe(
    failure,
  );
  expect(call.mock.calls.map(([method, path]) => [method, path])).toEqual([
    ["PUT", "/org/fixture/resource"],
    ["PUT", "/resource/42/target"],
    ["DELETE", "/resource/42"],
  ]);
});
