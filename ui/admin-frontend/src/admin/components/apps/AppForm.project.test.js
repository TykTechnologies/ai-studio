import React from "react";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import AppForm from "./AppForm";
import apiClient, { appToolAPI } from "../../utils/apiClient";
import { useEdition } from "../../context/EditionContext";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import { resetWorkspaceNames } from "../workspaces/workspaceFields";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
  appToolAPI: { listAvailableTools: jest.fn() },
}));
jest.mock("../../context/EditionContext");
jest.mock("../../hooks/useSystemFeatures", () => ({
  __esModule: true,
  default: () => ({ features: {} }),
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

// Projects (TAS-79): a member App's managed fields are read-only with a
// banner linking its project; an ordinary App may be pinned ("Charge to
// project") by a caller with apps:publish and projects:read in its Workspace.

const identity = (perms) => ({
  id: "9",
  attributes: {
    has_admin_access: true,
    permissions: [],
    rbac_enabled: true,
    workspaces: [{ id: 2, name: "W1", permissions: perms }],
  },
});
const publisher = identity(["apps:read", "apps:write", "apps:publish", "projects:read"]);
const noProjects = identity(["apps:read", "apps:write", "apps:publish"]);

const stored = (extra) => ({
  data: {
    data: {
      id: "5",
      attributes: {
        name: "Sales bot",
        description: "",
        user_id: 1,
        llm_ids: [],
        datasource_ids: [],
        tool_ids: [],
        monthly_budget: null,
        budget_start_date: null,
        namespace: "",
        metadata: {},
        workspace_id: 2,
        ...extra,
      },
    },
  },
});

const projects = {
  data: {
    data: [
      { id: "7", attributes: { name: "Atlas", budget_code: "CC-7" } },
      { id: "8", attributes: { name: "Borealis", budget_code: "CC-8" } },
    ],
  },
};

const renderForm = (who) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={who}>
          <AppForm />
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const sentAttributes = () => apiClient.patch.mock.calls.find((c) => String(c[0]).startsWith("/apps"))[1].data.attributes;

let app;

describe("AppForm projects", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    resetWorkspaceNames();
    mockParams = { id: "5" };
    app = stored({});
    useEdition.mockReturnValue({ isEnterprise: true });
    apiClient.get.mockImplementation((url) => {
      if (url === "/users") return Promise.resolve({ data: { data: [{ id: "1", attributes: { name: "Ada" } }] } });
      if (url === "/apps/5") return Promise.resolve(app);
      if (url === "/projects") return Promise.resolve(projects);
      return Promise.resolve({ data: { data: [] } });
    });
    appToolAPI.listAvailableTools.mockResolvedValue({ data: { data: [] } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5" } } });
    jest.spyOn(console, "error").mockImplementation(() => {});
  });

  afterEach(() => {
    console.error.mockRestore();
  });

  it("a member App shows the project banner, locks its managed fields and never sends project_id", async () => {
    app = stored({ project_id: 7, budget_code: "CC-7", managed_by_project: true });
    renderForm(publisher);
    expect(await screen.findByTestId("managed-by-project-banner")).toHaveTextContent("Managed by project");
    expect(screen.getByTestId("managed-by-project-link")).toHaveAttribute("href", "/admin/projects/7");
    await waitFor(() => expect(screen.getByLabelText(/^Name/)).toHaveValue("Sales bot"));
    expect(screen.getByLabelText(/^Name/)).toBeDisabled();
    screen.getAllByTestId("relationship-picker").forEach((p) => expect(p).toHaveAttribute("data-disabled", "true"));
    expect(screen.queryByTestId("app-project-select")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const sent = sentAttributes();
    expect(sent).not.toHaveProperty("project_id");
    expect(sent).not.toHaveProperty("managed_by_project");
    expect(sent).not.toHaveProperty("budget_code");
  });

  it("an ordinary App: an unchanged pin is not sent, unpinning sends null", async () => {
    app = stored({ project_id: 7, budget_code: "CC-7", managed_by_project: false });
    renderForm(publisher);
    const select = await screen.findByTestId("app-project-select");
    await waitFor(() => expect(select).toHaveTextContent("Atlas (CC-7)"));
    // "None" stands in the empty field, so the label never sits on it.
    expect(document.getElementById("app-project-label")).toHaveAttribute("data-shrink", "true");
    expect(document.getElementById("appform-user-label")).toHaveTextContent("*");
    expect(screen.queryByTestId("managed-by-project-banner")).not.toBeInTheDocument();
    expect(apiClient.get).toHaveBeenCalledWith("/projects", { params: { status: "active", page_size: 500, workspace_id: 2 } });

    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(sentAttributes()).not.toHaveProperty("project_id");

    apiClient.patch.mockClear();
    fireEvent.mouseDown(screen.getByRole("combobox", { name: "Charge to project" }));
    fireEvent.click(await screen.findByRole("option", { name: "None" }));
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(sentAttributes().project_id).toBeNull();
  });

  it("pinning an unpinned App sends the project id", async () => {
    renderForm(publisher);
    await screen.findByTestId("app-project-select");
    fireEvent.mouseDown(screen.getByRole("combobox", { name: "Charge to project" }));
    fireEvent.click(await screen.findByRole("option", { name: "Borealis (CC-8)" }));
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(sentAttributes().project_id).toBe(8);
  });

  it("without projects:read there is no pin field", async () => {
    renderForm(noProjects);
    await waitFor(() => expect(screen.getByLabelText(/^Name/)).toHaveValue("Sales bot"));
    expect(screen.queryByTestId("app-project-select")).not.toBeInTheDocument();
  });

  it("Community Edition has no pin field", async () => {
    useEdition.mockReturnValue({ isEnterprise: false });
    renderForm(publisher);
    await waitFor(() => expect(screen.getByLabelText(/^Name/)).toHaveValue("Sales bot"));
    expect(screen.queryByTestId("app-project-select")).not.toBeInTheDocument();
  });
});
