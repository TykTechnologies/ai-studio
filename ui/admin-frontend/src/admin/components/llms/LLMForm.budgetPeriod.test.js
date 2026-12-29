import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import LLMForm from "./LLMForm";
import apiClient from "../../utils/apiClient";
import pluginService from "../../services/pluginService";
import { useEdition } from "../../context/EditionContext";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../../context/EditionContext");
jest.mock("../../hooks/useSystemFeatures", () => ({
  __esModule: true,
  default: () => ({ features: {} }),
}));
jest.mock("../../services/pluginService", () => ({
  __esModule: true,
  default: { listPlugins: jest.fn(), getAvailableHookTypes: jest.fn(), getHookTypeLabel: jest.fn() },
}));
const mockNavigate = jest.fn();
let mockParams = {};
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
  useParams: () => mockParams,
}));

const renderForm = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <LLMForm />
      </MemoryRouter>
    </ThemeProvider>,
  );

const storedLLM = (attrs) => ({
  data: {
    data: {
      id: "5",
      attributes: {
        name: "Claude",
        vendor: "anthropic",
        privacy_score: 10,
        api_endpoint: "https://api.anthropic.com/v1/",
        api_key: "$SECRET/anthropic",
        filters: [],
        plugins: [],
        allowed_models: [],
        default_model: "",
        short_description: "",
        long_description: "",
        logo_url: "",
        namespace: "",
        vendor_workspace_id: "",
        price_multipliers: null,
        ...attrs,
      },
    },
  },
});

const sentAttributes = (method) => {
  const call = apiClient[method].mock.calls.find((c) => String(c[0]).startsWith("/llms"));
  return call[1].data.attributes;
};

// Budget periods (TAS-46): the LLM form loads, edits and sends
// budget_period with the budget.
describe("LLMForm budget period", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockParams = { id: "5" };
    useEdition.mockReturnValue({ isEnterprise: false });
    pluginService.listPlugins.mockResolvedValue({ data: [] });
    pluginService.getAvailableHookTypes.mockReturnValue([]);
    pluginService.getHookTypeLabel.mockImplementation((t) => t);
    apiClient.get.mockImplementation((url) => {
      if (url === "/llms/5") return Promise.resolve(storedLLM({ monthly_budget: 50, budget_start_date: "2026-11-02T00:00:00Z", budget_period: "weekly" }));
      if (url === "/filters") return Promise.resolve({ data: [] });
      return Promise.resolve({ data: { data: [] } });
    });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5" } } });
    apiClient.put.mockResolvedValue({ data: {} });
  });

  it("round-trips the stored period and sends a changed one", async () => {
    renderForm();
    const period = await screen.findByRole("combobox", { name: /^Period/ });
    expect(period).toHaveTextContent("Weekly");

    fireEvent.click(screen.getByRole("button", { name: "Update model provider" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalledTimes(1));
    expect(sentAttributes("patch").budget_period).toBe("weekly");

    fireEvent.mouseDown(screen.getByRole("combobox", { name: /^Period/ }));
    fireEvent.click(within(screen.getByRole("listbox")).getByText("Daily"));
    fireEvent.click(screen.getByRole("button", { name: "Update model provider" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalledTimes(2));
    expect(apiClient.patch.mock.calls[1][1].data.attributes.budget_period).toBe("daily");
  });

  it("saves changed alert thresholds after the provider, and warns when they are refused", async () => {
    useEdition.mockReturnValue({ isEnterprise: true });
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) =>
      url === "/llms/5/budget-settings"
        ? Promise.resolve({ data: { data: { alert_thresholds: [], default_alert_thresholds: [80, 100], applied: true } } })
        : base(url),
    );
    apiClient.patch.mockImplementation((url) =>
      url === "/llms/5/budget-settings"
        ? Promise.reject({ response: { data: { errors: [{ detail: "refused" }] } } })
        : Promise.resolve({ data: { data: { id: "5" } } }),
    );
    renderForm();
    const field = await screen.findByTestId("llm-alert-thresholds");
    fireEvent.change(field, { target: { value: "50, 50" } });
    fireEvent.click(screen.getByRole("button", { name: "Update model provider" }));
    expect(apiClient.patch).not.toHaveBeenCalled();

    fireEvent.change(field, { target: { value: "50" } });
    fireEvent.click(screen.getByRole("button", { name: "Update model provider" }));
    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(apiClient.patch.mock.calls.map(([url]) => url)).toEqual(["/llms/5", "/llms/5/budget-settings"]);
    expect(apiClient.patch.mock.calls[1][1]).toEqual({ alert_thresholds: [50] });
    expect(mockNavigate.mock.calls[0][1].state.snackbar).toEqual({
      message: "Model provider updated, but the budget's alert thresholds were not saved: refused",
      severity: "warning",
    });
  });

  it("asks for no budget settings in the Community Edition", async () => {
    renderForm();
    await screen.findByRole("combobox", { name: /^Period/ });
    expect(apiClient.get.mock.calls.map(([url]) => url)).not.toContain("/llms/5/budget-settings");
  });
});
