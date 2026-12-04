import React from "react";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import ToolForm from "./ToolForm";
import apiClient from "../../utils/apiClient";
import { useEdition } from "../../context/EditionContext";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import { resetWorkspaceNames } from "../workspaces/workspaceFields";
import {
  resolveMetadataSchema,
  getMetadataVocabularies,
  getMetadataUsers,
  validateObjectMetadata,
} from "../../services/governedMetadataService";
import { appKeysSwitch, pickIssuer, tokenAuthPuts, tokenAuthResponse, tokenSwitch } from "../../../test-utils/tokenAuth";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../../context/EditionContext");
jest.mock("../../hooks/useSystemFeatures", () => ({ __esModule: true, default: () => ({ features: {} }) }));
jest.mock("../../services/governedMetadataService", () => ({
  ...jest.requireActual("../../services/governedMetadataService"),
  resolveMetadataSchema: jest.fn(),
  getMetadataVocabularies: jest.fn(),
  getMetadataUsers: jest.fn(),
  validateObjectMetadata: jest.fn(),
}));
jest.mock("../../../components/common/Icon", () => {
  return function MockIcon(props) {
    return <div data-testid="mock-icon">{props.name}</div>;
  };
});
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


// TAS-51 task 11: the tool editor's Token authentication section.

const identity = (attributes) => ({ id: "9", attributes: { has_admin_access: true, permissions: [], ...attributes } });
const editorW1 = identity({
  rbac_enabled: true,
  workspaces: [{ id: 2, name: "W1", permissions: ["tools:read", "tools:write"] }],
});
const readerW1 = identity({
  rbac_enabled: true,
  workspaces: [{ id: 2, name: "W1", permissions: ["tools:read"] }],
});

const storedTool = {
  data: {
    data: {
      id: "7",
      governed_metadata: {},
      attributes: {
        name: "weather", description: "Forecasts", tool_type: "REST", oas_spec: "",
        privacy_score: 40, active: false, operations: [], file_stores: [], filters: [], namespace: "",
        rest_access_enabled: true, mcp_access_enabled: false, workspace_id: 2,
      },
    },
  },
};

let stored;

const renderForm = (who) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={who}>
          <ToolForm />
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

describe("ToolForm token authentication", () => {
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
      if (url === "/filters") return Promise.resolve({ data: [] });
      if (url === "/tools/7") return Promise.resolve(storedTool);
      if (url === "/tools/7/operations") return Promise.resolve({ data: { data: { operations: [] } } });
      return Promise.resolve({ data: { data: [] } });
    });
    apiClient.post.mockResolvedValue({ data: { data: { id: "11" } } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "7" } } });
    apiClient.put.mockResolvedValue({ data: {} });
    apiClient.delete.mockResolvedValue({ data: {} });
    resolveMetadataSchema.mockResolvedValue({ fields: [], enforcement: "advisory" });
    getMetadataVocabularies.mockResolvedValue([]);
    getMetadataUsers.mockResolvedValue([]);
    validateObjectMetadata.mockResolvedValue({ valid: true, errors: [], warnings: [] });
    Element.prototype.scrollIntoView = jest.fn();
  });

  it("a Workspace editor creates a tool with token auth, an issuer and App keys", async () => {
    renderForm(editorW1);
    await waitFor(() => expect(screen.getByTestId("workspace-select")).toHaveTextContent("W1"));
    fireEvent.change(await screen.findByLabelText(/^Name/), { target: { value: "Time" } });
    fireEvent.change(screen.getByLabelText(/^Description/), { target: { value: "Clock" } });
    expect(tokenSwitch()).toBeEnabled();
    fireEvent.click(tokenSwitch());
    await pickIssuer("Okta");
    fireEvent.click(appKeysSwitch());
    fireEvent.click(screen.getByRole("button", { name: "Add tool" }));

    await waitFor(() => expect(tokenAuthPuts("/tools/11/token-auth")).toHaveLength(1));
    expect(tokenAuthPuts("/tools/11/token-auth")[0]).toEqual({ enabled: true, issuer_ids: [2], allow_app_keys: true });
    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(mockNavigate.mock.calls[0][1].state.snackbar.severity).toBe("success");
  });

  it("loads the stored value on Edit, read-only without tools write in the tool's Workspace", async () => {
    mockParams = { id: "7" };
    stored = { enabled: true, issuer_ids: [1], allow_app_keys: false };
    renderForm(readerW1);
    await waitFor(() => expect(tokenSwitch()).toBeChecked());
    expect(tokenSwitch()).toBeDisabled();
    expect(screen.getByRole("button", { name: "Entra" })).toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith("/token-auth/issuer-options");
  });

  it("is hidden in the Community Edition", async () => {
    useEdition.mockReturnValue({ isEnterprise: false });
    mockParams = { id: "7" };
    renderForm(editorW1);
    await screen.findByDisplayValue("weather");
    expect(screen.queryByTestId("token-auth-section")).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith("/tools/7/token-auth");
  });
});
