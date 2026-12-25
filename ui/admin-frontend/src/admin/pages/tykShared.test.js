import React from "react";
import { render, screen } from "@testing-library/react";
import { CapabilityChips, KeySettingsAlert, TYK_517_FEATURES, tykSupports } from "./tykShared";

// TAS-125: the probe reports the Tyk 5.17 MCP features; the UI offers a
// feature's settings only when the connection's probe found it.
describe("tykSupports", () => {
  const conn = (state) => ({ capabilities: Object.fromEntries(TYK_517_FEATURES.map((c) => [c, { state }])) });

  it("offers a feature only when the probe says ok", () => {
    TYK_517_FEATURES.forEach((c) => {
      expect(tykSupports(conn("ok"), c)).toBe(true);
      ["no", "denied", "unverified"].forEach((state) => expect(tykSupports(conn(state), c)).toBe(false));
    });
  });

  it("hides everything on an unprobed or missing connection", () => {
    expect(tykSupports(undefined, "mcp_aggregator")).toBe(false);
    expect(tykSupports({}, "mcp_aggregator")).toBe(false);
    expect(tykSupports({ capabilities: {} }, "mcp_aggregator")).toBe(false);
  });
});

describe("CapabilityChips", () => {
  it("names the 5.17 features", () => {
    render(
      <CapabilityChips
        capabilities={{
          token_exchange_actor: { state: "ok" },
          mcp_aggregator: { state: "no", detail: "needs Tyk Gateway 5.17" },
          remote_tool_overrides: { state: "ok" },
          mcp_2026_07_28: { state: "unverified" },
        }}
      />
    );
    expect(screen.getByTestId("capability-token_exchange_actor")).toHaveTextContent("Token exchange with actor tokens: ok");
    expect(screen.getByTestId("capability-mcp_aggregator")).toHaveTextContent("MCP aggregators: no");
    expect(screen.getByTestId("capability-remote_tool_overrides")).toHaveTextContent("Remote tool overrides: ok");
    expect(screen.getByTestId("capability-mcp_2026_07_28")).toHaveTextContent("MCP 2026-07-28: unverified");
  });
});

describe("KeySettingsAlert", () => {
  it("names the settings while the Dashboard refuses key changes", () => {
    const { rerender } = render(
      <KeySettingsAlert capabilities={{ key_update_by_hash: { state: "denied", detail: "set enable_update_key_by_hash to true" } }} />
    );
    expect(screen.getByTestId("key-settings-alert")).toHaveTextContent("set enable_update_key_by_hash to true");
    ["ok", "unverified"].forEach((state) => {
      rerender(<KeySettingsAlert capabilities={{ key_update_by_hash: { state } }} />);
      expect(screen.queryByTestId("key-settings-alert")).not.toBeInTheDocument();
    });
    rerender(<KeySettingsAlert />);
    expect(screen.queryByTestId("key-settings-alert")).not.toBeInTheDocument();
  });
});
