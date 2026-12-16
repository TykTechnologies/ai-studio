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
import { tokenAuthResponse } from "../../../test-utils/tokenAuth";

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
jest.mock("../embedders/EmbedderPicker", () => ({ __esModule: true, default: () => null }));
const mockNavigate = jest.fn();
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
  useParams: () => ({ id: "4" }),
}));

const admin = { id: "9", attributes: { has_admin_access: true, is_admin: true, rbac_enabled: true, permissions: ["*"] } };

const storedDatasource = {
  id: "4",
  governed_metadata: {},
  attributes: {
    name: "docs", short_description: "d", long_description: "", icon: "", url: "", privacy_score: 10, user_id: 1, tags: [],
    db_conn_string: "", db_source_type: "qdrant", db_conn_api_key: "", db_name: "",
    embedder_id: 3, embedder_name: "Docs embedder", active: false, namespace: "", files: [], workspace_id: null,
    identity_requirements: { min_assurance: "", require_subject: "verified_or_asserted", max_delegation_depth: 0, required_acr: "" },
  },
};

const renderForm = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={admin}>
          <DatasourceForm />
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const sent = () => apiClient.patch.mock.calls.find((c) => c[0] === "/datasources/4")[1].data.attributes;

// TAS-123 (znqr.37): the data source's identity requirements.
describe("DatasourceForm identity requirements", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    resetWorkspaceNames();
    apiClient.get.mockImplementation((url) => {
      const ta = tokenAuthResponse(url, { enabled: false, issuer_ids: [], allow_app_keys: false });
      if (ta) return ta;
      if (url === "/datasources/4") return Promise.resolve({ data: { data: storedDatasource } });
      if (url === "/users") return Promise.resolve({ data: { data: [{ id: 1, attributes: { name: "Alice", email: "a@x.io" } }] } });
      if (url === "/vendors/vector-stores") return Promise.resolve({ data: { data: ["qdrant"] } });
      return Promise.resolve({ data: { data: [] } });
    });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "4" } } });
    apiClient.put.mockResolvedValue({ data: {} });
    resolveMetadataSchema.mockResolvedValue({ fields: [], enforcement: "advisory" });
    getMetadataVocabularies.mockResolvedValue([]);
    getMetadataUsers.mockResolvedValue([]);
    validateObjectMetadata.mockResolvedValue({ valid: true, errors: [], warnings: [] });
    Element.prototype.scrollIntoView = jest.fn();
  });

  it("Enterprise: sends the stored requirements with a change", async () => {
    useEdition.mockReturnValue({ isEnterprise: true });
    renderForm();
    const section = await screen.findByTestId("identity-requirements-section");
    fireEvent.click(within(section).getByText("Identity requirements"));
    await waitFor(() => expect(within(section).getByRole("combobox", { name: /Subject/ })).toHaveTextContent(/one an Agent may assert/));
    fireEvent.change(within(section).getByLabelText(/Required authentication context/), { target: { value: " mfa  hwk " } });
    fireEvent.click(screen.getByRole("button", { name: /update data source/i }));

    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(sent().identity_requirements).toEqual({
      min_assurance: "",
      require_subject: "verified_or_asserted",
      max_delegation_depth: 0,
      required_acr: "mfa hwk",
    });
  });

  it("Community: no section, and no requirements sent", async () => {
    useEdition.mockReturnValue({ isEnterprise: false });
    renderForm();
    await waitFor(() => expect(screen.getByDisplayValue("docs")).toBeInTheDocument());
    expect(screen.queryByTestId("identity-requirements-section")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /update data source/i }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(JSON.stringify(sent())).not.toContain("identity_requirements");
  });
});
