import React from "react";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import AppMCPAccess from "./AppMCPAccess";
import AppMCPAggregator, { AGGREGATOR_LIMITATION, AGGREGATOR_LIMITS, AGGREGATOR_MEMBERS_FIXED } from "./AppMCPAggregator";

jest.mock("../../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), put: jest.fn() },
}));

const pubClient = require("../../admin/utils/pubClient").default;

const weather = {
  id: 7,
  connection_id: 1,
  name: "Weather",
  slug: "weather",
  auth_mode: "auth_token",
  endpoint_url: "https://gw.example.com/weather/mcp",
  brokerable: true,
};

// The summary reports aggregator_supported from the connection's last probe:
// false on Tyk 5.15, true on Tyk 5.17.
const conn515 = { connection_id: 1, connection_name: "Tyk 5.15", can_mint: true, aggregator_supported: false };
const conn517 = { connection_id: 1, connection_name: "Tyk 5.17", can_mint: true, aggregator_supported: true };
const aggregator = {
  connection_id: 1,
  tyk_api_id: "agg-1",
  endpoint_url: "https://gw.example.com/app-1-mcp/mcp",
  members: [{ server_id: 7, name: "Weather", alias: "weather" }],
  left_out: [],
};

describe("AppMCPAggregator", () => {
  beforeEach(() => jest.clearAllMocks());

  it("is hidden on a Tyk 5.15 connection", () => {
    const { container } = render(<AppMCPAggregator conn={conn515} busy={false} onSet={jest.fn()} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("offers the toggle on a Tyk 5.17 connection, with the TT-20027 limitation", () => {
    render(<AppMCPAggregator conn={conn517} busy={false} onSet={jest.fn()} />);
    expect(screen.getByTestId("aggregator-toggle-1")).not.toBeChecked();
    expect(screen.getByTestId("aggregator-limitation-1")).toHaveTextContent("TT-20027");
    expect(screen.getByTestId("aggregator-limitation-1")).toHaveTextContent(AGGREGATOR_LIMITATION);
    expect(screen.queryByTestId("aggregator-details-1")).not.toBeInTheDocument();
  });

  it("says before it is turned on that the servers share one limit", () => {
    render(<AppMCPAggregator conn={conn517} busy={false} onSet={jest.fn()} />);
    expect(screen.getByTestId("aggregator-limits-1")).toHaveTextContent(AGGREGATOR_LIMITS);
    expect(AGGREGATOR_LIMITS).toMatch(/count separately from direct calls/);
    expect(AGGREGATOR_LIMITS).toMatch(/strictest/);
  });

  it("shows from the summary which servers were left out and the shared limit", () => {
    const saved = { ...aggregator, left_out: [{ id: 9, name: "Tickets", reason: "its limit cannot be ranked" }], warnings: ["The servers in the aggregator share one limit: 100 requests per 60 seconds."] };
    render(<AppMCPAggregator conn={{ ...conn517, aggregator: saved }} busy={false} onSet={jest.fn()} />);
    expect(screen.getByTestId("aggregator-left-out-1")).toHaveTextContent("Tickets (its limit cannot be ranked)");
    expect(screen.getByText(/share one limit: 100 requests/)).toBeInTheDocument();
  });

  it("still lets an existing aggregator be turned off when the probe no longer finds the capability", () => {
    const onSet = jest.fn().mockResolvedValue(null);
    render(<AppMCPAggregator conn={{ ...conn515, aggregator }} busy={false} onSet={onSet} />);
    const toggle = screen.getByTestId("aggregator-toggle-1");
    expect(toggle).toBeChecked();
    fireEvent.click(toggle);
    expect(onSet).toHaveBeenCalledWith(1, false);
  });

  it("turns the aggregator on through the App page and shows its endpoint and the servers left out", async () => {
    pubClient.get.mockResolvedValue({ data: { servers: [weather], credentials: [], connections: [conn517] } });
    render(<AppMCPAccess appId="1" credentialActive />);
    await screen.findByTestId("aggregator-1");

    pubClient.put.mockResolvedValue({ status: 200, data: { ...aggregator, left_out: [{ id: 9, name: "Tickets", reason: "it is on Tyk connection \"EU\"" }] } });
    pubClient.get.mockResolvedValue({ data: { servers: [weather], credentials: [], connections: [{ ...conn517, aggregator }] } });
    fireEvent.click(screen.getByTestId("aggregator-toggle-1"));

    await waitFor(() => expect(pubClient.put).toHaveBeenCalledWith("/common/apps/1/mcp/aggregators/1", { enabled: true }));
    expect(await screen.findByTestId("aggregator-details-1")).toHaveTextContent("https://gw.example.com/app-1-mcp/mcp");
    expect(screen.getByTestId("aggregator-details-1")).toHaveTextContent("Weather (weather)");
    expect(screen.getByTestId("aggregator-details-1")).toHaveTextContent(AGGREGATOR_MEMBERS_FIXED);
    expect(await screen.findByTestId("aggregator-left-out-1")).toHaveTextContent("Tickets");

    // Saving again re-pushes with the app's current servers.
    fireEvent.click(screen.getByTestId("aggregator-save-1"));
    await waitFor(() => expect(pubClient.put).toHaveBeenCalledTimes(2));
    expect(pubClient.put).toHaveBeenLastCalledWith("/common/apps/1/mcp/aggregators/1", { enabled: true });
  });

  it("does not render on a Tyk 5.15 connection inside the App page", async () => {
    pubClient.get.mockResolvedValue({ data: { servers: [weather], credentials: [], connections: [conn515] } });
    render(<AppMCPAccess appId="1" credentialActive />);
    await screen.findByTestId("mcp-connection-1");
    expect(screen.queryByTestId("aggregator-1")).not.toBeInTheDocument();
  });
});
