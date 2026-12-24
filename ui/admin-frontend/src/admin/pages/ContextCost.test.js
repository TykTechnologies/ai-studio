import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, useLocation } from "react-router-dom";
import testTheme from "../utils/testTheme";
import ContextCost from "./ContextCost";
import apiClient from "../utils/apiClient";

jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
let mockGranted;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p), canAnywhere: (p) => mockGranted(p) }) }));
jest.mock("../components/coding-agents/useAgentTypeCatalog", () => ({
  __esModule: true,
  default: () => [{ id: "claude_code", name: "Claude Code" }, { id: "codex", name: "Codex" }],
}));

const amounts = (over = {}) => ({
  currency: "USD",
  blocks: 1,
  bytes: 1024,
  uncached_tokens: 100,
  cache_read_tokens: 900,
  cache_write_tokens: 0,
  output_tokens: 0,
  carried_tokens: 900,
  apportioned_tokens: 0,
  cost: 3,
  carried_cost: 2,
  ...over,
});
let answers;
let lists;
const totals = (data, over = {}) => ({ calls: 10, covered_calls: 10, data, ...over });
const requests = (url) => apiClient.get.mock.calls.filter(([u]) => u === url).map(([, config]) => config?.params);

const Where = () => <div data-testid="where">{useLocation().search}</div>;
const show = (search = "") =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[`/admin/context-cost${search}`]}>
        <Where />
        <ContextCost />
      </MemoryRouter>
    </ThemeProvider>,
  );
const rowsOf = async (name) => {
  const table = await screen.findByRole("table", { name });
  await waitFor(() => expect(within(table).queryByTestId("skeleton-row")).not.toBeInTheDocument());
  return within(table)
    .getAllByRole("row")
    .slice(1)
    .map((r) => within(r).getAllByRole("cell").map((c) => c.textContent));
};

beforeEach(() => {
  mockGranted = () => true;
  answers = {
    agent_type: totals([
      { key: "claude_code", name: "claude_code", coverage: { calls: 8, covered_calls: 8 }, usage: [amounts()] },
      { key: "", name: "", coverage: { calls: 2, covered_calls: 2 }, usage: [amounts({ cost: 1, apportioned_tokens: 5 })] },
    ]),
    category: totals([{ key: "tool_result.file_read", name: "File contents", usage: [amounts(), amounts({ currency: "EUR", cost: 4 })] }]),
    tool: totals([
      { key: "Read", name: "Read", usage: [amounts()] },
      { key: "", name: "", usage: [amounts({ cost: 1 })] },
    ]),
  };
  lists = { "/projects": [], "/groups": [], "/apps": [], "/users": [] };
  apiClient.get.mockReset();
  apiClient.get.mockImplementation((url, config) => {
    if (url === "/analytics/ledger") return Promise.resolve({ data: answers[config.params.group_by] });
    if (lists[url]) return Promise.resolve({ data: { data: lists[url] } });
    return Promise.reject(new Error(`unexpected ${url}`));
  });
});

it("shows the cost by agent type, category and tool", async () => {
  show("?start=2026-12-01&end=2026-12-07");
  expect(await rowsOf("Context cost by agent type")).toEqual([
    ["Claude Code", "8 of 8", "1.0 KB", "1,000", "900", "–", "$3.00", "$2.00", "75%"],
    ["Unknown", "2 of 2", "1.0 KB", "~1,000", "~900", "–", "~$1.00", "~$2.00", "25%"],
  ]);
  expect((await rowsOf("Context cost by category")).map((r) => [r[0], r[5], r[7]])).toEqual([
    ["File contents", "$3.00", "100%"],
    ["File contents", "€4.00", "100%"],
  ]);
  expect((await rowsOf("Context cost by tool")).map((r) => r[0])).toEqual(["Read", "No tool"]);
  expect(requests("/analytics/ledger")).toEqual(
    ["agent_type", "category", "tool"].map((group_by) => ({ start_date: "2026-12-01", end_date: "2026-12-07", group_by })),
  );
  expect(screen.queryByText(/The context ledger covers/)).not.toBeInTheDocument();
});

it("shows covered calls against all, and no cost for an agent type without any", async () => {
  answers.agent_type = totals(
    [
      { key: "claude_code", name: "claude_code", coverage: { calls: 8, covered_calls: 6 }, usage: [amounts()] },
      { key: "codex", name: "codex", coverage: { calls: 2, covered_calls: 0 }, usage: [] },
    ],
    { covered_calls: 6 },
  );
  show();
  expect((await rowsOf("Context cost by agent type"))[1]).toEqual(["Codex", "0 of 2", "–", "–", "–", "–", "Not known", "–", "–"]);
  expect(screen.getByText(/covers 6 of 10 calls/)).toBeInTheDocument();
});

it("shows no tables when no call is covered", async () => {
  answers.agent_type = totals([], { covered_calls: 0 });
  show();
  expect(await screen.findByText(/covers none of the 10 calls/)).toBeInTheDocument();
  expect(screen.queryByRole("table")).not.toBeInTheDocument();
});

it("says when there are no calls", async () => {
  answers.agent_type = totals([], { calls: 0, covered_calls: 0 });
  show();
  expect(await screen.findByText(/There are no calls of coding agents/)).toBeInTheDocument();
});

it("shows the first tools until all are wanted", async () => {
  answers.tool = totals(Array.from({ length: 25 }, (_, i) => ({ key: `t${i}`, name: `t${i}`, usage: [amounts()] })));
  show();
  expect(await screen.findAllByText(/^t\d+$/)).toHaveLength(20);
  fireEvent.click(screen.getByText("Show all 25"));
  expect(screen.getAllByText(/^t\d+$/)).toHaveLength(25);
});

it("filters by agent type from the table", async () => {
  show("?project=4");
  lists["/projects/4"] = { id: 4, attributes: { name: "Alpha" } };
  fireEvent.click(await screen.findByRole("button", { name: "Claude Code" }));
  await waitFor(() => expect(requests("/analytics/ledger").pop()).toMatchObject({ agent_type_id: "claude_code", project_id: "4" }));
  expect(screen.getByTestId("where")).toHaveTextContent("type=claude_code&project=4");
});

it("searches users on the server and filters by one", async () => {
  lists["/users"] = [{ id: 7, attributes: { name: "Ada" } }];
  show();
  const user = await screen.findByLabelText("User");
  fireEvent.change(user, { target: { value: "ad" } });
  await waitFor(() => expect(requests("/users").pop()).toEqual({ page: 1, page_size: 25, search: "ad" }));
  fireEvent.click(await screen.findByRole("option", { name: "Ada" }));
  await waitFor(() => expect(requests("/analytics/ledger").pop()).toMatchObject({ user_id: "7" }));
  expect(user).toHaveValue("Ada");
});

it("offers calls without a project, and names an id from the URL", async () => {
  lists["/groups/3"] = { id: 3, attributes: { name: "Platform" } };
  show("?team=3");
  await waitFor(() => expect(screen.getByLabelText("Team")).toHaveValue("Platform"));
  fireEvent.mouseDown(screen.getByLabelText("Project"));
  fireEvent.click(await screen.findByRole("option", { name: "No project" }));
  await waitFor(() => expect(requests("/analytics/ledger").pop()).toMatchObject({ team_id: "3", project_id: "0" }));
});

it("offers only the filters whose lists the user may read", async () => {
  mockGranted = (p) => p === "analytics:read" || p === "apps:read";
  show();
  expect(await screen.findByLabelText("App")).toBeInTheDocument();
  ["Project", "Team", "User"].forEach((label) => expect(screen.queryByLabelText(label)).not.toBeInTheDocument());
});

it("shows what the server says", async () => {
  apiClient.get.mockImplementation(() => Promise.reject({ response: { status: 402, data: { errors: [{ detail: "Enterprise only" }] } } }));
  show();
  expect(await screen.findByText("Enterprise only")).toBeInTheDocument();
});
