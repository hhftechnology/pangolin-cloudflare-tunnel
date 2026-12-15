import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Connection } from "../src/api";
import { CloudflaredUpdates } from "../src/CloudflaredUpdates";
import { cloudflaredVersions } from "../src/cloudflaredVersions";

function connection(version?: string, pending = false): Connection {
  return {
    client_version: version,
    colo_name: "BOM",
    opened_at: "2026-12-15T01:00:00Z",
    is_pending_reconnect: pending,
  };
}
const latest = {
  version: "2026.11.1",
  url: "https://github.com/cloudflare/cloudflared/releases/tag/2026.11.1",
};

describe("reported cloudflared versions", () => {
  it("compares stable versions numerically and deduplicates edge connections", () => {
    expect(
      cloudflaredVersions(
        [
          connection("2026.11.1"),
          connection("2026.9.10"),
          connection("v2026.9.10"),
        ],
        latest.version,
      ),
    ).toEqual({
      reported: ["2026.9.10", "2026.11.1"],
      behind: ["2026.9.10"],
      incomplete: false,
    });
  });
  it("does not compare reconnecting, unreported, or pre-release versions", () => {
    const versions = cloudflaredVersions(
      [
        connection("2025.9.0", true),
        connection(),
        connection("2026.8.2-rc.1"),
        connection("<unknown>"),
        connection("2026.11.2"),
      ],
      latest.version,
    );
    expect(versions.reported).toEqual(["2026.8.2-rc.1", "2026.11.2"]);
    expect(versions.behind).toEqual([]);
    expect(versions.incomplete).toBe(true);
  });
  it("shows an update for older active versions in a mixed fleet", () => {
    render(
      <CloudflaredUpdates
        connections={[connection("2026.9.10"), connection("2026.11.1")]}
        latest={latest}
      />,
    );
    expect(screen.getByText("cloudflared update available")).toBeTruthy();
    expect(
      screen
        .getByRole("link", {
          name: new RegExp(latest.version.replaceAll(".", "\\.")),
        })
        .getAttribute("href"),
    ).toBe(latest.url);
  });
  it("does not warn when release data is absent or the version is unknown", () => {
    const { rerender } = render(
      <CloudflaredUpdates connections={[connection("2026.9.10")]} />,
    );
    expect(screen.getByText("Not verified")).toBeTruthy();
    expect(screen.queryByText("cloudflared update available")).toBeNull();
    rerender(<CloudflaredUpdates connections={[]} latest={latest} />);
    expect(screen.getByText("Not reported")).toBeTruthy();
    expect(screen.queryByText("cloudflared update available")).toBeNull();
  });
});
