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

describe("agents that registered with a Workload Authorization Grant", () => {
  // App names hold only the end of a long sub, so these two share one.
  const end = "/ns/payments/sa/billing-reconciliation-agent";
  const wag = (id, clientId, tenant = "https://idp.example.com") =>
    app(
      id,
      "Auto: LLMs [\u2026/sa/billing-reconciliation-agent]",
      { approval_status: "pending", auto_provisioned: true, origin: "wag", issuer: { id: 1, name: "Agent IdP", slug: "agent-idp", enabled: true }, tenant_id: tenant, client_id: clientId },
      { kind: "agent", description: 'Agent registered. Unverified name given by the agent: "<b>Billing</b>"' },
    );
  const show = async (...apps) => {
    useIsEnterprise.mockReturnValue(true);
    apiClient.get.mockImplementation((url) =>
      Promise.resolve({ data: { data: url === "/apps" ? apps : [] }, headers: { "x-total-count": String(apps.length), "x-total-pages": "1" } }),
    );
    renderList();
    return screen.findAllByTestId("token-client-identity");
  };

  it("shows the whole sub, the issuer and the tenant, so two with one name differ", async () => {
    const subs = [`spiffe://prod.example.org${end}`, `spiffe://test.example.org${end}`];
    const [one, two] = await show(wag("5", subs[0]), wag("6", subs[1]));
    expect(within(one).getByTestId("identity-client").textContent).toBe(subs[0]);
    expect(within(two).getByTestId("identity-client").textContent).toBe(subs[1]);
    expect(one).toHaveTextContent("Issuer: Agent IdP (agent-idp)");
    expect(one).toHaveTextContent("Tenant: https://idp.example.com");
  });

  it("shows the tenant exactly as stored", async () => {
    const [one, two] = await show(wag("5", "agent-1", "https://idp"), wag("6", "agent-1", "https://idp/"));
    expect(within(one).getByTestId("identity-tenant").textContent).toBe("https://idp");
    expect(within(two).getByTestId("identity-tenant").textContent).toBe("https://idp/");
  });

  it("marks characters that cannot be seen or look like others in the sub and the tenant", async () => {
    const [one] = await show(wag("5", "agent\u202e-1\u200b", "\u0430cme"));
    expect(within(one).getByTestId("identity-client")).toHaveTextContent("agentbidi control RLO U+202E-1zero-width ZWSP U+200B");
    expect(within(one).getByTestId("identity-tenant")).toHaveTextContent("\u0430 U+0430cme");
    expect(one.textContent).not.toMatch(/[\u202e\u200b]/);
  });

  it("shows the nickname as text, labelled unverified", async () => {
    await show(wag("5", "agent-1"));
    expect(screen.getByText(/Unverified name given by the agent: "<b>Billing<\/b>"/)).toBeInTheDocument();
  });

  it("says in the approve dialog which of two agents with one name it is", async () => {
    const subs = [`spiffe://prod.example.org${end}`, `spiffe://test.example.org${end}`];
    // As a project's agent waits: its App is on and its key off.
    const waiting = (id, sub) => {
      const a = wag(id, sub, "https://idp.example.com/");
      return { ...a, attributes: { ...a.attributes, is_active: true } };
    };
    await show(waiting("5", subs[0]), waiting("6", subs[1]));
    fireEvent.click(screen.getAllByRole("button", { name: /^Actions for/ })[1]);
    fireEvent.click(await screen.findByRole("menuitem", { name: /Approve credentials/ }));
    const dialog = within(await screen.findByTestId("approve-credentials-dialog"));
    expect(dialog.getByTestId("identity-client").textContent).toBe(subs[1]);
    expect(dialog.getByTestId("identity-tenant").textContent).toBe("https://idp.example.com/");
    expect(dialog.getByTestId("token-client-identity")).toHaveTextContent("Issuer: Agent IdP (agent-idp)");
  });

  it("names no client once it is approved", async () => {
    useIsEnterprise.mockReturnValue(true);
    renderList();
    await screen.findByRole("row", { name: /Bound App/ });
    expect(within(screen.getByRole("row", { name: /Bound App/ })).queryByTestId("token-client-identity")).not.toBeInTheDocument();
  });
});
