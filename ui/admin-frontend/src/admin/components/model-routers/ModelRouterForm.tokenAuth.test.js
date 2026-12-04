import React from "react";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import ModelRouterForm from "./ModelRouterForm";
import { useEdition } from "../../context/EditionContext";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import { resetWorkspaceNames } from "../workspaces/workspaceFields";
import { pickIssuer, tokenAuthPuts, tokenAuthResponse, tokenSwitch } from "../../../test-utils/tokenAuth";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn() },
}));
jest.mock("../../utils/pubClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
jest.mock("../../context/EditionContext");
jest.mock("../../hooks/useSystemFeatures", () => ({ __esModule: true, default: () => ({ features: {} }) }));
jest.mock("../common/relationship-picker", () =>
  require("../../../test-utils/component-mocks").relationshipPickerMock,
);
const mockNavigate = jest.fn();
let mockParams = {};
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
  useParams: () => mockParams,
}));

// TAS-51 task 11: the model router editor's Token authentication section.

const identity = (attributes) => ({ id: "9", attributes: { has_admin_access: true, permissions: [], ...attributes } });
const editorW1 = identity({
  rbac_enabled: true,
  workspaces: [{ id: 2, name: "W1", permissions: ["model-routers:read", "model-routers:write"] }],
});
const readerW1 = identity({
  rbac_enabled: true,
  workspaces: [{ id: 2, name: "W1", permissions: ["model-routers:read"] }],
});

let stored;

const storedRouter = {
  data: {
    data: {
      id: "3",
      attributes: {
        name: "Prod",
        slug: "prod",
        description: "",
        api_compat: "openai",
        active: false,
        namespace: "",
        workspace_id: 2,
        catalogues: [],
        pools: [
          {
            name: "gpt",
            model_pattern: "gpt-4o",
            selection_algorithm: "round_robin",
            priority: 0,
            vendors: [{ llm_id: 1, llm_slug: "openai", weight: 1, is_active: true, mappings: [] }],
          },
        ],
      },
    },
  },
};

const renderForm = (who) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={who}>
          <ModelRouterForm />
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const fillRequired = () => {
  fireEvent.change(screen.getByLabelText(/^Name/), { target: { value: "Prod" } });
  fireEvent.click(screen.getByRole("button", { name: "Add Pool" }));
  fireEvent.change(screen.getByLabelText(/^Pool Name/), { target: { value: "all" } });
  fireEvent.click(screen.getByRole("button", { name: "Add Vendor" }));
};

describe("ModelRouterForm token authentication", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    resetWorkspaceNames();
    mockParams = {};
    stored = { enabled: false, issuer_ids: [], allow_app_keys: false };
    useEdition.mockReturnValue({ isEnterprise: true });
    apiClient.get.mockImplementation((url) => {
      const ta = tokenAuthResponse(url, stored);
      if (ta) return ta;
      if (url === "/llms") return Promise.resolve({ data: { data: [{ id: 1, attributes: { name: "OpenAI", slug: "openai" } }] } });
      if (url === "/model-routers/3") return Promise.resolve(storedRouter);
      return Promise.resolve({ data: { data: [] }, headers: {} });
    });
    apiClient.post.mockResolvedValue({ data: { data: { id: "9", attributes: {} } } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "3", attributes: {} } } });
    apiClient.put.mockResolvedValue({ data: { data: { catalogues: [] } } });
  });

  it("a Workspace editor creates a router with token auth and an issuer", async () => {
    renderForm(editorW1);
    await waitFor(() => expect(screen.getByTestId("workspace-select")).toHaveTextContent("W1"));
    fillRequired();
    expect(tokenSwitch()).toBeEnabled();
    fireEvent.click(tokenSwitch());
    await pickIssuer("Okta");
    fireEvent.click(screen.getByRole("button", { name: "Create" }));

    await waitFor(() => expect(tokenAuthPuts("/model-routers/9/token-auth")).toHaveLength(1));
    expect(tokenAuthPuts("/model-routers/9/token-auth")[0]).toEqual({ enabled: true, issuer_ids: [2], allow_app_keys: false });
  });

  it("reports a refused token authentication after the router is saved", async () => {
    mockParams = { id: "3" };
    apiClient.put.mockImplementation((url) =>
      url.endsWith("/token-auth")
        ? Promise.reject({ response: { status: 400, data: { errors: [{ detail: "issuer 9 does not exist" }] } } })
        : Promise.resolve({ data: { data: { catalogues: [] } } }),
    );
    renderForm(editorW1);
    await screen.findByDisplayValue("Prod");
    await waitFor(() => expect(tokenSwitch()).toBeEnabled());
    fireEvent.click(tokenSwitch());
    fireEvent.click(screen.getByRole("button", { name: "Update" }));
    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(mockNavigate.mock.calls[0][1].state.snackbar).toEqual({
      message: "Model Router saved, but token authentication was not saved: issuer 9 does not exist",
      severity: "warning",
    });
  });

  it("is read-only without model-routers write in its Workspace", async () => {
    mockParams = { id: "3" };
    stored = { enabled: true, issuer_ids: [], allow_app_keys: false };
    renderForm(readerW1);
    await waitFor(() => expect(tokenSwitch()).toBeChecked());
    expect(tokenSwitch()).toBeDisabled();
  });

  it("is hidden in the Community Edition", async () => {
    useEdition.mockReturnValue({ isEnterprise: false });
    mockParams = { id: "3" };
    renderForm(editorW1);
    await screen.findByDisplayValue("Prod");
    expect(screen.queryByTestId("token-auth-section")).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith("/model-routers/3/token-auth");
  });
});
