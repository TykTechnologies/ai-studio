import React from "react";
import { act, render, screen, fireEvent, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import BudgetAlertThresholds, { formatThresholds, olderEdgesText, parseThresholds, useBudgetAlerts } from "./BudgetAlertThresholds";
import apiClient from "../../utils/apiClient";

jest.mock("../../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn(), patch: jest.fn() } }));

const settings = (alert_thresholds, applied = true) => ({
  data: { data: { alert_thresholds, default_alert_thresholds: [80, 100], applied } },
});

let alerts;
const Host = ({ path = "/apps/3" }) => {
  alerts = useBudgetAlerts(path);
  return <BudgetAlertThresholds alerts={alerts} />;
};
const field = () => screen.findByTestId("budget-alert-thresholds");
const type = async (value) => fireEvent.change(await field(), { target: { value } });

describe("parseThresholds", () => {
  it.each([
    ["", []],
    [" , ", []],
    ["90, 50", [50, 90]],
    ["50%, 100 %", [50, 100]],
    ["1,2,3,4,5,6,7,8,9,10", [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]],
  ])("reads %j", (text, want) => expect(parseThresholds(text)).toEqual({ thresholds: want, error: "" }));

  it.each([
    ["0", /1 to 100/],
    ["50, 101", /1 to 100/],
    ["-5", /1 to 100/],
    ["50.5", /1 to 100/],
    ["1e1", /1 to 100/],
    ["50,,90", /1 to 100/],
    ["half", /1 to 100/],
    ["50, 90, 50", /once/],
    ["1,2,3,4,5,6,7,8,9,10,11", /at most 10/],
  ])("refuses %j", (text, want) => expect(parseThresholds(text)).toEqual({ thresholds: null, error: expect.stringMatching(want) }));
});

it("formats thresholds as text", () => {
  expect([[80, 100], [50], [50, 80, 100]].map(formatThresholds)).toEqual(["80% and 100%", "50%", "50%, 80% and 100%"]);
});

describe("BudgetAlertThresholds", () => {
  beforeEach(() => jest.clearAllMocks());

  it("shows the default when nothing is set", async () => {
    apiClient.get.mockResolvedValue(settings([]));
    render(<Host />);
    expect(await field()).toHaveValue("");
    expect(apiClient.get).toHaveBeenCalledWith("/apps/3/budget-settings");
    expect(await field()).toHaveAttribute("placeholder", "80, 100");
    expect(screen.getByText(/Empty means the default: 80% and 100%\./)).toBeInTheDocument();
    expect(alerts.dirty).toBe(false);
    await act(async () => expect(await alerts.save()).toBeNull());
    expect(apiClient.patch).not.toHaveBeenCalled();
  });

  it("saves a changed list, and an empty one for the default", async () => {
    apiClient.get.mockResolvedValue(settings([50, 100]));
    render(<Host />);
    expect(await field()).toHaveValue("50, 100");
    await type("90, 50");
    expect(screen.getByText(/Without 100, no alert says that the budget is used up/)).toBeInTheDocument();
    apiClient.patch.mockResolvedValue(settings([50, 90]));
    await act(async () => expect(await alerts.save()).toBeNull());
    expect(apiClient.patch).toHaveBeenCalledWith("/apps/3/budget-settings", { alert_thresholds: [50, 90] });
    expect(await field()).toHaveValue("50, 90");
    expect(alerts.dirty).toBe(false);

    await type("");
    apiClient.patch.mockResolvedValue(settings([]));
    await act(async () => expect(await alerts.save()).toBeNull());
    expect(apiClient.patch).toHaveBeenLastCalledWith("/apps/3/budget-settings", { alert_thresholds: [] });
  });

  it("explains an invalid list and does not send it", async () => {
    apiClient.get.mockResolvedValue(settings([]));
    render(<Host />);
    await type("50, 50");
    expect(await field()).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByText("Enter each percentage once.")).toBeInTheDocument();
    await act(async () => expect(await alerts.save()).toBe("Enter each percentage once."));
    expect(apiClient.patch).not.toHaveBeenCalled();
  });

  it("keeps the text and gives the reason when the server refuses it", async () => {
    apiClient.get.mockResolvedValue(settings([]));
    apiClient.patch.mockRejectedValue({ response: { data: { errors: [{ detail: "not allowed" }] } } });
    render(<Host />);
    await type("50");
    await act(async () => expect(await alerts.save()).toBe("not allowed"));
    expect(await field()).toHaveValue("50");
    expect(alerts.dirty).toBe(true);
  });

  it("names the default while the server does not use the thresholds that are set", async () => {
    apiClient.get.mockResolvedValue(settings([50, 90], false));
    render(<Host />);
    await waitFor(() => expect(apiClient.get).toHaveBeenCalledTimes(1));
    await act(async () => {});
    expect(alerts.stored).toEqual([80, 100]);
  });

  it("is not shown where thresholds are not used, or there is no budget yet", async () => {
    apiClient.get.mockResolvedValueOnce(settings([], false)).mockRejectedValueOnce(new Error("402"));
    const { rerender } = render(<Host />);
    await waitFor(() => expect(apiClient.get).toHaveBeenCalledTimes(1));
    rerender(<Host path="/apps/4" />);
    await waitFor(() => expect(apiClient.get).toHaveBeenCalledTimes(2));
    rerender(<Host path="" />);
    expect(screen.queryByTestId("budget-alert-thresholds")).toBeNull();
    expect(apiClient.get).toHaveBeenCalledTimes(2);
  });
});

describe("budget mode", () => {
  beforeEach(() => jest.clearAllMocks());
  const withMode = (mode, more = {}) => {
    const s = settings([]);
    Object.assign(s.data.data, { mode, mode_available: true, some_edges_without_log_only_budgets: false }, more);
    return s;
  };
  const select = () => screen.findByTestId("budget-alert-thresholds-mode");
  const old = { some_edges_without_log_only_budgets: true, edges_without_log_only_budgets: [{ edge_id: "eu-1" }] };

  it("saves only what changed", async () => {
    apiClient.get.mockResolvedValue(withMode("enforce"));
    render(<Host />);
    expect(await select()).toHaveValue("enforce");
    fireEvent.change(await select(), { target: { value: "log_only" } });
    expect(alerts.dirty).toBe(true);
    expect(screen.getByText(/Nothing is refused/)).toBeInTheDocument();
    apiClient.patch.mockResolvedValue(withMode("log_only"));
    await act(async () => expect(await alerts.save()).toBeNull());
    expect(apiClient.patch).toHaveBeenCalledWith("/apps/3/budget-settings", { mode: "log_only" });
    expect(alerts.dirty).toBe(false);

    await type("50");
    apiClient.patch.mockResolvedValue(withMode("log_only"));
    await act(async () => expect(await alerts.save()).toBeNull());
    expect(apiClient.patch).toHaveBeenLastCalledWith("/apps/3/budget-settings", { alert_thresholds: [50] });
  });

  it("shows how many requests would have been refused", async () => {
    apiClient.get.mockResolvedValue(withMode("log_only", { log_only_hits: { count: 12, period_start: "2026-12-01T12:00:00Z" } }));
    const { unmount } = render(<Host />);
    expect(await screen.findByTestId("budget-alert-thresholds-mode-hits")).toHaveTextContent(/^12 requests would have been refused since/);
    unmount();
    apiClient.get.mockResolvedValue(withMode("log_only"));
    render(<Host />);
    expect(await screen.findByTestId("budget-alert-thresholds-mode-hits")).toHaveTextContent("No request would have been refused");
  });

  it.each([
    ["enforce", "log_only"],
    ["log_only", "enforce"],
  ])("explains older Microgateways on a switch from %s to %s", async (from, to) => {
    apiClient.get.mockResolvedValue(withMode(from, old));
    render(<Host />);
    fireEvent.change(await select(), { target: { value: to } });
    const text = screen.getByTestId("budget-alert-thresholds-mode-older-edges");
    expect(text).toHaveTextContent("eu-1");
    expect(text).toHaveTextContent(/still refuse requests after a switch to log-only/);
    expect(text).toHaveTextContent(/not enforce the budget after a switch back/);
  });

  it("says nothing about older Microgateways while the budget is enforced", async () => {
    apiClient.get.mockResolvedValue(withMode("enforce", old));
    render(<Host />);
    await select();
    expect(screen.queryByTestId("budget-alert-thresholds-mode-older-edges")).toBeNull();
  });

  it("names no Microgateways it was not told, and no push where none is needed", () => {
    expect(olderEdgesText([], true)).toMatch(/^Some connected Microgateways/);
    expect(olderEdgesText([{ edge_id: "eu-1" }], false)).not.toMatch(/push/);
  });

  it("is not shown for a budget without a mode", async () => {
    apiClient.get.mockResolvedValue(settings([]));
    render(<Host />);
    await field();
    expect(screen.queryByTestId("budget-alert-thresholds-mode")).toBeNull();
  });
});

describe("switching to a cheaper model", () => {
  beforeEach(() => jest.clearAllMocks());
  const of = (on_exhaustion, more = {}) => {
    const s = settings([]);
    Object.assign(s.data.data, { on_exhaustion, downgrade_available: true, mode: "enforce", mode_available: true }, more);
    return s;
  };
  const select = () => screen.findByTestId("budget-alert-thresholds-mode");
  const fill = (id, value) => fireEvent.change(screen.getByTestId(`budget-alert-thresholds-mode-${id}`), { target: { value } });
  const small = { action: "downgrade", model: "small", hard_limit: 20 };

  it("needs a model and a hard limit, and saves them", async () => {
    apiClient.get.mockResolvedValue(of({ action: "block" }));
    render(<Host />);
    expect(await select()).toHaveValue("enforce");
    fireEvent.change(await select(), { target: { value: "downgrade" } });
    expect(alerts.error).toBe("Enter the cheaper model.");
    fill("model", " small ");
    expect(alerts.error).toBe("Enter a hard limit above the budget.");
    await act(async () => expect(await alerts.save()).toBe("Enter a hard limit above the budget."));
    fill("hard-limit", "20");
    apiClient.patch.mockResolvedValue(of(small));
    await act(async () => expect(await alerts.save()).toBeNull());
    expect(apiClient.patch).toHaveBeenCalledTimes(1);
    expect(apiClient.patch).toHaveBeenCalledWith("/apps/3/budget-settings", { on_exhaustion: small });
    expect(await select()).toHaveValue("downgrade");
    expect(alerts.dirty).toBe(false);

    apiClient.patch.mockResolvedValue(of({ action: "block" }));
    fireEvent.change(await select(), { target: { value: "enforce" } });
    await act(async () => expect(await alerts.save()).toBeNull());
    expect(apiClient.patch).toHaveBeenLastCalledWith("/apps/3/budget-settings", { on_exhaustion: { action: "block" } });
  });

  it("keeps the choice in log-only mode", async () => {
    apiClient.get.mockResolvedValue(of(small));
    render(<Host />);
    fireEvent.change(await select(), { target: { value: "log_only" } });
    expect(screen.queryByTestId("budget-alert-thresholds-mode-model")).toBeNull();
    apiClient.patch.mockResolvedValue(of(small, { mode: "log_only" }));
    await act(async () => expect(await alerts.save()).toBeNull());
    expect(apiClient.patch).toHaveBeenCalledWith("/apps/3/budget-settings", { mode: "log_only" });
  });

  it("is there for a budget without a mode, and names Microgateways that do not switch", async () => {
    apiClient.get.mockResolvedValue(
      of(small, { mode: undefined, mode_available: false, some_edges_without_budget_downgrade: true, edges_without_budget_downgrade: [{ edge_id: "eu-1" }] }),
    );
    render(<Host />);
    expect(await select()).toHaveValue("downgrade");
    const warning = screen.getByTestId("budget-alert-thresholds-mode-no-downgrade-edges");
    expect(warning).toHaveTextContent("cannot switch models: eu-1.");
    expect(warning).toHaveTextContent("Community Edition build enforces no budgets or caps: requests go on with the model they ask for, also past the hard limit");
    expect(warning).toHaveTextContent("older Enterprise build refuses requests for the budgets it knows");
  });
});
