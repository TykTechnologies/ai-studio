import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import { PermissionsProvider } from "../../context/PermissionsContext";
import AppForm from "./AppForm";
import apiClient, { appToolAPI } from "../../utils/apiClient";
import { useEdition } from "../../context/EditionContext";
import { TOKEN_ISSUERS } from "../../../test-utils/tokenAuth";
import { UnsavedChangesProvider, useUnsavedChanges } from "../../../components/unsaved-changes";

const DirtyProbe = () => {
  const { isDirty } = useUnsavedChanges();
  return <span data-testid="registry-dirty">{String(isDirty)}</span>;
};

// The App form's OAuth client section (TAS-51): saved right after the App,
// on Create and Edit; hidden in the Community Edition.

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
  appToolAPI: { listAvailableTools: jest.fn() },
}));
jest.mock("../../context/EditionContext");
jest.mock("../../hooks/useSystemFeatures", () => ({ __esModule: true, default: () => ({ features: {} }) }));
jest.mock("../../../components/common/Icon", () => (props) => <div data-testid="mock-icon">{props.name}</div>);
jest.mock("../common/relationship-picker", () => require("../../../test-utils/component-mocks").relationshipPickerMock);

const mockNavigate = jest.fn();
let mockParams = {};
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
  useParams: () => mockParams,
}));

const appPayload = {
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
        credential_id: 9,
      },
    },
  },
};
const stored = { app_id: 5, issuer_id: 1, tenant_id: "t1", client_id: "c1", approval_status: "approved", issuer: TOKEN_ISSUERS[0] };
let binding;

const identity = { id: "1", attributes: { has_admin_access: true, rbac_enabled: true, permissions: ["plugins:read", "groups:read"] } };

const renderForm = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={identity}>
          <AppForm />
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const section = () => screen.getByTestId("token-client-section");
const conflict = {
  response: { status: 409, data: { errors: [{ detail: 'the client is already bound to App "Billing" (id 12)', meta: { app_id: 12 } }] } },
};

beforeEach(() => {
  jest.clearAllMocks();
  mockParams = { id: "5" };
  binding = stored;
  useEdition.mockReturnValue({ isEnterprise: true });
  apiClient.get.mockImplementation((url) => {
    if (url === "/users") return Promise.resolve({ data: { data: [{ id: "1", attributes: { name: "Test Admin" } }] } });
    if (url === "/apps/5") return Promise.resolve(appPayload);
    if (url === "/credentials/9") return Promise.resolve({ data: { data: { id: "9", attributes: { key_id: "k", secret: "s", active: true } } } });
    if (url === "/apps/5/token-binding") {
      return binding ? Promise.resolve({ data: { data: binding } }) : Promise.reject({ response: { status: 404 } });
    }
    if (url === "/token-auth/issuer-options") return Promise.resolve({ data: { data: TOKEN_ISSUERS } });
    return Promise.resolve({ data: { data: [] } });
  });
  appToolAPI.listAvailableTools.mockResolvedValue({ data: { data: [] } });
  apiClient.patch.mockResolvedValue({ data: { data: { id: "5" } } });
  apiClient.post.mockResolvedValue({ data: { data: { id: "6" } } });
  apiClient.put.mockImplementation((url, body) => Promise.resolve({ data: { data: body } }));
  apiClient.delete.mockResolvedValue({ status: 204 });
});

const pickIssuer = async (name) => {
  fireEvent.mouseDown(within(section()).getByLabelText("Issuer"));
  fireEvent.click(await screen.findByRole("option", { name }));
};

it("binds the client right after creating the App", async () => {
  mockParams = {};
  renderForm();
  await screen.findByTestId("token-client-section");
  fireEvent.change(screen.getByLabelText(/^Name/), { target: { value: "New app" } });
  fireEvent.mouseDown(screen.getByLabelText(/User/));
  fireEvent.click(await screen.findByRole("option", { name: "Test Admin" }));
  await pickIssuer("Entra");
  fireEvent.change(within(section()).getByLabelText("Tenant ID"), { target: { value: "t7" } });
  fireEvent.change(within(section()).getByLabelText("Client ID"), { target: { value: "c7" } });
  fireEvent.click(screen.getByRole("button", { name: "Add app" }));

  await waitFor(() =>
    expect(apiClient.put).toHaveBeenCalledWith("/apps/6/token-binding", { issuer_id: 1, tenant_id: "t7", client_id: "c7" }),
  );
  expect(apiClient.post.mock.invocationCallOrder[0]).toBeLessThan(apiClient.put.mock.invocationCallOrder[0]);
  await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/admin/apps", expect.anything()));
});

it("opens the new App with a warning when its client is refused", async () => {
  mockParams = {};
  apiClient.put.mockRejectedValue(conflict);
  renderForm();
  await screen.findByTestId("token-client-section");
  fireEvent.change(screen.getByLabelText(/^Name/), { target: { value: "New app" } });
  fireEvent.mouseDown(screen.getByLabelText(/User/));
  fireEvent.click(await screen.findByRole("option", { name: "Test Admin" }));
  await pickIssuer("Entra");
  fireEvent.change(within(section()).getByLabelText("Tenant ID"), { target: { value: "t1" } });
  fireEvent.change(within(section()).getByLabelText("Client ID"), { target: { value: "taken" } });
  fireEvent.click(screen.getByRole("button", { name: "Add app" }));

  await waitFor(() =>
    expect(mockNavigate).toHaveBeenCalledWith("/admin/apps/6", {
      state: { snackbar: { message: expect.stringMatching(/^App created, but the OAuth client was not saved: .*Billing/), severity: "warning" } },
    }),
  );
});

it("changes the client on Edit, and shows a conflict with a link to the other App", async () => {
  renderForm();
  await waitFor(() => expect(within(section()).getByLabelText("Client ID")).toHaveValue("c1"));
  apiClient.put.mockRejectedValueOnce(conflict);
  fireEvent.change(within(section()).getByLabelText("Client ID"), { target: { value: "taken" } });
  fireEvent.click(screen.getByRole("button", { name: "Update app" }));

  const error = await screen.findByTestId("token-client-error");
  expect(error).toHaveTextContent('already bound to App "Billing"');
  expect(within(error).getByRole("link", { name: "Open that App" })).toHaveAttribute("href", "/admin/apps/12");
  expect(mockNavigate).not.toHaveBeenCalled();

  fireEvent.change(within(section()).getByLabelText("Client ID"), { target: { value: "c2" } });
  fireEvent.click(screen.getByRole("button", { name: "Update app" }));
  await waitFor(() =>
    expect(apiClient.put).toHaveBeenLastCalledWith("/apps/5/token-binding", { issuer_id: 1, tenant_id: "t1", client_id: "c2" }),
  );
  await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/admin/apps", expect.anything()));
});

it("keeps a refused client's edit guarded after the App is saved", async () => {
  apiClient.put.mockRejectedValue(conflict);
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={identity}>
          <UnsavedChangesProvider>
            <AppForm />
            <DirtyProbe />
          </UnsavedChangesProvider>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );
  await waitFor(() => expect(within(section()).getByLabelText("Client ID")).toHaveValue("c1"));
  expect(screen.getByTestId("registry-dirty")).toHaveTextContent("false");
  fireEvent.change(within(section()).getByLabelText("Client ID"), { target: { value: "taken" } });
  await waitFor(() => expect(screen.getByTestId("registry-dirty")).toHaveTextContent("true"));
  fireEvent.click(screen.getByRole("button", { name: "Update app" }));
  await screen.findByTestId("token-client-error");
  expect(apiClient.patch).toHaveBeenCalled();
  expect(screen.getByTestId("registry-dirty")).toHaveTextContent("true");
});

it("removes the client on Edit", async () => {
  renderForm();
  await waitFor(() => expect(within(section()).getByLabelText("Client ID")).toHaveValue("c1"));
  fireEvent.click(within(section()).getByRole("button", { name: "Remove client" }));
  fireEvent.click(screen.getByRole("button", { name: "Update app" }));
  await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/apps/5/token-binding"));
  expect(apiClient.put).not.toHaveBeenCalled();
});

it("leaves an unchanged client alone and points a pending App to its page", async () => {
  binding = { ...stored, approval_status: "pending" };
  renderForm();
  await waitFor(() => expect(within(section()).getByLabelText("Client ID")).toHaveValue("c1"));
  expect(within(section()).getByRole("link", { name: /Approve or reject it/ })).toHaveAttribute("href", "/admin/apps/5");
  fireEvent.click(screen.getByRole("button", { name: "Update app" }));
  await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
  expect(apiClient.put).not.toHaveBeenCalled();
  expect(apiClient.delete).not.toHaveBeenCalled();
});

it("has no OAuth client section in the Community Edition", async () => {
  useEdition.mockReturnValue({ isEnterprise: false });
  renderForm();
  await screen.findByDisplayValue("Sales bot");
  expect(screen.queryByTestId("token-client-section")).not.toBeInTheDocument();
  expect(apiClient.get).not.toHaveBeenCalledWith("/apps/5/token-binding");
});
