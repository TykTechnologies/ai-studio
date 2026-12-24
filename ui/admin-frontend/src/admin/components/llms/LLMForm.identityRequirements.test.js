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
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import { tokenAuthResponse } from "../../../test-utils/tokenAuth";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../../context/EditionContext");
jest.mock("../../hooks/useSystemFeatures", () => ({ __esModule: true, default: () => ({ features: {} }) }));
jest.mock("../../services/pluginService", () => ({
  __esModule: true,
  default: { listPlugins: jest.fn(), getAvailableHookTypes: jest.fn(), getHookTypeLabel: jest.fn() },
}));
const mockNavigate = jest.fn();
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
  useParams: () => ({ id: "5" }),
}));

const admin = { id: "9", attributes: { has_admin_access: true, is_admin: true, rbac_enabled: true, permissions: ["*"] } };

const renderForm = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={admin}>
          <LLMForm />
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const storedLLM = {
  data: {
    data: {
      id: "5",
      attributes: {
        name: "Claude", vendor: "anthropic", privacy_score: 10, api_endpoint: "https://api.anthropic.com/v1/",
        api_key: "$SECRET/anthropic", filters: [], plugins: [], allowed_models: [], default_model: "",
        short_description: "", long_description: "", logo_url: "", namespace: "", vendor_workspace_id: "",
        price_multipliers: null,
        identity_requirements: { min_assurance: "jwt", require_subject: "verified", max_delegation_depth: 2, required_acr: "mfa" },
      },
    },
  },
};

const sent = () => apiClient.patch.mock.calls.find((c) => c[0] === "/llms/5")[1].data.attributes;

// TAS-123 (znqr.37): the model provider's identity requirements.
describe("LLMForm identity requirements", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    pluginService.listPlugins.mockResolvedValue({ data: [] });
    pluginService.getAvailableHookTypes.mockReturnValue([]);
    pluginService.getHookTypeLabel.mockImplementation((t) => t);
    apiClient.get.mockImplementation((url) => {
      const ta = tokenAuthResponse(url, { enabled: false, issuer_ids: [], allow_app_keys: false });
      if (ta) return ta;
      if (url === "/llms/5") return Promise.resolve(storedLLM);
      if (url === "/filters") return Promise.resolve({ data: [] });
      return Promise.resolve({ data: { data: [] } });
    });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5" } } });
    apiClient.put.mockResolvedValue({ data: {} });
    Element.prototype.scrollIntoView = jest.fn();
  });

  it("Enterprise: shows the stored requirements and sends a change", async () => {
    useEdition.mockReturnValue({ isEnterprise: true });
    renderForm();
    const section = await screen.findByTestId("identity-requirements-section");
    fireEvent.click(within(section).getByText("Identity requirements"));
    await waitFor(() => expect(within(section).getByLabelText(/Maximum delegation depth/)).toHaveValue(2));
    expect(within(section).getByLabelText(/Required authentication context/)).toHaveValue("mfa");

    fireEvent.mouseDown(within(section).getByRole("combobox", { name: /Minimum assurance/ }));
    fireEvent.click(within(screen.getByRole("listbox")).getByText(/^Delegated/));
    fireEvent.change(within(section).getByLabelText(/Maximum delegation depth/), { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: "Update model provider" }));

    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(sent().identity_requirements).toEqual({ min_assurance: "delegated", require_subject: "verified", max_delegation_depth: 0, required_acr: "mfa" });
  });

  it("Enterprise: a bad depth blocks the save", async () => {
    useEdition.mockReturnValue({ isEnterprise: true });
    renderForm();
    const section = await screen.findByTestId("identity-requirements-section");
    fireEvent.click(within(section).getByText("Identity requirements"));
    await waitFor(() => expect(within(section).getByLabelText(/Maximum delegation depth/)).toHaveValue(2));
    fireEvent.change(within(section).getByLabelText(/Maximum delegation depth/), { target: { value: "1.5" } });
    fireEvent.click(screen.getByRole("button", { name: "Update model provider" }));
    expect(await screen.findByText(/Fix the identity requirements/)).toBeInTheDocument();
    expect(apiClient.patch).not.toHaveBeenCalled();
  });

  it("Community: no section, and no requirements sent (the stored ones are kept)", async () => {
    useEdition.mockReturnValue({ isEnterprise: false });
    renderForm();
    await waitFor(() => expect(screen.getByRole("button", { name: "Update model provider" })).toBeEnabled());
    await waitFor(() => expect(screen.getByDisplayValue("Claude")).toBeInTheDocument());
    expect(screen.queryByTestId("identity-requirements-section")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Update model provider" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    // undefined: left out of the JSON body.
    expect(JSON.stringify(sent())).not.toContain("identity_requirements");
  });
});
