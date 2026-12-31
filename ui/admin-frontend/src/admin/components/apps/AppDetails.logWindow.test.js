import React from "react";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import AppDetails from "./AppDetails";
import { expectNoRemovedNotice, mockRemoved } from "../../utils/retentionTestHelpers";

// A spend anomaly's request logs link (TAS-66) opens the App's proxy logs on
// the anomaly's window: ?logs_from=&logs_to= set the days and the exact
// window is shown above the logs.

jest.mock("react-chartjs-2", () => ({ Line: () => null }));
jest.mock("../common/UsedBySection", () => () => null);
jest.mock("../../services/agentService", () => ({
  __esModule: true,
  default: { getAgents: jest.fn(), listAgents: jest.fn() },
}));
jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), patch: jest.fn(), post: jest.fn() },
  appToolAPI: { getAppTools: jest.fn() },
}));
jest.mock("../../context/EditionContext", () => ({
  useEdition: () => ({ isEnterprise: true }),
}));
jest.mock("../../context/PermissionsContext", () => ({
  usePermissions: () => ({ can: () => true, canAny: () => true, canAll: () => true }),
}));

const apiClient = require("../../utils/apiClient").default;
const { appToolAPI } = require("../../utils/apiClient");
const agentService = require("../../services/agentService").default;

const app = {
  id: "7",
  attributes: { name: "Billing Copilot", user_id: 2, llm_ids: [], datasource_ids: [], tools: [] },
};

const renderAt = (url) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[url]}>
        <Routes>
          <Route path="/admin/apps/:id" element={<AppDetails />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );

const proxyLogCalls = () => apiClient.get.mock.calls.filter(([url]) => url === "/analytics/proxy-logs-for-app");

describe("AppDetails: spend anomaly log window", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockImplementation((url) => {
      if (url === "/apps/7") return Promise.resolve({ data: { data: app } });
      if (url === "/users/2") return Promise.resolve({ data: { data: { id: "2", attributes: { name: "Dev" } } } });
      if (url.startsWith("/analytics/") && url !== "/analytics/proxy-logs-for-app") {
        return Promise.resolve({ data: { labels: [], datasets: [] } });
      }
      return Promise.resolve({ data: { data: [] }, headers: {} });
    });
    appToolAPI.getAppTools.mockResolvedValue({ data: { data: [] } });
    agentService.getAgents.mockResolvedValue({ data: [] });
    agentService.listAgents.mockResolvedValue({ data: [] });
    jest.spyOn(console, "error").mockImplementation(() => {});
  });

  afterEach(() => {
    console.error.mockRestore();
  });

  it("loads the proxy logs of the window's days and names the window", async () => {
    renderAt("/admin/apps/7?logs_from=2026-03-10T13:00:00Z&logs_to=2026-03-10T14:00:00Z");
    expect(await screen.findByText(/Spend anomaly window: 2026-03-10 13:00 to 14:00 UTC/)).toBeInTheDocument();
    await waitFor(() => expect(proxyLogCalls().length).toBeGreaterThan(0));
    expect(proxyLogCalls()[0][1].params).toEqual(
      expect.objectContaining({ start_date: "2026-03-10", end_date: "2026-03-10", app_id: "7" }),
    );
  });

  it("keeps the default range without the params", async () => {
    renderAt("/admin/apps/7");
    await screen.findByText("Proxy Logs");
    await waitFor(() => expect(proxyLogCalls().length).toBeGreaterThan(0));
    expect(proxyLogCalls()[0][1].params.end_date).toBe(new Date().toISOString().split("T")[0]);
    expect(screen.queryByText(/Spend anomaly window/)).not.toBeInTheDocument();
  });

  it("finds one request in the days of the window, which is no anomaly's", async () => {
    renderAt("/admin/apps/7?log_search=req-1&logs_from=2026-03-10T13:00:00Z&logs_to=2026-03-10T15:00:00Z");
    await screen.findByText("Proxy Logs");
    await waitFor(() => expect(proxyLogCalls().length).toBeGreaterThan(0));
    expect(proxyLogCalls()[0][1].params).toEqual(
      expect.objectContaining({ start_date: "2026-03-10", end_date: "2026-03-10", search: "req-1" }),
    );
    expect(screen.queryByText(/Spend anomaly window/)).not.toBeInTheDocument();
  });

  it("says that logs were removed by retention only when the days shown reach back to them", async () => {
    const removed = { llm_chat_records: "2026-03-20T00:00:00Z", proxy_logs: "2026-03-10T00:00:00Z", compliance_events: null };
    mockRemoved(apiClient, removed);
    const { unmount } = renderAt("/admin/apps/7?logs_from=2026-03-09T23:00:00Z&logs_to=2026-03-10T14:00:00Z");
    expect(await screen.findByText(/^Proxy logs from before 2026-03-10 \(UTC\) were removed by retention/)).toBeInTheDocument();
    unmount();
    apiClient.get.mockClear();
    renderAt("/admin/apps/7?logs_from=2026-03-10T13:00:00Z&logs_to=2026-03-10T14:00:00Z");
    await screen.findByText("Proxy Logs");
    await expectNoRemovedNotice(apiClient);
  });

  it("sends the agent and session filters with the proxy log request", async () => {
    renderAt("/admin/apps/7");
    await screen.findByText("Proxy Logs");
    fireEvent.change(screen.getByLabelText("Agent type"), { target: { value: "claude_code" } });
    fireEvent.change(screen.getByLabelText("Session ID"), { target: { value: "s1" } });
    await waitFor(() =>
      expect(proxyLogCalls().pop()[1].params).toEqual(
        expect.objectContaining({ agent_type_id: "claude_code", session_id: "s1", page: 1 }),
      ),
    );
  });

  it("says that there are no logs only once that is known", async () => {
    const none = "No proxy logs for the selected period and filters.";
    const gets = apiClient.get.getMockImplementation();
    let answer, fail;
    apiClient.get.mockImplementation((url) =>
      url === "/analytics/proxy-logs-for-app" ? new Promise((resolve, reject) => ([answer, fail] = [resolve, reject])) : gets(url),
    );
    renderAt("/admin/apps/7");
    await screen.findByText("Proxy Logs");
    await waitFor(() => expect(proxyLogCalls()).toHaveLength(1));
    expect(screen.queryByText(none)).not.toBeInTheDocument();
    answer({ data: { data: [], meta: { total_count: 0, total_pages: 0 } }, headers: {} });
    expect(await screen.findByText(none)).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Session ID"), { target: { value: "s1" } });
    await waitFor(() => expect(proxyLogCalls()).toHaveLength(2));
    expect(screen.queryByText(none)).not.toBeInTheDocument();
    fail(new Error("no"));
    await waitFor(() => expect(console.error).toHaveBeenCalledWith("Error fetching proxy logs", expect.any(Error)));
    expect(screen.queryByText(none)).not.toBeInTheDocument();
  });

  it("says that the export does not have the agent filters, only when there are any", async () => {
    const notice = /agent and session filters of the list don't apply/;
    renderAt("/admin/apps/7");
    await screen.findByText("Proxy Logs");
    fireEvent.click(screen.getByRole("button", { name: /Export/ }));
    expect(await screen.findByText("Export Proxy Logs")).toBeInTheDocument();
    expect(screen.queryByText(notice)).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Session ID"), { target: { value: "s1" } });
    expect(await screen.findByText(notice)).toBeInTheDocument();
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
    const row = {
      id: "1",
      attributes: { time_stamp: "2026-12-14T10:00:00Z", vendor: "openai", on_behalf_of: "alice@example.com", identity: { subject_verification } },
    };
    apiClient.get.mockImplementation((url) =>
      url === "/analytics/proxy-logs-for-app" ? Promise.resolve({ data: { data: [row] }, headers: {} }) : gets(url),
    );
    renderAt("/admin/apps/7");
    expect(await screen.findByText("For: alice@example.com")).toBeInTheDocument();
    expect(screen.getByTestId("on-behalf-of")).toHaveTextContent(new RegExp(`^For: alice@example\\.com ?${mark.replace(/[()]/g, "\\$&")}$`));
  });
});
