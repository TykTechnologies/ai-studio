import React from "react";
import { act, render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import LLMDetails, { PROXY_LOG_LATENCY_TOOLTIP } from "./LLMDetails";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import { expectNoRemovedNotice, mockRemoved } from "../../utils/retentionTestHelpers";

// TAS-135 LP11: the provider page's Proxy Logs latency column and "View
// slowest requests", for users who can read proxy logs only.

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn() },
}));
jest.mock("../../utils/pubClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
jest.mock("react-chartjs-2", () => ({ Line: () => <div data-testid="chart" /> }));
jest.mock("../../context/EditionContext", () => ({ useEdition: () => ({ isEnterprise: true }) }));
jest.mock("../metadata/GovernedMetadataSummary", () => ({ __esModule: true, default: () => null }));
jest.mock("../common/UsedBySection", () => ({ __esModule: true, default: () => null }));
jest.mock("../common/ExportProxyLogsModal", () => ({ __esModule: true, default: () => null }));

const v = (value, n) => ({ value, n });
const windowOf = { percentile: 95, retention_days: 35, timings_recorded_from: null };
const stats = {
  requests: 600,
  streaming_requests: 600,
  attempts: 600,
  error_rate: 0.01,
  metrics: { ttft: v(840, 600), first_answer: v(900, 600), output_speed: v(80, 600), end_to_end: v(2345, 600) },
};
const logRow = (id, attrs) => ({
  id: String(id),
  type: "proxy_log",
  attributes: { llm_id: 7, vendor: "openai", response_code: 200, time_stamp: "2026-12-14T10:00:00Z", request_id: `req-${id}`, ...attrs },
});

const mockGets = () => {
  apiClient.get.mockImplementation((url) => {
    if (url === "/llms/7") {
      return Promise.resolve({
        data: { data: { id: "7", attributes: { name: "OpenAI Prod", vendor: "openai", active: true, workspace_id: 2, credential_status: "ok" } } },
      });
    }
    if (url === "/analytics/proxy-logs-for-llm") {
      return Promise.resolve({
        data: {
          data: [logRow(1, { latency_ms: 2345, ttft_ms: 450 }), logRow(2, { latency_ms: 840 }), logRow(3, { response_code: 503 })],
          meta: { total_count: 3, total_pages: 1 },
        },
      });
    }
    if (url === "/analytics/usage") return Promise.resolve({ data: { labels: [], datasets: [] } });
    if (url === "/analytics/budget-usage") return Promise.resolve({ data: [] });
    if (url === "/analytics/total-cost-per-vendor-and-model") return Promise.resolve({ data: [] });
    if (url === "/llms/7/performance") return Promise.resolve({ data: { data: { window: windowOf, current: stats, previous: null } } });
    if (url === "/llms/7/performance/models") return Promise.resolve({ data: { data: { window: windowOf, models: [] } } });
    if (url === "/llms/7/performance/breakdown") return Promise.resolve({ data: { data: { window: windowOf, segments: [] } } });
    if (url === "/llms/7/performance/series") return Promise.resolve({ data: { data: { window: windowOf, granularity: "day", points: [] } } });
    return Promise.resolve({ data: { data: [] } });
  });
};

// LLM read in Workspace 2; proxy-log read globally or not at all.
const identity = (globalPermissions) => ({
  id: "9",
  attributes: {
    has_admin_access: true,
    rbac_enabled: true,
    permissions: globalPermissions,
    workspaces: [{ id: 2, name: "W1", permissions: ["llms:read"] }],
  },
});

const renderWith = (id) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/admin/llms/7"]}>
        <PermissionsProvider identity={id}>
          <Routes>
            <Route path="/admin/llms/:id" element={<LLMDetails />} />
          </Routes>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const logCalls = () => apiClient.get.mock.calls.filter(([url]) => url === "/analytics/proxy-logs-for-llm");
const lastLogParams = () => logCalls()[logCalls().length - 1][1].params;

describe("LLMDetails slowest requests", () => {
  let scrolled;
  const original = Element.prototype.scrollIntoView;
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    window.localStorage.clear();
    mockGets();
    scrolled = [];
    Element.prototype.scrollIntoView = function scrollIntoView() {
      scrolled.push(this.id);
    };
  });
  afterEach(() => {
    Element.prototype.scrollIntoView = original;
  });

  it("shows each attempt's latency, TTFT for streams and “–” without a chat record", async () => {
    renderWith(identity(["proxy-logs:read"]));
    await waitFor(() => expect(screen.getAllByTestId("proxy-log-latency")).toHaveLength(3));
    const cells = screen.getAllByTestId("proxy-log-latency");
    expect(cells[0]).toHaveTextContent("2.35 s");
    expect(cells[0]).toHaveTextContent("TTFT 450 ms");
    expect(cells[1]).toHaveTextContent("840 ms");
    expect(cells[1]).not.toHaveTextContent("TTFT");
    expect(cells[2]).toHaveTextContent("–");
    expect(PROXY_LOG_LATENCY_TOOLTIP).toMatch(/not zero, and it sorts last/);
  });

  it.each([
    [["proxy-logs:read"], 1],
    [[], 0],
  ])("says when no proxy log matches, but only to those who may read them: %j", async (permissions, shown) => {
    const get = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, config) =>
      url === "/analytics/proxy-logs-for-llm" ? Promise.resolve({ data: { data: [], meta: { total_count: 0, total_pages: 0 } } }) : get(url, config),
    );
    renderWith(identity(permissions));
    await screen.findByTestId("performance-section");
    await waitFor(() => expect(screen.queryAllByText("No proxy logs for the selected period and filters.")).toHaveLength(shown));
  });

  it("does not say so while the logs load, or when they cannot be read", async () => {
    const get = apiClient.get.getMockImplementation();
    let fail;
    apiClient.get.mockImplementation((url, config) =>
      url === "/analytics/proxy-logs-for-llm" ? new Promise((_, reject) => (fail = reject)) : get(url, config),
    );
    const logged = jest.spyOn(console, "error").mockImplementation(() => {});
    renderWith(identity(["proxy-logs:read"]));
    await screen.findByTestId("performance-section");
    await waitFor(() => expect(fail).toBeDefined());
    expect(screen.queryByText(/^No proxy logs/)).not.toBeInTheDocument();
    fail(new Error("no"));
    await waitFor(() => expect(logged).toHaveBeenCalledWith("Error fetching proxy logs", expect.any(Error)));
    expect(screen.queryByText(/^No proxy logs/)).not.toBeInTheDocument();
    logged.mockRestore();
  });

  it("says that logs were removed by retention only when the days shown reach back to them", async () => {
    const day = (ago) => new Date(Date.now() - ago * 24 * 60 * 60 * 1000).toISOString().slice(0, 10);
    const { unmount } = renderWith(identity(["proxy-logs:read"]));
    await waitFor(() => expect(logCalls().length).toBeGreaterThan(0));
    const start = lastLogParams().start_date;
    unmount();
    const next = new Date(Date.parse(start) + 24 * 60 * 60 * 1000).toISOString();
    const gets = apiClient.get.getMockImplementation();
    mockRemoved(apiClient, { llm_chat_records: null, proxy_logs: next, compliance_events: null });
    const shown = renderWith(identity(["proxy-logs:read"]));
    expect(await screen.findByText(/^Proxy logs from before .* were removed by retention/)).toHaveTextContent(next.slice(0, 10));
    shown.unmount();

    apiClient.get.mockClear();
    apiClient.get.mockImplementation(gets);
    mockRemoved(apiClient, { llm_chat_records: `${day(0)}T00:00:00Z`, proxy_logs: `${start}T00:00:00Z`, compliance_events: null });
    renderWith(identity(["proxy-logs:read"]));
    await screen.findByTestId("performance-section");
    await expectNoRemovedNotice(apiClient);
  });

  it("View slowest requests opens Proxy Logs on the range, slowest first, from page 1", async () => {
    renderWith(identity(["proxy-logs:read"]));
    await waitFor(() => expect(logCalls().length).toBeGreaterThan(0));
    const section = await screen.findByTestId("performance-section");
    const range = within(section).getAllByDisplayValue(/^\d{4}-\d{2}-\d{2}$/).map((i) => i.value);
    expect(lastLogParams().sort).toBeUndefined();
    fireEvent.click(await screen.findByTestId("view-slowest-requests"));
    await waitFor(() => expect(lastLogParams().sort).toBe("latency"));
    expect(lastLogParams()).toMatchObject({ start_date: range[0], end_date: range[1], page: 1 });
    expect(scrolled).toContain("proxy-logs");
    // The latency header toggles back to newest first.
    fireEvent.click(screen.getByTestId("proxy-log-latency-sort"));
    await waitFor(() => expect(lastLogParams().sort).toBeUndefined());
  });

  it("without proxy-log read: no link, no column, no proxy-log request, no notice", async () => {
    mockRemoved(apiClient, { llm_chat_records: null, proxy_logs: new Date().toISOString(), compliance_events: null });
    renderWith(identity([]));
    expect(await screen.findByTestId("performance-section")).toBeInTheDocument();
    await act(async () => {});
    expect(screen.queryByText(/removed by retention/)).not.toBeInTheDocument();
    await screen.findByTestId("value-ttft");
    expect(screen.queryByTestId("view-slowest-requests")).not.toBeInTheDocument();
    expect(screen.queryByTestId("proxy-log-latency-sort")).not.toBeInTheDocument();
    expect(screen.queryAllByTestId("proxy-log-latency")).toHaveLength(0);
    // The usage fetch runs in the same render as the proxy-log effect, so
    // once it has been made the proxy logs would have been asked for too.
    await waitFor(() => expect(apiClient.get.mock.calls.some(([url]) => url === "/analytics/usage")).toBe(true));
    expect(logCalls()).toHaveLength(0);
  });

  it.each([
    ["verified", ""],
    ["declared", "(declared, not verified)"],
    ["asserted", "(asserted by the agent)"],
    ["none", "(not verified)"],
    ["something new", "(not verified)"],
    [undefined, ""],
  ])("marks a proxy log's on-behalf-of subject whose verification is %s", async (subject_verification, mark) => {
    const gets = apiClient.get.getMockImplementation();
    const row = logRow(1, { on_behalf_of: "alice@example.com", identity: { subject_verification } });
    apiClient.get.mockImplementation((url) =>
      url === "/analytics/proxy-logs-for-llm"
        ? Promise.resolve({ data: { data: [row], meta: { total_count: 1, total_pages: 1 } } })
        : gets(url),
    );
    renderWith(identity(["proxy-logs:read"]));
    expect(await screen.findByText("For: alice@example.com")).toBeInTheDocument();
    expect(screen.getByTestId("on-behalf-of")).toHaveTextContent(new RegExp(`^For: alice@example\\.com ?${mark.replace(/[()]/g, "\\$&")}$`));
  });
});
