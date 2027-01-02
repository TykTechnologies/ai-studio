import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../utils/testTheme";
import apiClient from "../utils/apiClient";
import DeveloperCosts, { progressText } from "./DeveloperCosts";

jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn() } }));

let mockGranted;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p), canAnywhere: (p) => mockGranted(p) }) }));

const usd = (amount) => ({ currency: "USD", amount });
const eur = (amount) => ({ currency: "EUR", amount });
const costs = (over = {}) => ({ gateway: [], billed: [], total: [], api: [], credits: [], ...over });
const ana = { user_id: 7, name: "Ana", email: "ana@example.com", team_id: 2, team_name: "Platform", ...costs({ gateway: [usd(10), eur(4)], billed: [usd(19)], total: [usd(29), eur(4)], api: [usd(99)], credits: [{ vendor: "github_copilot", vendor_name: "GitHub Copilot", amount: 300 }] }) };
const platform = { team_id: 2, team_name: "Platform", users: 1, ...costs({ total: [usd(29)] }) };
const unmatched = [
  { kind: "actor", vendor: "github_copilot", vendor_name: "GitHub Copilot", actor_type: "user", actor: "octo-ben#2", team_id: 0, ...costs({ total: [usd(19)] }) },
  { kind: "actor", vendor: "anthropic", vendor_name: "Anthropic", actor_type: "api_key", actor: "ci", team_id: 0, ...costs({ api: [usd(5)] }) },
  { kind: "unused_seats", vendor: "anthropic", vendor_name: "Anthropic", team_id: 0, ...costs({ total: [usd(60)] }) },
  { kind: "deleted", team_id: 0, ...costs({ total: [usd(1)] }) },
];
const entry = (over) => ({ day: "2026-12-02", vendor: "", vendor_name: "", product: "", currency: "USD", amount: 1, in_total: true, calculated: false, requests: null, input_tokens: null, output_tokens: null, ...over });
const complete = { counted_from: "2020-01-01", counted_at: "2026-12-31T10:00:00Z", complete: true, recounting: false };

let progress;
let duplicates;
const respond = () =>
  apiClient.get.mockImplementation((path, { params }) => {
    if (path.endsWith("/entries"))
      return Promise.resolve({
        data: {
          data: [
            entry({ requests: 12 }),
            entry({ vendor: "github_copilot", vendor_name: "GitHub Copilot", product: "copilot_seats", calculated: true, amount: 0.61 }),
            entry({ vendor: "github_copilot", vendor_name: "GitHub Copilot", product: "copilot", currency: "credits", amount: 300, in_total: false }),
            entry({ vendor: "grok", vendor_name: "Grok Build", product: "grok_build", amount: null, in_total: false }),
          ],
          meta: { total_count: 4, page: 1, page_size: 25 },
        },
      });
    const rows = { developer: [ana], team: [platform], unmatched }[params.group_by];
    return Promise.resolve({
      data: { data: rows, total: costs({ total: [usd(109), eur(4)] }), progress, duplicates, meta: { total_count: rows.length, page: 1, page_size: 25 }, developers: 1, unmatched: 4 },
    });
  });

const renderPage = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <DeveloperCosts />
      </MemoryRouter>
    </ThemeProvider>,
  );
const lastParams = () => apiClient.get.mock.calls[apiClient.get.mock.calls.length - 1][1].params;

describe("DeveloperCosts", () => {
  beforeEach(() => {
    mockGranted = () => true;
    progress = complete;
    duplicates = [];
    respond();
  });
  afterEach(() => jest.resetAllMocks());

  test("asks for nothing without the permission to read analytics", async () => {
    mockGranted = (p) => p === "vendor-usage:read";
    renderPage();
    expect(await screen.findByTestId("permission-denied-panel")).toHaveTextContent("Analytics: read");
    expect(apiClient.get.mock.calls.filter(([path]) => path.includes("developer-costs"))).toEqual([]);
  });

  test("shows each currency on its own, and says what is not in the total", async () => {
    renderPage();
    const row = await screen.findByRole("row", { name: /ana@example.com/ });
    const cells = within(row).getAllByRole("cell").map((c) => c.textContent);
    expect(cells).toEqual(["Ana (ana@example.com)", "Platform", "$10.00€4.00", "$19.00", "$29.00€4.00", "$99.00", "300 (GitHub Copilot)"]);
    expect(screen.getByTestId("all-costs")).toHaveTextContent("$109.00€4.00");
    expect(screen.getByText(/those calls would count twice/)).toBeInTheDocument();
    expect(screen.getByText(/GitHub names no currency/)).toBeInTheDocument();
    expect(screen.queryByText(/still being counted/)).not.toBeInTheDocument();
  });

  test("says when two connectors count the same account", async () => {
    duplicates = [{ vendor: "github_copilot", vendor_name: "GitHub Copilot", connectors: ["A", "B"] }];
    renderPage();
    expect(await screen.findByText(/These GitHub Copilot connectors read the same account.*: A, B\./)).toBeInTheDocument();
  });

  test("shows what a person's costs are made of", async () => {
    renderPage();
    fireEvent.click(await screen.findByText("Ana (ana@example.com)"));
    const table = await screen.findByRole("table", { name: "Entries" });
    await within(table).findByText("12");
    expect(lastParams()).toMatchObject({ user_id: 7, page: 1 });
    const lines = within(table).getAllByRole("row").slice(1).map((r) => within(r).getAllByRole("cell").slice(0, 5).map((c) => c.textContent));
    expect(lines).toEqual([
      ["2026-12-02", "Gateway", "Calls", "$1.00", "Yes"],
      ["2026-12-02", "GitHub Copilot", "Seat (calculated)", "$0.61", "Yes"],
      ["2026-12-02", "GitHub Copilot", "Use", "300 credits", "No"],
      ["2026-12-02", "Grok Build", "Use", "Not reported", "No"],
    ]);
  });

  test("a team leads to its developers", async () => {
    renderPage();
    await screen.findByText("Ana (ana@example.com)");
    fireEvent.click(screen.getByRole("tab", { name: "Teams" }));
    fireEvent.click(await screen.findByRole("button", { name: "Platform" }));
    await screen.findByText("Ana (ana@example.com)");
    expect(lastParams()).toMatchObject({ group_by: "developer", team_id: 2 });
    fireEvent.click(screen.getByRole("button", { name: "Only Platform: show all" }));
    await waitFor(() => expect(lastParams().team_id).toBeUndefined());
  });

  test("lists what is no Studio user's", async () => {
    renderPage();
    fireEvent.click(await screen.findByRole("tab", { name: "Without a Studio user (4)" }));
    fireEvent.click(await screen.findByRole("button", { name: "octo-ben#2 (GitHub Copilot)" }));
    await screen.findByRole("table", { name: "Entries" });
    expect(lastParams()).toMatchObject({ vendor: "github_copilot", actor_type: "user", actor: "octo-ben#2" });
    expect(screen.getByText("ci (Anthropic, API key)")).toBeInTheDocument();
    expect(screen.getByText("Anthropic: seats without a known user")).toBeInTheDocument();
    expect(screen.getByText("Deleted users")).toBeInTheDocument();
  });

  test("says that the calls are still being counted", async () => {
    progress = { ...complete, counted_from: "2999-01-01", complete: false };
    renderPage();
    expect(await screen.findByText(/counted from 2999-01-01 on/)).toBeInTheDocument();
  });

  test("shows why the costs could not be loaded", async () => {
    apiClient.get.mockRejectedValue(new Error("x"));
    renderPage();
    expect(await screen.findByText("Could not load the costs.")).toBeInTheDocument();
  });
});

test("progressText", () => {
  expect(progressText({ counted_from: null }, "2026-12-01")).toMatch(/not counted yet/);
  expect(progressText({ counted_from: "2026-12-01" }, "2026-12-01")).toBeNull();
  expect(progressText({ counted_from: "2026-12-02", complete: true, recounting: true }, "2026-12-01")).toMatch(/Before 2026-12-02, the costs are still those of the old prices/);
});
