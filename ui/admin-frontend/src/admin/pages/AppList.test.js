import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../utils/testTheme";
import AppList from "./AppList";
import apiClient from "../utils/apiClient";

jest.mock("../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), delete: jest.fn() },
}));
// Can gates the Add button (it no longer wraps the table).
jest.mock("../components/rbac/Can", () => ({ children }) => (
  <>{typeof children === "function" ? children(true) : children}</>
));
// The row actions are gated in each App's Workspace (Workspaces E4); this
// suite is about status labels, so the caller holds everything.
jest.mock("../context/PermissionsContext", () => ({
  usePermissions: () => ({ rbacEnabled: false, can: () => true, canIn: () => true, canAnywhere: () => true }),
}));
let mockEnterprise = true;
jest.mock("../context/EditionContext", () => ({ useIsEnterprise: () => mockEnterprise }));
jest.mock("../../components/common/Icon", () => (props) => <div data-testid="mock-icon">{props.name}</div>);
const mockNavigate = jest.fn();
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
}));

const apps = [
  { id: "1", attributes: { name: "Approved App", description: "", user_id: 1, credential_id: 11, credential_active: true } },
  { id: "2", attributes: { name: "Waiting App", description: "", user_id: 1, credential_id: 12, credential_active: false, monthly_budget: 25, budget_period: "weekly" } },
  { id: "3", attributes: { name: "Bare App", description: "", user_id: 1, credential_id: null, credential_active: null } },
  { id: "4", attributes: { name: "Off App", description: "", user_id: 1, credential_id: 11, credential_active: true, is_active: false } },
];

const renderList = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <AppList />
      </MemoryRouter>
    </ThemeProvider>,
  );

describe("AppList status labels and approval", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockEnterprise = true;
    apiClient.get.mockImplementation((url) => {
      if (url === "/apps") return Promise.resolve({ data: { data: apps }, headers: { "x-total-count": "4", "x-total-pages": "1" } });
      if (url === "/credentials") // no longer requested by the list; kept so an accidental call is harmless
        return Promise.resolve({
          data: {
            data: [
              { id: "11", attributes: { active: true } },
              { id: "12", attributes: { active: false } },
            ],
          },
        });
      if (url === "/users") return Promise.resolve({ data: { data: [{ id: "1", attributes: { name: "Ada" } }] } });
      return Promise.resolve({ data: { data: [] }, headers: {} });
    });
    apiClient.patch.mockResolvedValue({ data: {} });
  });

  const rowFor = async (name) => {
    await screen.findByText(name);
    return screen.getByRole("row", { name: new RegExp(name) });
  };

  it("uses the Active / Awaiting approval / No credential / Disabled labels", async () => {
    renderList();
    await waitFor(() => expect(within(screen.getByRole("row", { name: /Approved App/ })).getByText("Active")).toBeInTheDocument());
    expect(within(await rowFor("Waiting App")).getByText("Awaiting approval")).toBeInTheDocument();
    expect(within(await rowFor("Bare App")).getByText("No credential")).toBeInTheDocument();
    // A switched-off App is Disabled whatever its credential says, as in the portal.
    expect(within(await rowFor("Off App")).getByText("Disabled")).toBeInTheDocument();
    expect(screen.queryByText("Approved")).not.toBeInTheDocument();
    expect(screen.queryByText("Inactive")).not.toBeInTheDocument();
    expect(screen.queryByText("Pending")).not.toBeInTheDocument();
  });

  it("offers Approve credentials only for apps awaiting approval and activates the credential", async () => {
    renderList();
    const waiting = await rowFor("Waiting App");
    expect(screen.getByRole("columnheader", { name: /Budget/ })).toBeInTheDocument();
    await waitFor(() => expect(within(waiting).getByText("Awaiting approval")).toBeInTheDocument());
    fireEvent.click(within(waiting).getByRole("button"));
    fireEvent.click(await screen.findByRole("menuitem", { name: /Approve credentials/ }));
    // C-M9: the approval shows the budget the App will run with first.
    const dialog = await screen.findByTestId("approve-credentials-dialog");
    expect(within(dialog).getByText(/Budget: \$25\.00 \/ week/)).toBeInTheDocument();
    expect(apiClient.patch).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole("button", { name: "Approve Credentials" }));
    await waitFor(() =>
      expect(apiClient.patch).toHaveBeenCalledWith("/credentials/12", {
        data: { type: "credentials", attributes: { active: true } },
      }),
    );
    expect(await screen.findByText("App credentials approved")).toBeInTheDocument();
  });

  it("shows no budget in the Community Edition, which enforces none", async () => {
    mockEnterprise = false;
    renderList();
    const waiting = await rowFor("Waiting App");
    expect(screen.queryByRole("columnheader", { name: /Budget/ })).not.toBeInTheDocument();
    expect(waiting).not.toHaveTextContent("$25.00");
    fireEvent.click(within(waiting).getByRole("button"));
    fireEvent.click(await screen.findByRole("menuitem", { name: /Approve credentials/ }));
    const dialog = await screen.findByTestId("approve-credentials-dialog");
    expect(dialog).toHaveTextContent('Approve credentials for "Waiting App"?');
    expect(dialog).toHaveTextContent("The app can use the API at once.");
    expect(dialog).not.toHaveTextContent(/budget/i);
  });

  it("shows an App without a budget as No limit when approving it", async () => {
    apiClient.get.mockImplementation((url) => {
      if (url === "/apps")
        return Promise.resolve({
          data: { data: [{ id: "5", attributes: { name: "Unlimited App", description: "", user_id: 1, credential_id: 15, credential_active: false, monthly_budget: null } }] },
          headers: { "x-total-count": "1", "x-total-pages": "1" },
        });
      return Promise.resolve({ data: { data: [] } });
    });
    renderList();
    const row = await rowFor("Unlimited App");
    expect(within(row).getByText("No limit")).toBeInTheDocument();
    fireEvent.click(within(row).getByRole("button"));
    fireEvent.click(await screen.findByRole("menuitem", { name: /Approve credentials/ }));
    const dialog = await screen.findByTestId("approve-credentials-dialog");
    expect(within(dialog).getByText(/Budget: No limit/)).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(apiClient.patch).not.toHaveBeenCalled();
  });

  it.each([
    ["a suspended agent as such", {}, "Agent suspended"],
    [
      "a project's agent that waits for its approval as Awaiting approval",
      { managed_by_project: true, project_id: 3, metadata: { governance_flags: { oauth2_pending_approval: { value: "true" } } } },
      "Awaiting approval",
    ],
  ])("shows %s, without Approve credentials", async (_, attributes, label) => {
    apiClient.get.mockImplementation((url) =>
      url === "/apps"
        ? Promise.resolve({
            data: { data: [{ id: "6", attributes: { name: "Bot App", description: "", user_id: 1, credential_id: 16, credential_active: false, kind: "agent", agent_status: "suspended", ...attributes } }] },
            headers: { "x-total-count": "1", "x-total-pages": "1" },
          })
        : Promise.resolve({ data: { data: [] } }),
    );
    renderList();
    const row = await rowFor("Bot App");
    expect(within(row).getByText(label)).toBeInTheDocument();
    fireEvent.click(within(row).getByRole("button"));
    expect(await screen.findByRole("menuitem", { name: /Edit app/ })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: /Approve credentials/ })).not.toBeInTheDocument();
  });

  it("does not offer Approve credentials on an approved app", async () => {
    renderList();
    const approved = await rowFor("Approved App");
    await waitFor(() => expect(within(approved).getByText("Active")).toBeInTheDocument());
    fireEvent.click(within(approved).getByRole("button"));
    await screen.findByRole("menuitem", { name: /Disable credentials/ });
    expect(screen.queryByRole("menuitem", { name: /Approve credentials/ })).not.toBeInTheDocument();
  });
});
