import React from "react";
import { act, render, screen, fireEvent, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import BudgetAlertThresholds, { formatThresholds, parseThresholds, useBudgetAlerts } from "./BudgetAlertThresholds";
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
