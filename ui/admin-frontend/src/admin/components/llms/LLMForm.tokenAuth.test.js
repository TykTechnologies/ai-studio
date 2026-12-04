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
import { resetWorkspaceNames } from "../workspaces/workspaceFields";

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

// TAS-51 task 9: the LLM editor's Token authentication section.

const identity = (attributes) => ({ id: "9", attributes: { has_admin_access: true, permissions: [], ...attributes } });
const admin = identity({ is_admin: true, rbac_enabled: true, permissions: ["*"] });
const reader = identity({
  rbac_enabled: true,
  workspaces: [{ id: 2, name: "W1", permissions: ["llms:read"] }],
});
const workspaceEditor = identity({
  rbac_enabled: true,
  workspaces: [{ id: 2, name: "W1", permissions: ["llms:read", "llms:write"] }],
});

const issuers = [
  { id: 1, name: "Entra", slug: "entra", enabled: true },
  { id: 2, name: "Okta", slug: "okta", enabled: true },
  { id: 3, name: "Old", slug: "old", enabled: false },
];

const storedLLM = {
  data: {
    data: {
      id: "5",
      attributes: {
        name: "Claude", vendor: "anthropic", privacy_score: 10, api_endpoint: "https://api.anthropic.com/v1/",
        api_key: "$SECRET/anthropic", filters: [], plugins: [], allowed_models: [], default_model: "",
        short_description: "", long_description: "", logo_url: "", namespace: "", vendor_workspace_id: "",
        workspace_id: 2,
      },
    },
  },
};

let storedTokenAuth;
let issuerOptions;

const renderForm = (who = admin) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={who}>
          <LLMForm />
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const section = () => screen.getByTestId("token-auth-section");
const tokenSwitch = () => within(section()).getByRole("checkbox", { name: "Accept access tokens" });

const pickIssuer = async (name) => {
  fireEvent.mouseDown(within(section()).getByRole("combobox", { name: "Accepted issuers" }));
  fireEvent.click(await screen.findByRole("option", { name }));
};

const putCalls = (url) => apiClient.put.mock.calls.filter((c) => c[0] === url);

describe("LLMForm token authentication", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    resetWorkspaceNames();
    mockParams = {};
    storedTokenAuth = { enabled: false, issuer_ids: [], allow_app_keys: false };
    issuerOptions = issuers;
    useEdition.mockReturnValue({ isEnterprise: true });
    pluginService.listPlugins.mockResolvedValue({ data: [] });
    pluginService.getAvailableHookTypes.mockReturnValue([]);
    pluginService.getHookTypeLabel.mockImplementation((t) => t);
    apiClient.get.mockImplementation((url) => {
      if (url === "/filters") return Promise.resolve({ data: [] });
      if (url === "/llms/5") return Promise.resolve(storedLLM);
      if (url === "/llms/5/token-auth") return Promise.resolve({ data: { data: storedTokenAuth } });
      if (url === "/token-auth/issuer-options") return Promise.resolve({ data: { data: issuerOptions } });
      return Promise.resolve({ data: { data: [] } });
    });
    apiClient.post.mockResolvedValue({ data: { data: { id: "9" } } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5" } } });
    apiClient.put.mockResolvedValue({ data: {} });
    Element.prototype.scrollIntoView = jest.fn();
  });

  it("creates an LLM with token auth and two issuers in one flow", async () => {
    renderForm();
    fireEvent.change(await screen.findByLabelText(/^Name/), { target: { value: "Claude" } });
    fireEvent.mouseDown(screen.getByRole("combobox", { name: /Vendor/ }));
    fireEvent.click(await screen.findByRole("option", { name: /Anthropic/ }));

    fireEvent.click(tokenSwitch());
    await pickIssuer("Entra");
    await pickIssuer("Okta");
    fireEvent.click(within(section()).getByRole("checkbox", { name: "Accept App keys too" }));
    fireEvent.click(screen.getByRole("button", { name: "Add model provider" }));

    await waitFor(() => expect(putCalls("/llms/9/token-auth")).toHaveLength(1));
    expect(putCalls("/llms/9/token-auth")[0][1]).toEqual({ enabled: true, issuer_ids: [1, 2], allow_app_keys: true });
    expect(apiClient.post.mock.invocationCallOrder[0]).toBeLessThan(
      apiClient.put.mock.invocationCallOrder[apiClient.put.mock.calls.findIndex((c) => c[0] === "/llms/9/token-auth")],
    );
    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(mockNavigate.mock.calls[0][1].state.snackbar.severity).toBe("success");
  });

  it("lets a Workspace-only editor set token auth on Create", async () => {
    renderForm(workspaceEditor);
    await waitFor(() => expect(screen.getByTestId("workspace-select")).toHaveTextContent("W1"));
    fireEvent.change(await screen.findByLabelText(/^Name/), { target: { value: "Claude" } });
    fireEvent.mouseDown(screen.getByRole("combobox", { name: /Vendor/ }));
    fireEvent.click(await screen.findByRole("option", { name: /Anthropic/ }));

    expect(tokenSwitch()).toBeEnabled();
    fireEvent.click(tokenSwitch());
    fireEvent.click(screen.getByRole("button", { name: "Add model provider" }));

    await waitFor(() => expect(putCalls("/llms/9/token-auth")).toHaveLength(1));
    expect(putCalls("/llms/9/token-auth")[0][1]).toEqual({ enabled: true, issuer_ids: [], allow_app_keys: false });
  });

  it("does not write token auth on Create when it was left off", async () => {
    renderForm();
    fireEvent.change(await screen.findByLabelText(/^Name/), { target: { value: "Claude" } });
    fireEvent.mouseDown(screen.getByRole("combobox", { name: /Vendor/ }));
    fireEvent.click(await screen.findByRole("option", { name: /Anthropic/ }));
    fireEvent.click(screen.getByRole("button", { name: "Add model provider" }));

    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(putCalls("/llms/9/token-auth")).toHaveLength(0);
  });

  it("tells the user the LLM exists when token auth was not saved", async () => {
    apiClient.put.mockImplementation((url) =>
      url.endsWith("/token-auth")
        ? Promise.reject({ response: { status: 400, data: { errors: [{ detail: "issuer 9 does not exist" }] } } })
        : Promise.resolve({ data: {} }),
    );
    renderForm();
    fireEvent.change(await screen.findByLabelText(/^Name/), { target: { value: "Claude" } });
    fireEvent.mouseDown(screen.getByRole("combobox", { name: /Vendor/ }));
    fireEvent.click(await screen.findByRole("option", { name: /Anthropic/ }));
    fireEvent.click(tokenSwitch());
    fireEvent.click(screen.getByRole("button", { name: "Add model provider" }));

    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    const { snackbar } = mockNavigate.mock.calls[0][1].state;
    expect(snackbar.severity).toBe("warning");
    expect(snackbar.message).toBe(
      "Model provider created, but token authentication was not saved: issuer 9 does not exist",
    );
  });

  it("loads the stored values on Edit and saves a change", async () => {
    mockParams = { id: "5" };
    storedTokenAuth = { enabled: true, issuer_ids: [2], allow_app_keys: false };
    renderForm();

    await waitFor(() => expect(within(section()).getByRole("button", { name: "Okta" })).toBeInTheDocument());
    expect(tokenSwitch()).toBeChecked();
    await pickIssuer("Entra");
    fireEvent.click(screen.getByRole("button", { name: /update model provider/i }));

    await waitFor(() => expect(putCalls("/llms/5/token-auth")).toHaveLength(1));
    expect(putCalls("/llms/5/token-auth")[0][1]).toEqual({ enabled: true, issuer_ids: [1, 2], allow_app_keys: false });
  });

  it("leaves token auth alone on Edit when it did not change", async () => {
    mockParams = { id: "5" };
    storedTokenAuth = { enabled: true, issuer_ids: [2], allow_app_keys: true };
    renderForm();
    await waitFor(() => expect(within(section()).getByRole("button", { name: "Okta" })).toBeInTheDocument());
    fireEvent.click(screen.getByRole("button", { name: /update model provider/i }));

    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(putCalls("/llms/5/token-auth")).toHaveLength(0);
  });

  it("is read-only without llms write in the LLM's Workspace", async () => {
    mockParams = { id: "5" };
    storedTokenAuth = {
      enabled: true,
      issuer_ids: [2],
      allow_app_keys: false,
      issuers: [{ id: 2, name: "Okta", slug: "okta", enabled: true }],
    };
    renderForm(reader);
    await waitFor(() => expect(tokenSwitch()).toBeChecked());
    expect(tokenSwitch()).toBeDisabled();
    expect(within(section()).getByRole("checkbox", { name: "Accept App keys too" })).toBeDisabled();
    // The accepted issuers are named from the stored value; readers skip
    // the issuer list call.
    expect(within(section()).getByRole("button", { name: "Okta" })).toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith("/token-auth/issuer-options");
  });

  it("shows a failed load on Edit, stays disabled and never overwrites the stored value", async () => {
    mockParams = { id: "5" };
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) =>
      url === "/llms/5/token-auth"
        ? Promise.reject({ response: { status: 500, data: { errors: [{ detail: "database unavailable" }] } } })
        : base(url),
    );
    renderForm();

    const alert = await screen.findByTestId("token-auth-load-error");
    expect(alert).toHaveTextContent("database unavailable");
    expect(tokenSwitch()).not.toBeChecked();
    expect(tokenSwitch()).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: /update model provider/i }));

    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(putCalls("/llms/5/token-auth")).toHaveLength(0);
  });

  it("is hidden in the Community Edition and never calls the API", async () => {
    useEdition.mockReturnValue({ isEnterprise: false });
    mockParams = { id: "5" };
    renderForm();
    await screen.findByDisplayValue("Claude");
    expect(screen.queryByTestId("token-auth-section")).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith("/llms/5/token-auth");
    expect(apiClient.get).not.toHaveBeenCalledWith("/token-auth/issuer-options");
  });

  it("explains and links to Settings when no issuer exists", async () => {
    issuerOptions = [];
    renderForm();
    const note = await screen.findByTestId("token-auth-no-issuers");
    expect(within(note).getByRole("link", { name: /Settings > Token authentication/ })).toHaveAttribute(
      "href",
      "/admin/token-authentication",
    );
  });
});
