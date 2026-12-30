import React from "react";
import { MemoryRouter } from "react-router-dom";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import theme from "../theme";
import apiClient from "../utils/apiClient";
import IdentityBudgets from "./IdentityBudgets";

jest.mock("../utils/apiClient", () => ({ get: jest.fn(), put: jest.fn(), patch: jest.fn(), delete: jest.fn() }));

let mockCan = () => true;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockCan(p) }) }));

const budget = (over = {}) => ({
  scope: "user",
  key: "5",
  name: "Alice",
  amount: 10,
  budget_period: "weekly",
  budget_start_date: null,
  period_start: "2026-12-21T00:00:00Z",
  period_end: "2026-12-28T00:00:00Z",
  current_usage: 4,
  percentage: 40,
  currency: "USD",
  blocked: false,
  ...over,
});

const agentTypeLimits =
  /^Use it to limit signed-in and registered agents\. It is not a limit on everything a tool spends\. .*uses a personal key, or the key of an App that is not an agent, does not count and is not refused\. Requests through Studio's own gateway do not count and are not refused either\./;

const respond = (data, extra = {}) =>
  apiClient.get.mockImplementation((path) =>
    path === "/users"
      ? Promise.resolve({
          data: {
            data: [
              { id: "5", attributes: { name: "Alice", email: "alice@example.com" } },
              { id: "6", attributes: { name: "Bob", email: "bob@example.com" } },
            ],
          },
        })
      : Promise.resolve({ data: { data, some_edges_without_identity_budgets: false, ...extra } }),
  );

const renderPage = () =>
  render(
    <MemoryRouter>
      <ThemeProvider theme={theme}>
        <IdentityBudgets />
      </ThemeProvider>
    </MemoryRouter>,
  );

const row = (id) => screen.findByTestId(`identity-budget-${id}`);

describe("IdentityBudgets", () => {
  beforeEach(() => {
    mockCan = () => true;
  });
  afterEach(() => jest.resetAllMocks());

  test("shows the spend and status of each user and agent type", async () => {
    respond([
      budget(),
      budget({ key: "9", name: "", amount: 0, current_usage: 0, percentage: null, blocked: true }),
      budget({ scope: "agent_type", key: "codex", name: "Codex", current_usage: 12, percentage: 120, blocked: true }),
      budget({
        scope: "agent_type",
        key: "support",
        name: "",
        current_usage: 0,
        percentage: null,
        mixed_currency_spend: { USD: 1, EUR: 2 },
        blocked: true,
      }),
    ]);
    renderPage();
    const alice = await row("user-5");
    expect(alice).toHaveTextContent("Alice");
    expect(alice).toHaveTextContent("$10.00 (weekly)");
    expect(alice).toHaveTextContent("$4.00 (40%)");
    expect(alice).toHaveTextContent("Dec 21 - Dec 27");
    expect(alice).toHaveTextContent("Within budget");
    expect(await row("user-9")).toHaveTextContent("User 9");
    expect(await row("user-9")).toHaveTextContent("Budget 0: refused");
    expect(await row("agent_type-codex")).toHaveTextContent("Spent: refused");
    expect(await row("agent_type-support")).toHaveTextContent("Mixed currencies: refused");
    expect(screen.getByText(/Microgateways enforce it\. Studio's own gateway doesn't, but its spend counts\. A personal key or a project member's key counts for that user\. Other App keys name no user, so requests with them don't count\. Studio chat is not counted and not refused\./)).toBeInTheDocument();
    expect(screen.getByText(agentTypeLimits)).toBeInTheDocument();
    expect(screen.queryByTestId("identity-budgets-older-edges")).not.toBeInTheDocument();
  });

  test.each([
    [{ some_edges_without_identity_budgets: true, edges_without_identity_budgets: [{ edge_id: "eu-1" }] }, /: eu-1\./],
    [{ some_edges_without_identity_budgets: true }, /Ask an administrator/],
    [{ some_edges_without_identity_budgets: null }, /Could not check/],
    [{ some_edges_without_identity_budgets: undefined }, /Could not check/],
  ])("warns about Microgateways that do not enforce them: %j", async (extra, text) => {
    respond([budget()], extra);
    renderPage();
    expect(await screen.findByTestId("identity-budgets-older-edges")).toHaveTextContent(text);
  });

  test("adds a budget for an agent type", async () => {
    respond([]);
    apiClient.put.mockResolvedValue({ data: {} });
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Add agent type budget" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(agentTypeLimits)).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByText("Choose an agent type.")).toBeInTheDocument();
    fireEvent.change(within(dialog).getByLabelText("Agent type"), { target: { value: "team/reviewer" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByText(/Enter an amount of 0 or more/)).toBeInTheDocument();
    fireEvent.change(within(dialog).getByLabelText("Amount"), { target: { value: "0" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/identity-budgets/agent_type/team%2Freviewer", {
        amount: 0,
        budget_period: "monthly",
        budget_start_date: null,
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  test("offers only users without a budget", async () => {
    respond([budget()]);
    apiClient.put.mockResolvedValue({ data: {} });
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Add user budget" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.mouseDown(within(dialog).getByLabelText("User"));
    expect(screen.queryByRole("option", { name: /Alice/ })).not.toBeInTheDocument();
    fireEvent.click(await screen.findByRole("option", { name: "Bob (bob@example.com)" }));
    fireEvent.change(within(dialog).getByLabelText("Amount"), { target: { value: "3" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(apiClient.put).toHaveBeenCalledWith("/identity-budgets/user/6", expect.objectContaining({ amount: 3 })));
  });

  test("edits a budget and shows why a change is refused", async () => {
    respond([budget()]);
    apiClient.put.mockRejectedValue({ response: { data: { errors: [{ detail: "no such user" }] } } });
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Edit the budget of Alice" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Amount")).toHaveValue(10);
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByText("no such user")).toBeInTheDocument();
    expect(apiClient.put).toHaveBeenCalledWith("/identity-budgets/user/5", { amount: 10, budget_period: "weekly", budget_start_date: null });
  });

  const settings = (thresholds = []) => ({
    data: { data: { alert_thresholds: thresholds, default_alert_thresholds: [80, 100], applied: true } },
  });
  const editReviewer = async () => {
    const path = "/identity-budget-settings/agent_type/team%2Freviewer";
    respond([budget({ scope: "agent_type", key: "team/reviewer", name: "Reviewer" })]);
    const others = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((p, o) => (p === path ? Promise.resolve(settings([50])) : others(p, o)));
    apiClient.put.mockResolvedValue({ data: {} });
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Edit the budget of Reviewer" }));
    const dialog = await screen.findByRole("dialog");
    const field = await within(dialog).findByLabelText("Send alerts at (%)");
    expect(field).toHaveValue("50");
    const save = (text) => {
      fireEvent.change(field, { target: { value: text } });
      fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    };
    return { path, dialog, save };
  };

  test("sets the alert thresholds of a budget", async () => {
    const { path, dialog, save } = await editReviewer();
    save("50, 200");
    expect(await within(dialog).findByText(/^Alerts: Enter whole percentages/)).toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();
    apiClient.patch.mockResolvedValue(settings([50, 90]));
    save("90, 50");
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalledWith(path, { alert_thresholds: [50, 90] }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  test("says when the budget is saved but its alert thresholds are not", async () => {
    const { dialog, save } = await editReviewer();
    apiClient.patch.mockRejectedValue({ response: { data: { errors: [{ detail: "refused" }] } } });
    const lists = () => apiClient.get.mock.calls.filter(([p]) => p === "/identity-budgets").length;
    const before = lists();
    save("90");
    expect(await within(dialog).findByText("The budget is saved, but its alert thresholds are not: refused")).toBeInTheDocument();
    await waitFor(() => expect(lists()).toBe(before + 1));
  });

  test("removes a budget after asking", async () => {
    respond([budget()]);
    apiClient.delete.mockResolvedValue({});
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Remove the budget of Alice" }));
    expect(apiClient.delete).not.toHaveBeenCalled();
    fireEvent.click(await screen.findByRole("button", { name: "Remove budget" }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/identity-budgets/user/5"));
  });

  test("is read-only without the write permissions", async () => {
    mockCan = (p) => !p.endsWith(":write");
    respond([budget()]);
    renderPage();
    await row("user-5");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(apiClient.get).toHaveBeenCalledTimes(1);
  });

  test.each([
    ["users", "Users", "Agent types", "Add user budget", "Add agent type budget"],
    ["agent-types", "Agent types", "Users", "Add agent type budget", "Add user budget"],
  ])("shows and edits only the budgets %s permissions cover", async (resource, shown, hidden, add, notAdd) => {
    mockCan = (p) => p.startsWith(`${resource}:`);
    respond([]);
    renderPage();
    expect(await screen.findByText(shown)).toBeInTheDocument();
    expect(screen.queryByText(hidden)).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: add })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: notAdd })).not.toBeInTheDocument();
    expect(apiClient.get.mock.calls.some(([path]) => path === "/users")).toBe(resource === "users");
  });

  test("shows the reason when the budgets cannot be loaded", async () => {
    apiClient.get.mockRejectedValue({ response: { data: { errors: [{ detail: "an Enterprise feature" }] } } });
    renderPage();
    expect(await screen.findByText("an Enterprise feature")).toBeInTheDocument();
  });
});
