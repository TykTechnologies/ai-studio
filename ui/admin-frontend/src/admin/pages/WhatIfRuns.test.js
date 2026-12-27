import React from "react";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import testTheme from "../utils/testTheme";
import WhatIfRun from "./WhatIfRun";
import WhatIfRuns from "./WhatIfRuns";
import apiClient from "../utils/apiClient";

jest.mock("../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), delete: jest.fn() },
}));
let mockEnterprise = true;
let mockAdmin = false;
jest.mock("../context/EditionContext", () => ({ useEdition: () => ({ isEnterprise: mockEnterprise, loading: false }) }));
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => p !== "*" || mockAdmin, canAnywhere: () => true }) }));

const figures = (over = {}) => ({
  calls: 10, covered_calls: 8, uncached_tokens: 100, cache_read_tokens: 200, cache_write_tokens: 50, output_tokens: 20, cost: 4, left_out: [], ...over,
});
const lever = (over = {}) => ({
  id: "unused_mcp_tools", params: null, level: "rollup", skipped: "", quality_unknown: false, baseline: figures(), projected: figures({ cost: 3 }), items: [], item_count: 0, ...over,
});
const run = (over = {}) => ({
  id: 5, name: "December", created_by: 1, created_by_name: "Ana", own: true, shared: false, status: "done", error: "", created_at: "2026-12-24T10:00:00Z",
  finished_at: null, session_ids: [], start_date: "2026-12-01", end_date: "2026-12-02", project_id: null, project_name: "", agent_type_id: "",
  currency: "USD", baseline: figures(), levers: [lever()], prices: [], prices_withheld: false, ...over,
});
let routes;
const renderAt = (path) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/admin/what-if" element={<WhatIfRuns />} />
          <Route path="/admin/what-if/:id" element={<WhatIfRun />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );

beforeEach(() => {
  jest.clearAllMocks();
  mockEnterprise = true;
  mockAdmin = false;
  const session = { id: 7, agent_type: "codex", user_name: "Dev", started_at: "2026-12-22T10:00:00Z" };
  routes = {
    "/analytics/what-if": { data: [run(), run({ id: 6, name: "Ben's", own: false, created_by_name: "Ben", shared: true })], meta: { total_count: 2 }, retention_days: 7 },
    "/analytics/what-if/5": { data: run() },
    "/analytics/coding-sessions": { data: [session], meta: { total_count: 1 } },
    "/agent-types": { data: [{ id: "codex", name: "Codex" }] },
    "/model-prices": {
      data: [
        { id: "1", attributes: { vendor: "openai", model_name: "small", cpt: 0.1, cpit: 0.1 } },
        { id: "2", attributes: { vendor: "anthropic", model_name: "large", cpt: 1, cpit: 1 } },
        { id: "3", attributes: { vendor: "openai", model_name: "unpriced", cpt: 0, cpit: 0 } },
      ],
    },
    "/projects": { data: [{ id: "3", attributes: { name: "Checkout" } }] },
  };
  apiClient.get.mockImplementation((url) => (routes[url] ? Promise.resolve({ data: routes[url] }) : Promise.reject({ response: { status: 404 } })));
  apiClient.post.mockResolvedValue({ data: { data: run({ status: "running", baseline: null }) } });
});

const change = (label, value) => fireEvent.change(screen.getByLabelText(label), { target: { value } });
const calculate = () => screen.getByRole("button", { name: "Calculate" });
const created = () => apiClient.post.mock.calls.map(([, body]) => body);

it("lists the runs and asks for one over a period", async () => {
  renderAt("/admin/what-if");
  const table = await screen.findByRole("table", { name: "Saved calculations" });
  expect(await within(table).findByText("Ben's")).toBeInTheDocument();
  expect(within(table).getByText("You")).toBeInTheDocument();
  expect(calculate()).toBeDisabled();
  change("Name", " Budget ");
  expect(calculate()).toBeEnabled();
  expect(screen.getByLabelText("Shorten long tool results")).toBeDisabled();
  expect(screen.getByLabelText("Compress the context")).toBeDisabled();
  expect(screen.getAllByText(/Only for single sessions: it needs the details of single calls, which are kept for 7 days only\./)).toHaveLength(2);
  fireEvent.click(screen.getByLabelText("Leave out unused MCP tools"));
  expect(calculate()).toBeDisabled();
  fireEvent.click(screen.getByLabelText("Stop at a budget"));
  expect(calculate()).toBeDisabled();
  change("Amount", "12.5");
  fireEvent.mouseDown(await screen.findByRole("combobox", { name: /^Project/ }));
  fireEvent.click(screen.getByRole("option", { name: "No project" }));
  fireEvent.click(calculate());
  await waitFor(() => expect(apiClient.post).toHaveBeenCalled());
  const body = created()[0];
  expect(body).toMatchObject({ name: "Budget", shared: false, project_id: 0, levers: [{ id: "budget", params: { amount: 12.5, per: "day" } }] });
  expect(body).not.toHaveProperty("session_ids");
  expect(body).not.toHaveProperty("agent_type_id");
  expect(await screen.findByRole("heading", { name: "December" })).toBeInTheDocument();
});

it("changes the number of runs per page, from the first page on", async () => {
  routes["/analytics/what-if"].meta.total_count = 60;
  renderAt("/admin/what-if");
  await screen.findByText("Ben's");
  const asked = () => apiClient.get.mock.calls.filter(([url]) => url === "/analytics/what-if").at(-1)[1].params;
  fireEvent.click(screen.getByRole("button", { name: "Go to page 2" }));
  await waitFor(() => expect(asked()).toEqual({ page: 2, page_size: 25 }));
  fireEvent.mouseDown(screen.getByText("25 per page"));
  fireEvent.click(await screen.findByRole("option", { name: "50 per page" }));
  await waitFor(() => expect(asked()).toEqual({ page: 1, page_size: 50 }));
});

it("asks for one over the sessions of the link, and shows a refusal", async () => {
  apiClient.post.mockRejectedValueOnce({ response: { status: 409, data: { errors: [{ detail: "Your last run is not done." }] } } });
  renderAt("/admin/what-if?sessions=7,x,7,-1");
  expect(await screen.findByText(/^Codex, Dev/)).toBeInTheDocument();
  expect(screen.getByLabelText("Stop at a budget")).toBeDisabled();
  expect(await screen.findByText(/are kept for 7 days only/)).toBeInTheDocument();
  change("Name", "S");
  fireEvent.click(screen.getByLabelText("Another cache lifetime"));
  fireEvent.click(calculate());
  expect(await screen.findByText("Your last run is not done.")).toBeInTheDocument();
  expect(created()).toEqual([
    { name: "S", shared: false, session_ids: [7], levers: [{ id: "unused_mcp_tools", params: {} }, { id: "cache_lifetime", params: { minutes: 60 } }] },
  ]);
  expect(calculate()).toBeEnabled();
});

it("offers the models that have a price, and text fields without the prices", async () => {
  const view = renderAt("/admin/what-if");
  await screen.findByRole("table", { name: "Saved calculations" });
  change("Name", "R");
  fireEvent.click(screen.getByLabelText("Leave out unused MCP tools"));
  fireEvent.click(screen.getByLabelText("Use another model"));
  const from = await screen.findByRole("combobox", { name: "Instead of the model" });
  fireEvent.change(from, { target: { value: "a model without a price" } });
  expect(calculate()).toBeDisabled();
  fireEvent.mouseDown(screen.getByRole("combobox", { name: "Use" }));
  expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual(["large (anthropic)", "small (openai)"]);
  fireEvent.click(screen.getByRole("option", { name: "small (openai)" }));
  fireEvent.click(calculate());
  await waitFor(() => expect(created()).toHaveLength(1));
  expect(created()[0].levers).toEqual([{ id: "model_routing", params: { from: "a model without a price", to_vendor: "openai", to_model: "small" } }]);
  view.unmount();
  delete routes["/model-prices"];
  renderAt("/admin/what-if");
  await screen.findByRole("table", { name: "Saved calculations" });
  fireEvent.click(screen.getByLabelText("Use another model"));
  expect(screen.getByLabelText("Vendor")).toBeInTheDocument();
  expect(screen.queryByRole("combobox", { name: "Use" })).not.toBeInTheDocument();
});

it("asks for nothing in the Community Edition", async () => {
  mockEnterprise = false;
  renderAt("/admin/what-if");
  expect(await screen.findByText("What-if needs the Enterprise Edition.")).toBeInTheDocument();
  expect(apiClient.get).not.toHaveBeenCalled();
});

it("shows each change with its coverage, what is left out and why one is skipped", async () => {
  routes["/analytics/what-if/5"] = {
    data: run({
      levers: [
        lever({
          items: [{ name: "jira", blocks: 1, tokens: 900, cost: 1 }], item_count: 60,
          baseline: figures({ left_out: [{ session_id: 7, calls: 3, reason: "raw_expired" }] }),
        }),
        lever({ id: "model_routing", params: { from: "a", to_vendor: "openai", to_model: "b" }, quality_unknown: true, projected: figures({ cost: 5 }) }),
        lever({ id: "budget", params: { amount: 2, per: "day" }, items: [{ name: "2026-12-01", cost: 1.5 }], item_count: 1 }),
        lever({ id: "compression", skipped: "not_available", baseline: null, projected: null }),
        lever({ id: "model_routing", params: { from: "x", to_vendor: "openai", to_model: "b" }, skipped: "model_not_used", baseline: null, projected: null }),
        lever({ skipped: "no_mcp_tools", baseline: null, projected: null }),
      ],
    }),
  };
  renderAt("/admin/what-if/5");
  const unused = await screen.findByRole("table", { name: "Leave out unused MCP tools" });
  expect(unused).toHaveTextContent("$4.00$3.00 (-25.0%)");
  expect(screen.getAllByText(/Estimated from 8 of 10 calls\./).length).toBeGreaterThan(1);
  expect(screen.getByText(/Whole MCP servers, not single tools/)).toBeInTheDocument();
  expect(screen.getByText("Not calculated. No calls of the model x in this scope.")).toBeInTheDocument();
  expect(screen.getByText("Not calculated. These calls had no MCP tools.")).toBeInTheDocument();
  expect(screen.getByText("The first 1 of 60.")).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "session 7" })).toHaveAttribute("href", "/admin/coding-sessions/7");
  expect(screen.getByText(/The details of the calls are no longer kept/)).toBeInTheDocument();
  expect(screen.getByText(/Whether the answers of the other model would do is not known/)).toBeInTheDocument();
  expect(screen.getByRole("table", { name: /^Use another model/ })).toHaveTextContent("(+25.0%)");
  expect(screen.getByRole("table", { name: "Stop at a budget (Amount: 2, For each: Day): details" })).toHaveTextContent("2026-12-01$1.50");
  expect(screen.getByText("Not calculated. This version cannot calculate it yet.")).toBeInTheDocument();
  expect(screen.getByText(/All figures are estimates/)).toBeInTheDocument();
});

it("shows the level of each change and the prices", async () => {
  const price = { model_name: "large", vendor: "anthropic", cpt: 5e-6, cpit: 1e-6, cache_write_pt: 1.25e-6, cache_write_1h_pt: 0, cache_read_pt: 1e-7, currency: "EUR" };
  routes["/analytics/what-if/5"] = {
    data: run({
      levers: [
        lever({ id: "budget", params: { amount: 2, per: "day" } }),
        lever({ id: "truncate_tool_results", params: { max_tokens: 2000 }, level: "ledger" }),
        lever({ id: "compression", level: "payload", skipped: "not_available", baseline: null, projected: null }),
      ],
      prices: [price],
    }),
  };
  const { unmount } = renderAt("/admin/what-if/5");
  expect(await screen.findByText("Calculated from the summaries of sessions and days.")).toBeInTheDocument();
  expect(screen.getByText("Calculated from the detailed records of each call.")).toBeInTheDocument();
  expect(screen.getByText("Works with the recorded content of the requests.")).toBeInTheDocument();
  const cells = within(screen.getByRole("table", { name: "Model prices used" })).getAllByRole("cell").map((c) => c.textContent);
  expect(cells).toEqual(["large", "anthropic", "1.00 EUR", "5.00 EUR", "0.10 EUR", "1.25 EUR", "Not set"]);
  unmount();
  routes["/analytics/what-if/5"] = { data: run({ prices_withheld: true }) };
  const view = renderAt("/admin/what-if/5");
  expect(await screen.findByText(/^The model prices are saved with this calculation\. To see them, you need the permission/)).toBeInTheDocument();
  expect(screen.queryByText("No model prices are saved with this calculation.")).not.toBeInTheDocument();
  expect(screen.getByText("Calculated from the summaries of sessions and days.")).toBeInTheDocument();
  view.unmount();
  const old = run();
  delete old.prices;
  routes["/analytics/what-if/5"] = { data: old };
  renderAt("/admin/what-if/5");
  expect(await screen.findByText("No model prices are saved with this calculation.")).toBeInTheDocument();
});

it("reads a run again until it is calculated", async () => {
  jest.useFakeTimers();
  try {
    routes["/analytics/what-if/5"] = { data: run({ status: "running", baseline: null, levers: [lever({ baseline: null, projected: null })] }) };
    renderAt("/admin/what-if/5");
    expect(await screen.findByLabelText("Calculating")).toBeInTheDocument();
    expect(screen.queryByText(/^Not calculated/)).not.toBeInTheDocument();
    // One failed request does not end the wait.
    apiClient.get.mockRejectedValueOnce({ response: { status: 502 } });
    await act(async () => jest.advanceTimersByTime(2000));
    expect(await screen.findByText("Could not load the calculation.")).toBeInTheDocument();
    expect(screen.getByLabelText("Calculating")).toBeInTheDocument();
    routes["/analytics/what-if/5"] = { data: run({ status: "failed", error: "It took too long.", baseline: null }) };
    await act(async () => jest.advanceTimersByTime(2000));
    expect(await screen.findByText("It took too long.")).toBeInTheDocument();
    expect(screen.queryByText("Could not load the calculation.")).not.toBeInTheDocument();
    const before = apiClient.get.mock.calls.length;
    await act(async () => jest.advanceTimersByTime(10000));
    expect(apiClient.get.mock.calls).toHaveLength(before);
  } finally {
    jest.useRealTimers();
  }
});

it.each([
  [502, true],
  [402, false],
  [403, false],
])("when the first request for a run fails with %s, asks again: %s", async (status, again) => {
  jest.useFakeTimers();
  try {
    const answer = apiClient.get.getMockImplementation();
    let fails = true;
    apiClient.get.mockImplementation((url, ...rest) =>
      fails && url === "/analytics/what-if/5" ? Promise.reject({ response: { status } }) : answer(url, ...rest),
    );
    renderAt("/admin/what-if/5");
    expect(await screen.findByText("Could not load the calculation.")).toBeInTheDocument();
    fails = false;
    await act(async () => jest.advanceTimersByTime(2000));
    expect(screen.queryAllByText("December")).toHaveLength(again ? 1 : 0);
    expect(screen.queryAllByText("Could not load the calculation.")).toHaveLength(again ? 0 : 1);
  } finally {
    jest.useRealTimers();
  }
});

it("lets its user share and delete a run, and an administrator delete it", async () => {
  apiClient.patch.mockResolvedValue({ data: { data: run({ shared: true }) } });
  apiClient.delete.mockResolvedValue({});
  const view = renderAt("/admin/what-if/5");
  fireEvent.click(await screen.findByLabelText(/^Shared with everybody/));
  await waitFor(() => expect(screen.getByLabelText(/^Shared with everybody/)).toBeChecked());
  expect(apiClient.patch).toHaveBeenCalledWith("/analytics/what-if/5", { shared: true });
  fireEvent.click(screen.getByRole("button", { name: "Delete" }));
  fireEvent.click(await screen.findByRole("button", { name: "Delete calculation" }));
  expect(await screen.findByText("New calculation")).toBeInTheDocument();
  expect(apiClient.delete).toHaveBeenCalledWith("/analytics/what-if/5");
  view.unmount();
  routes["/analytics/what-if/5"] = { data: run({ own: false, shared: true }) };
  const { unmount } = renderAt("/admin/what-if/5");
  expect(await screen.findByText(/Made by Ana/)).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
  expect(screen.queryByLabelText(/^Shared with everybody/)).not.toBeInTheDocument();
  unmount();
  mockAdmin = true;
  renderAt("/admin/what-if/5");
  expect(await screen.findByRole("button", { name: "Delete" })).toBeInTheDocument();
  expect(screen.queryByLabelText(/^Shared with everybody/)).not.toBeInTheDocument();
});
