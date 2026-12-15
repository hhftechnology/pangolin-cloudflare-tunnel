import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import { App } from "../src/App";
import { environmentProfile, state as fixture } from "./fixtures";

vi.mock("../src/AccessEditor", () => {
  throw new Error("fixture: lazy chunk could not be loaded");
});

it("contains a rejected Access chunk and leaves the dashboard usable", async () => {
  history.replaceState(null, "", "/#Services");
  const state = fixture();
  state.settings.accessSetup = true;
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
        ? {
            authenticated: true,
            authMode: "none",
            version: "fixture",
          }
        : url.endsWith("/profiles")
          ? { enabled: false, profiles: [environmentProfile] }
          : state,
    ),
  );
  const expectedError = vi.spyOn(console, "error").mockImplementation(() => {});
  try {
    render(<App />);
    const user = userEvent.setup();
    await user.click(
      await screen.findByRole(
        "button",
        { name: "Add protected hostname" },
        { timeout: 5000 },
      ),
    );
    const dialog = await screen.findByRole("dialog");
    expect(
      await within(dialog).findByText("Access setup could not be loaded"),
    ).toBeDefined();
    expect(
      within(dialog).getByRole("button", { name: "Reload page" }),
    ).toBeDefined();
    await user.click(
      within(dialog).getByRole("button", { name: "Close setup" }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await user.click(screen.getByRole("button", { name: "Settings" }));
    expect(
      await screen.findByRole("heading", { name: "Settings", level: 1 }),
    ).toBeDefined();
  } finally {
    expectedError.mockRestore();
    vi.unstubAllGlobals();
  }
});
