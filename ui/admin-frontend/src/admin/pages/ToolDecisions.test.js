import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, useLocation } from "react-router-dom";
import testTheme from "../utils/testTheme";
import ToolDecisions from "./ToolDecisions";
import apiClient from "../utils/apiClient";

jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn(), put: jest.fn() } }));
let mockGranted = () => true;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p), canAnywhere: (p) => mockGranted(p) }) }));
let mockEnterprise = true;
jest.mock("../context/EditionContext", () => ({ useEdition: () => ({ isEnterprise: mockEnterprise }) }));

const at = "2026-12-01T10:00:00Z";
const decisions = [
  { decision_id: "a", decided_at: at, user_id: 1, user_name: "Ada", user_email: "ada@example.com", agent_type: "claude_code", session_id: "s-1", tool_kind: "shell", pack_id: "eng", pack_version: "2", rule_id: "rm", outcome: "deny", mode: "enforce", gap: "" },
  { decision_id: "b", decided_at: at, user_id: 2, agent_type: "codex", session_id: "", tool_kind: "mcp", mcp_server: "jira", tool: "get_issue", pack_id: "eng", pack_version: "2", rule_id: "jira", outcome: "ask", mode: "log_only", gap: "" },
  { decision_id: "c", decided_at: at, user_id: 3, agent_type: "codex", session_id: "", tool_kind: "shell", pack_id: "", pack_version: "", rule_id: "", outcome: "", mode: "", gap: "not_evaluable" },
  { decision_id: "d", decided_at: at, user_id: 4, agent_type: "codex", session_id: "", tool_kind: "read", pack_id: "", pack_version: "", rule_id: "", outcome: "", mode: "", gap: "later" },
  { decision_id: "e", decided_at: at, user_id: 5, agent_type: "codex", session_id: "", tool_kind: "read", pack_id: "", pack_version: "", rule_id: "", outcome: "", mode: "", gap: "__proto__" },
];
let answer;
let settings;

const Url = () => <output data-testid="url">{useLocation().search}</output>;
const renderAt = (search = "") =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[`/admin/tool-decisions${search}`]}>
        <ToolDecisions />
        <Url />
      </MemoryRouter>
    </ThemeProvider>,
  );
const requests = () =>
  apiClient.get.mock.calls.filter(([url]) => url === "/tool-decisions").map(([, { params: { from, ...rest } }]) => ({ days: Math.round((Date.now() - new Date(from)) / 864e5), ...rest }));
const last = async (n) => {
  await waitFor(() => expect(requests()).toHaveLength(n));
  return requests()[n - 1];
};
const row = (name) => screen.findByRole("row", { name: new RegExp(name) });
const choose = async (label, option) => {
  fireEvent.mouseDown(screen.getByRole("combobox", { name: label }));
  fireEvent.click(await screen.findByRole("option", { name: option }));
};

beforeEach(() => {
  jest.clearAllMocks();
  mockGranted = () => true;
  mockEnterprise = true;
  answer = () => Promise.resolve({ data: { data: decisions, next_cursor: null } });
  settings = { retention_days: 30, default_retention_days: 30, max_retention_days: 365, oldest_decision_at: "2020-01-01T00:00:00Z", now: "2020-01-21T12:00:00Z" };
  apiClient.put.mockImplementation((_, body) => Promise.resolve({ data: { data: (settings = { ...settings, ...body }) } }));
  apiClient.get.mockImplementation((url) => {
    if (url === "/tool-decisions") return answer();
    if (url === "/tool-decision-settings") return Promise.resolve(settings).then((data) => ({ data: { data } }));
    if (url === "/agent-types") return Promise.resolve({ data: { data: [{ id: "claude_code", name: "Claude Code" }] } });
    return Promise.resolve({ data: { data: [{ id: "1", attributes: { name: "Ada" } }] } });
  });
});

describe("ToolDecisions", () => {
  it("shows what was decided", async () => {
    renderAt();
    const ada = await row("Ada");
    expect(within(ada).getByText("Deny")).toBeInTheDocument();
    expect(within(ada).getByText("eng, version 2")).toBeInTheDocument();
    expect(await within(ada).findByText("Claude Code")).toBeInTheDocument();
    const mcp = await row("User 2");
    expect(within(mcp).getByText("jira/get_issue")).toBeInTheDocument();
    expect(within(mcp).getByText("Would ask")).toBeInTheDocument();
    expect(within(mcp).getByText(/nothing was applied/)).toBeInTheDocument();
    const gap = await row("User 3");
    expect(within(gap).getByText("No rule decided")).toBeInTheDocument();
    expect(within(gap).getByText(/could not check this call in full/)).toBeInTheDocument();
    expect(within(await row("User 4")).getByText("Not fully checked: later")).toBeInTheDocument();
    expect(within(await row("User 5")).getByText("Not fully checked: __proto__")).toBeInTheDocument();
    expect(requests()).toEqual([{ days: 1 }]);
  });

  it("filters by everything the API has a filter for", async () => {
    renderAt("?range=7d&later=1");
    await row("Ada");
    expect(await last(1)).toEqual({ days: 7 });
    await screen.findByRole("combobox", { name: "User" });
    await choose("User", "Ada");
    expect(await last(2)).toEqual({ days: 7, user_id: "1" });
    await choose("Agent type", "Claude Code");
    await last(3);
    await choose("Outcome", "Deny");
    await last(4);
    await choose("Check", "Not fully checked");
    expect(await last(5)).toEqual({ days: 7, user_id: "1", agent_type: "claude_code", outcome: "deny", gap: "any" });
    await row("Ada");
    fireEvent.click(screen.getByRole("button", { name: "Only session s-1" }));
    await last(6);
    await row("Ada");
    fireEvent.click(screen.getByRole("button", { name: "Only rule rm of eng" }));
    expect(await last(7)).toEqual({ days: 7, user_id: "1", agent_type: "claude_code", outcome: "deny", gap: "any", session_id: "s-1", pack_id: "eng", rule_id: "rm" });
    fireEvent.change(screen.getByLabelText("Rule ID"), { target: { value: " dd " } });
    fireEvent.blur(screen.getByLabelText("Rule ID"));
    expect(await last(8)).toMatchObject({ rule_id: "dd" });
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(await last(9)).toEqual({ days: 7 });
    expect(screen.getByTestId("url")).toHaveTextContent("?range=7d");
  });

  it("pages by the cursor, and starts again with other filters", async () => {
    answer = () => Promise.resolve({ data: { data: decisions, next_cursor: `c${requests().length}` } });
    renderAt();
    const press = async (name) => {
      await waitFor(() => expect(screen.getByRole("button", { name })).toBeEnabled());
      fireEvent.click(screen.getByRole("button", { name }));
    };
    await row("Ada");
    expect(screen.getByRole("button", { name: "Previous" })).toBeDisabled();
    await press("Next");
    expect(await last(2)).toEqual({ days: 1, cursor: "c1" });
    await press("Next");
    expect(await last(3)).toEqual({ days: 1, cursor: "c2" });
    await press("Previous");
    expect(await last(4)).toEqual({ days: 1, cursor: "c1" });
    await choose("Outcome", "Ask");
    expect(await last(5)).toEqual({ days: 1, outcome: "ask" });
    expect(screen.getByText("Page 1")).toBeInTheDocument();
  });

  it("keeps the start of the time range on later pages", async () => {
    const from = () => apiClient.get.mock.calls.filter(([url]) => url === "/tool-decisions").map(([, { params }]) => params.from);
    let now = Date.parse("2026-12-02T10:00:00Z");
    const clock = jest.spyOn(Date, "now").mockImplementation(() => (now += 1000));
    try {
      answer = () => Promise.resolve({ data: { data: decisions, next_cursor: "c" } });
      renderAt();
      await row("Ada");
      await waitFor(() => expect(screen.getByRole("button", { name: "Next" })).toBeEnabled());
      fireEvent.click(screen.getByRole("button", { name: "Next" }));
      await waitFor(() => expect(from()).toHaveLength(2));
      expect(from()[1]).toBe(from()[0]);
      await choose("Outcome", "Ask");
      await waitFor(() => expect(from()).toHaveLength(3));
      expect(from()[2]).not.toBe(from()[0]);
    } finally {
      clock.mockRestore();
    }
  });

  it("does not ask for users without the permission", async () => {
    mockGranted = (p) => p === "tool-decisions:read";
    renderAt();
    await row("User 2");
    expect(screen.queryByRole("combobox", { name: "User" })).not.toBeInTheDocument();
    expect(apiClient.get.mock.calls.map(([url]) => url).sort()).toEqual(["/tool-decision-settings", "/tool-decisions"]);
    expect(await screen.findByText("Decisions are kept for 30 days.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Change how long/ })).not.toBeInTheDocument();
  });

  it("shows an error, not an empty list, and loads again", async () => {
    const good = answer;
    answer = () => Promise.reject({ response: { status: 503, data: { errors: [{ detail: "The search took too long." }] } } });
    renderAt();
    expect(await screen.findByText("The search took too long.")).toBeInTheDocument();
    expect(screen.queryByText("No decisions in this time")).not.toBeInTheDocument();
    answer = good;
    fireEvent.click(screen.getByRole("button", { name: "Reload" }));
    expect(await row("Ada")).toBeInTheDocument();
  });

  const openRetention = async () => {
    renderAt();
    await screen.findByText(/^Decisions are kept for/);
    fireEvent.click(screen.getByRole("button", { name: "Change how long decisions are kept" }));
    return screen.findByLabelText("Retention (days)");
  };
  const type = (field, value) => fireEvent.change(field, { target: { value } });

  it("says before saving how many days of decisions a shorter retention deletes", async () => {
    const field = await openRetention();
    expect(field).toHaveValue(30);
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    type(field, "25");
    expect(screen.getByText(/nothing is deleted now/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeEnabled();
    type(field, "7");
    expect(screen.getByText(/^This deletes 14 days of decisions: those older than 7 days/)).toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Shorten and delete" }));
    expect(await screen.findByText(/^Decisions are kept for 7 days\./)).toBeInTheDocument();
    expect(apiClient.put.mock.calls).toEqual([["/tool-decision-settings", { retention_days: 7 }]]);
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("refuses what the server would, and shows what it says", async () => {
    const field = await openRetention();
    for (const value of ["", "0", "366", "2.5"]) {
      type(field, value);
      expect(screen.getByText(/^Enter a whole number from 1 to 365/)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
    }
    apiClient.put.mockRejectedValue({ response: { data: { errors: [{ detail: "Not today." }] } } });
    type(field, "90");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Not today.")).toBeInTheDocument();
    expect(field).toHaveValue(90);
  });

  it("lists all that is kept when that is more than 30 days", async () => {
    settings.retention_days = 90;
    renderAt();
    await screen.findByText(/^Decisions are kept for 90 days/);
    await choose("Time", "Last 90 days");
    await waitFor(() => expect(requests().at(-1)).toEqual({ days: 90 }));
  });

  it("opens a link to all that is kept with one request", async () => {
    settings.retention_days = 90;
    renderAt("?range=kept");
    await row("Ada");
    expect(requests().map((r) => r.days)).toEqual([90]);
    expect(screen.getByRole("combobox", { name: "Time" })).toHaveTextContent("Last 90 days");
  });

  it("keeps the range of a link that is filtered before the time is known", async () => {
    let known;
    settings = new Promise((resolve) => (known = () => resolve({ retention_days: 90 })));
    renderAt("?range=kept");
    await choose("Outcome", "Deny");
    expect(screen.getByTestId("url")).toHaveTextContent("?range=kept&outcome=deny");
    expect(requests()).toEqual([]);
    known();
    expect(await last(1)).toMatchObject({ days: 90, outcome: "deny" });
  });

  it("keeps the range of a link whose filters are cleared before the time is known", async () => {
    let known;
    settings = new Promise((resolve) => (known = () => resolve({ retention_days: 90 })));
    renderAt("?range=kept&outcome=deny");
    fireEvent.click(await screen.findByRole("button", { name: "Clear filters" }));
    expect(screen.getByTestId("url")).toHaveTextContent(/^\?range=kept$/);
    expect(requests()).toEqual([]);
    known();
    expect(await last(1)).toEqual({ days: 90 });
  });

  it.each([
    ["30 days are kept", () => {}],
    ["the time is not known", () => (settings = Promise.reject(new Error("no")))],
  ])("opens a link to all that is kept with the longest range if %s", async (_, change) => {
    change();
    renderAt("?range=kept");
    await row("Ada");
    expect(requests().map((r) => r.days)).toEqual([30]);
    expect(screen.getByRole("combobox", { name: "Time" })).toHaveTextContent("Last 30 days");
    await choose("Outcome", "Deny");
    expect(await last(2)).toMatchObject({ days: 30, outcome: "deny" });
    expect(screen.getByTestId("url")).toHaveTextContent("?range=30d&outcome=deny");
  });

  it("shows the upgrade panel in the Community Edition and asks for nothing", async () => {
    mockEnterprise = false;
    renderAt();
    expect(await screen.findByText("Learn More About Enterprise")).toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalled();
  });
});
