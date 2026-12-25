import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../utils/testTheme";
import AppList from "./AppList";
import apiClient from "../utils/apiClient";
import { useIsEnterprise } from "../context/EditionContext";

// The Apps list's token client parts (TAS-51): the "Pending approval"
// filter and the badges, in the Enterprise Edition only.

jest.mock("../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), delete: jest.fn() },
}));
jest.mock("../context/EditionContext", () => ({ useIsEnterprise: jest.fn() }));
jest.mock("../components/rbac/Can", () => ({ children }) => (
  <>{typeof children === "function" ? children(true) : children}</>
));
jest.mock("../context/PermissionsContext", () => ({
  usePermissions: () => ({ rbacEnabled: false, can: () => true, canIn: () => true, canAnywhere: () => true }),
}));
jest.mock("../../components/common/Icon", () => (props) => <div data-testid="mock-icon">{props.name}</div>);
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => jest.fn(),
}));

const app = (id, name, tokenClient, extra = {}) => ({
  id,
  attributes: { name, description: "", user_id: 1, credential_id: 11, credential_active: false, is_active: false, token_client: tokenClient, ...extra },
});
const all = [
  app("1", "Plain App"),
  app("2", "Pending App", { approval_status: "pending", auto_provisioned: true }),
  app("3", "Bound App", { approval_status: "approved", auto_provisioned: false }),
];

const renderList = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <AppList />
      </MemoryRouter>
    </ThemeProvider>,
  );

const appCalls = () => apiClient.get.mock.calls.filter((c) => c[0] === "/apps");

beforeEach(() => {
  jest.clearAllMocks();
  apiClient.get.mockImplementation((url, config) => {
    if (url === "/apps") {
      const data = config?.params?.token_approval === "pending" ? [all[1]] : all;
      return Promise.resolve({ data: { data }, headers: { "x-total-count": String(data.length), "x-total-pages": "1" } });
    }
    if (url === "/users") return Promise.resolve({ data: { data: [{ id: "1", attributes: { name: "Ada" } }] } });
    return Promise.resolve({ data: { data: [] }, headers: {} });
  });
});

it("filters to Apps awaiting approval and badges pending and auto-provisioned Apps", async () => {
  useIsEnterprise.mockReturnValue(true);
  renderList();
  const pendingRow = await screen.findByRole("row", { name: /Pending App/ });
  expect(within(pendingRow).getByText("Pending approval")).toBeInTheDocument();
  expect(within(pendingRow).getByText("Auto-provisioned")).toBeInTheDocument();
  const boundRow = screen.getByRole("row", { name: /Bound App/ });
  expect(within(boundRow).queryByText("Pending approval")).not.toBeInTheDocument();
  expect(within(boundRow).queryByText("Auto-provisioned")).not.toBeInTheDocument();
  expect(appCalls()[0][1].params.token_approval).toBeUndefined();

  fireEvent.click(screen.getByRole("checkbox", { name: "Pending approval" }));
  await waitFor(() => expect(screen.queryByText("Plain App")).not.toBeInTheDocument());
  expect(appCalls().at(-1)[1].params).toEqual(expect.objectContaining({ token_approval: "pending", page: 1 }));
  expect(screen.getByText("Pending App")).toBeInTheDocument();
  expect(screen.queryByText("Bound App")).not.toBeInTheDocument();
});

it("badges an agent registered in the portal without a client while it awaits approval", async () => {
  useIsEnterprise.mockReturnValue(true);
  const agent = app("4", "Portal Agent", undefined, { awaiting_portal_approval: true });
  apiClient.get.mockImplementation((url) =>
    Promise.resolve({ data: { data: url === "/apps" ? [all[0], agent] : [] }, headers: { "x-total-count": "2", "x-total-pages": "1" } }),
  );
  renderList();
  const row = await screen.findByRole("row", { name: /Portal Agent/ });
  expect(within(row).getByText("Pending approval")).toBeInTheDocument();
  expect(within(row).queryByText("Auto-provisioned")).not.toBeInTheDocument();
  expect(within(screen.getByRole("row", { name: /Plain App/ })).queryByText("Pending approval")).not.toBeInTheDocument();
});

it("has no pending filter in the Community Edition", async () => {
  useIsEnterprise.mockReturnValue(false);
  renderList();
  await screen.findByText("Plain App");
  expect(screen.queryByRole("checkbox", { name: "Pending approval" })).not.toBeInTheDocument();
});
