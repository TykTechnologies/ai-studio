import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import testTheme from "../utils/testTheme";
import CodingSessions from "./CodingSessions";
import CodingSessionDetail from "./CodingSessionDetail";
import apiClient from "../utils/apiClient";

jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
let mockGranted = () => true;
let mockGrantedAnywhere; // with roles in Workspaces; like mockGranted when not set
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p), canAnywhere: (p) => (mockGrantedAnywhere || mockGranted)(p) }) }));

const usd = (over = {}) => ({ currency: "USD", calls: 3, total_tokens: 1200, prompt_tokens: 1000, response_tokens: 200, cost: 1.5, ...over });
const session = (over = {}) => ({
  id: 5,
  session_id: "abc-123",
  agent_type: "claude_code",
  agent_type_version: "2.1.0",
  app_id: 7,
  app_name: "Coders",
  user_id: 2,
  user_name: "Dev",
  project_id: null,
  project_name: "",
  parent_id: null,
  started_at: "2026-12-22T10:00:00Z",
  last_call_at: "2026-12-22T10:05:00Z",
  turns: 2,
  usage: [usd()],
  ...over,
});
const call = (over = {}) => ({
  id: 1,
  coding_session_id: 5,
  time: "2026-12-22T10:00:00Z",
  model: "claude-sonnet-5-6",
  vendor: "anthropic",
  turn_id: "t1",
  request_class: "main",
  agent_type: "claude_code",
  agent_type_version: "2.1.0",
  agent_type_source: "detected",
  agent_version_flag: "",
  total_tokens: 400,
  tool_calls: 1,
  cost: 0.5,
  currency: "USD",
  duration_ms: 900,
  request_id: "req-1",
  ...over,
});

let sessions;
let calls;
const requests = (path) => apiClient.get.mock.calls.filter(([url]) => url === path).map(([, config]) => config?.params);
const lastRequest = (path) => requests(path).pop();
const LIST = "/analytics/coding-sessions";

const Where = () => <div data-testid="where">{useLocation().pathname + useLocation().search}</div>;
const renderAt = (url) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[url]}>
        <Where />
        <Routes>
          <Route path="/admin/coding-sessions" element={<CodingSessions />} />
          <Route path="/admin/coding-sessions/:id" element={<CodingSessionDetail />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );

beforeEach(() => {
  jest.clearAllMocks();
  mockGranted = () => true;
  mockGrantedAnywhere = undefined;
  sessions = [session()];
  calls = [call()];
  apiClient.get.mockImplementation((url) => {
    if (url === LIST) return Promise.resolve({ data: { data: sessions, meta: { total_count: 60 } } });
    if (url === `${LIST}/5`) return Promise.resolve({ data: { data: session() } });
    if (url === `${LIST}/5/calls`) return Promise.resolve({ data: { data: calls, meta: { total_count: calls.length } } });
    if (url === "/analytics/identity-usage") {
      return Promise.resolve({
        data: {
          rows: [
            { key: "claude_code", currency: "USD", requests: 9, total_tokens: 5000, cost: 4.25 },
            { key: null, currency: "USD", requests: 99, total_tokens: 1, cost: 77 },
          ],
        },
      });
    }
    if (url === "/agent-types") return Promise.resolve({ data: { data: [{ id: "claude_code", name: "Claude Code" }, { id: "codex", name: "Codex" }] } });
    return Promise.reject(Object.assign(new Error("not found"), { response: { status: 404 } }));
  });
});

describe("CodingSessions", () => {
  it("lists sessions and the cost by agent type", async () => {
    sessions = [
      session(),
      session({ id: 6, user_id: null, user_name: "", turns: null, parent_id: 5, usage: [usd(), usd({ currency: "EUR", cost: 2 })] }),
    ];
    renderAt("/admin/coding-sessions");
    const table = await screen.findByRole("table", { name: "Coding sessions" });
    expect(await within(table).findByText("Dev")).toBeInTheDocument();
    expect(within(table).getByText("Unknown user")).toBeInTheDocument();
    expect(within(table).getByText("Sub-agent")).toBeInTheDocument();
    expect(within(table).getByText("$1.50 + €2.00")).toBeInTheDocument();
    const costs = await screen.findByRole("table", { name: "Cost by agent type" });
    expect(within(costs).getByText("Claude Code")).toBeInTheDocument();
    expect(within(costs).getByText("$4.25")).toBeInTheDocument();
    expect(within(costs).queryByText("$77.00")).not.toBeInTheDocument();
    expect(lastRequest("/analytics/identity-usage").group_by).toBe("catalog_agent_type");
  });

  it("reads its filters from the URL and sends them", async () => {
    renderAt("/admin/coding-sessions?start=2026-12-01&end=2026-12-02&type=codex&app=7&user=2&page=2&size=10");
    await screen.findByText("Dev");
    expect(lastRequest(LIST)).toEqual({
      start_date: "2026-12-01",
      end_date: "2026-12-02",
      agent_type_id: "codex",
      app_id: "7",
      user_id: "2",
      page: 2,
      page_size: 10,
    });
  });

  it("drops values the API would refuse", async () => {
    renderAt("/admin/coding-sessions?type=a%20b&app=x&user=-1&page=0&size=7");
    await screen.findByText("Dev");
    expect(Object.keys(lastRequest(LIST)).sort()).toEqual(["end_date", "page", "page_size", "start_date"]);
    expect(lastRequest(LIST)).toMatchObject({ page: 1, page_size: 25 });
  });

  it("filters by agent type from the cost table, from the first page", async () => {
    renderAt("/admin/coding-sessions?page=2");
    await screen.findByText("Dev");
    const costs = await screen.findByRole("table", { name: "Cost by agent type" });
    fireEvent.click(within(costs).getByText("Claude Code"));
    await waitFor(() => expect(lastRequest(LIST)).toMatchObject({ agent_type_id: "claude_code", page: 1 }));
    expect(screen.getByTestId("where")).toHaveTextContent("type=claude_code");
  });

  it("filters by unknown user, which the totals by agent type leave alone", async () => {
    renderAt("/admin/coding-sessions");
    await screen.findByText("Dev");
    fireEvent.click(screen.getByLabelText("Unknown user only"));
    await waitFor(() => expect(lastRequest(LIST)).toMatchObject({ user_id: "0" }));
    expect(requests("/analytics/identity-usage").every((p) => !p.user_id)).toBe(true);
  });

  it("filters by session, from the first page, and keeps the id out of the URL", async () => {
    renderAt("/admin/coding-sessions?page=2");
    await screen.findByText("Dev");
    fireEvent.change(screen.getByLabelText("Session ID"), { target: { value: "abc-123" } });
    await waitFor(() => expect(lastRequest(LIST)).toMatchObject({ session_id: "abc-123", page: 1 }));
    expect(screen.getByTestId("where")).not.toHaveTextContent("abc-123");
  });

  it("has no catalog and no session filter without their permissions", async () => {
    mockGranted = (p) => p === "analytics:read";
    renderAt("/admin/coding-sessions");
    await screen.findByText("Dev");
    expect(requests("/agent-types")).toHaveLength(0);
    expect(screen.queryByLabelText("Session ID")).not.toBeInTheDocument();
  });

  it("says why the list did not load", async () => {
    apiClient.get.mockRejectedValue({ response: { status: 500, data: { errors: [{ detail: "Database is away" }] } } });
    renderAt("/admin/coding-sessions");
    expect((await screen.findAllByText("Database is away")).length).toBeGreaterThan(0);
  });
});

describe("CodingSessionDetail", () => {
  it("shows the totals and the calls, with links to their logs", async () => {
    calls = [call(), call({ id: 2, coding_session_id: 6, request_class: "subagent", agent_version_flag: "below_min", request_id: "" })];
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByText("abc-123")).toBeInTheDocument();
    expect(screen.getByText("$1.50")).toBeInTheDocument();
    expect(await screen.findAllByText("Claude Code 2.1.0")).toHaveLength(3);
    const table = screen.getByRole("table", { name: "Calls" });
    expect(await within(table).findByText(/Version too old/)).toBeInTheDocument();
    expect(within(table).getByRole("link", { name: "View log" })).toHaveAttribute(
      "href",
      "/admin/apps/7?log_search=req-1&logs_from=2026-12-22T09%3A00%3A00.000Z&logs_to=2026-12-22T11%3A00%3A00.000Z",
    );
    expect(within(table).getByRole("link", { name: "Own session" })).toHaveAttribute("href", "/admin/coding-sessions/6");
  });

  it("says when the project did not expect a call's agent type, and where the type came from", async () => {
    calls = [
      call({ agent_type_mismatch: "" }),
      call({ id: 2, agent_type: "codex", agent_type_source: "declared", agent_type_mismatch: "unexpected" }),
      call({ id: 3, agent_type: "", agent_type_version: "", agent_type_source: "", agent_type_mismatch: "unknown" }),
    ];
    renderAt("/admin/coding-sessions/5");
    const table = await screen.findByRole("table", { name: "Calls" });
    expect(await within(table).findByText("Detected from the request")).toBeInTheDocument();
    expect(within(table).getByText("Declared by the client · Not expected by the project")).toBeInTheDocument();
    expect(within(table).getByText("Unknown")).toBeInTheDocument();
    expect(within(table).getByText("Not expected by the project")).toBeInTheDocument();
  });

  it("has no log links and no client session id with only analytics", async () => {
    mockGranted = (p) => p === "analytics:read";
    const answer = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) =>
      url === `${LIST}/5` ? Promise.resolve({ data: { data: session({ session_id: undefined }) } }) : answer(url),
    );
    renderAt("/admin/coding-sessions/5");
    const table = await screen.findByRole("table", { name: "Calls" });
    expect(await within(table).findByText("claude-sonnet-5-6")).toBeInTheDocument();
    expect(screen.getByText("Session number")).toBeInTheDocument();
    expect(screen.queryByText("Session ID")).not.toBeInTheDocument();
    expect(screen.queryByText("View log")).not.toBeInTheDocument();
    expect(screen.queryByText("Log")).not.toBeInTheDocument();
  });

  it("has no log links without access to the App's page", async () => {
    mockGranted = (p) => p !== "apps:read";
    calls = [call({ coding_session_id: 6 })];
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByRole("link", { name: "Own session" })).toBeInTheDocument();
    expect(screen.queryByText("View log")).not.toBeInTheDocument();
  });

  it("has log links with access to Apps in a Workspace only", async () => {
    mockGranted = (p) => p !== "apps:read";
    mockGrantedAnywhere = () => true;
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByRole("link", { name: "View log" })).toBeInTheDocument();
  });

  it("does not show a session's calls under the next one", async () => {
    calls = [call({ coding_session_id: 6 })];
    const answer = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) => {
      if (url === `${LIST}/6`) return Promise.resolve({ data: { data: session({ id: 6, session_id: "next" }) } });
      if (url === `${LIST}/6/calls`) return new Promise(() => {});
      return answer(url);
    });
    renderAt("/admin/coding-sessions/5");
    expect(await screen.findByText("claude-sonnet-5-6")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("link", { name: "Own session" }));
    expect(await screen.findByText("next")).toBeInTheDocument();
    expect(screen.queryByText("claude-sonnet-5-6")).not.toBeInTheDocument();
  });

  it("shows not found for a session that is not there", async () => {
    renderAt("/admin/coding-sessions/404");
    expect(await screen.findByTestId("admin-not-found")).toBeInTheDocument();
  });
});
