import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { App } from "../src/App";
import { environmentProfile, state as fixture } from "./fixtures";

vi.mock("../src/Settings", () => {
  throw new Error("fixture: Settings chunk could not be loaded");
});

it("contains a page whose code could not be loaded and keeps the rest", async () => {
  history.replaceState(null, "", "/#Dashboard");
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  vi.stubGlobal("fetch", async (url: string) =>
    Response.json(
      url.endsWith("/session")
        ? { authenticated: true, authMode: "none", version: "fixture" }
        : url.endsWith("/profiles")
          ? { enabled: false, profiles: [environmentProfile] }
          : fixture(),
    ),
  );
  const expectedError = vi.spyOn(console, "error").mockImplementation(() => {});
  try {
    render(<App />);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("link", { name: "Settings" }));
    expect(await screen.findByText("Couldn’t load Settings")).toBeDefined();
    expect(screen.getByRole("button", { name: "Reload page" })).toBeDefined();
    await user.click(screen.getByRole("link", { name: "Services" }));
    expect(
      (await screen.findAllByRole("button", { name: "Add hostname" })).length,
    ).toBeGreaterThan(0);
  } finally {
    expectedError.mockRestore();
    vi.unstubAllGlobals();
  }
});
