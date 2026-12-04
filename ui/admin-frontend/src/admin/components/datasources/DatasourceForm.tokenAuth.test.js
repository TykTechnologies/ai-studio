import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import DatasourceForm from "./DatasourceForm";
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
import { pickIssuer, tokenAuthPuts, tokenAuthResponse, tokenSwitch } from "../../../test-utils/tokenAuth";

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
// The embedder picker has its own tests; here it only has to set an id.
jest.mock("../embedders/EmbedderPicker", () => ({
  __esModule: true,
  default: ({ onChange }) => (
    <button type="button" onClick={() => onChange("3", { id: 3, attributes: { name: "Docs embedder" } })}>
      Pick embedder
    </button>
  ),
}));
const mockNavigate = jest.fn();
let mockParams = {};
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
  useParams: () => mockParams,
}));

// TAS-51 task 11: the data source editor's Token authentication section.

const identity = (attributes) => ({ id: "9", attributes: { has_admin_access: true, permissions: [], ...attributes } });
const editorW1 = identity({
  rbac_enabled: true,
  workspaces: [{ id: 2, name: "W1", permissions: ["datasources:read", "datasources:write"] }],
});
const readerW1 = identity({
  rbac_enabled: true,
  workspaces: [{ id: 2, name: "W1", permissions: ["datasources:read"] }],
});

const storedDatasource = {
  id: "4",
  governed_metadata: {},
  attributes: {
    name: "docs", short_description: "d", long_description: "", icon: "", url: "", privacy_score: 10, user_id: 1, tags: [],
    db_conn_string: "", db_source_type: "qdrant", db_conn_api_key: "", db_name: "",
    embedder_id: 3, embedder_name: "Docs embedder", active: false, namespace: "", files: [], workspace_id: 2,
  },
};

let stored;

const renderForm = (who) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={who}>
          <DatasourceForm />
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const pickOption = async (label, optionIndex = 0) => {
  fireEvent.mouseDown(screen.getByRole("combobox", { name: label }));
  const listbox = await screen.findByRole("listbox");
  fireEvent.click(within(listbox).getAllByRole("option")[optionIndex]);
};

describe("DatasourceForm token authentication", () => {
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
      if (url === "/datasources/4") return Promise.resolve({ data: { data: storedDatasource } });
      if (url === "/users") return Promise.resolve({ data: { data: [{ id: 1, attributes: { name: "Alice", email: "a@x.io" } }] } });
      if (url === "/vendors/vector-stores") return Promise.resolve({ data: { data: ["qdrant"] } });
      return Promise.resolve({ data: { data: [] } });
    });
    apiClient.post.mockResolvedValue({ data: { data: { id: "11" } } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "4" } } });
    apiClient.put.mockResolvedValue({ data: {} });
    resolveMetadataSchema.mockResolvedValue({ fields: [], enforcement: "advisory" });
    getMetadataVocabularies.mockResolvedValue([]);
    getMetadataUsers.mockResolvedValue([]);
    validateObjectMetadata.mockResolvedValue({ valid: true, errors: [], warnings: [] });
    Element.prototype.scrollIntoView = jest.fn();
  });

  it("a Workspace editor creates a data source with token auth and an issuer", async () => {
    renderForm(editorW1);
    await waitFor(() => expect(screen.getByTestId("workspace-select")).toHaveTextContent("W1"));
    fireEvent.change(await screen.findByLabelText(/^Name/), { target: { value: "Wiki" } });
    await pickOption(/^User/);
    await pickOption(/^Vector Database Type/);
    fireEvent.click(screen.getByRole("button", { name: "Pick embedder" }));
    expect(tokenSwitch()).toBeEnabled();
    fireEvent.click(tokenSwitch());
    await pickIssuer("Entra");
    fireEvent.click(screen.getByRole("button", { name: /add data source/i }));

    await waitFor(() => expect(tokenAuthPuts("/datasources/11/token-auth")).toHaveLength(1));
    expect(tokenAuthPuts("/datasources/11/token-auth")[0]).toEqual({ enabled: true, issuer_ids: [1], allow_app_keys: false });
  });

  it("saves a change on Edit and leaves an unchanged value alone", async () => {
    mockParams = { id: "4" };
    stored = { enabled: true, issuer_ids: [1], allow_app_keys: false };
    renderForm(editorW1);
    await waitFor(() => expect(tokenSwitch()).toBeChecked());
    fireEvent.click(tokenSwitch());
    fireEvent.click(screen.getByRole("button", { name: /update data source/i }));
    await waitFor(() => expect(tokenAuthPuts("/datasources/4/token-auth")).toHaveLength(1));
    expect(tokenAuthPuts("/datasources/4/token-auth")[0]).toEqual({ enabled: false, issuer_ids: [1], allow_app_keys: false });
  });

  it("is read-only without datasources write in its Workspace", async () => {
    mockParams = { id: "4" };
    stored = { enabled: true, issuer_ids: [], allow_app_keys: true };
    renderForm(readerW1);
    await waitFor(() => expect(tokenSwitch()).toBeChecked());
    expect(tokenSwitch()).toBeDisabled();
  });

  it("is hidden in the Community Edition", async () => {
    useEdition.mockReturnValue({ isEnterprise: false });
    mockParams = { id: "4" };
    renderForm(editorW1);
    await screen.findByDisplayValue("docs");
    expect(screen.queryByTestId("token-auth-section")).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith("/datasources/4/token-auth");
  });
});
