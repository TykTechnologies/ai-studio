import React from "react";
import { render, screen, fireEvent, waitFor, within, cleanup } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import { AppTokenClientPanel } from "./AppTokenClient";
import { usePermissions } from "../../context/PermissionsContext";
import { TOKEN_ISSUERS } from "../../../test-utils/tokenAuth";

// The OAuth client panel of the App detail page (TAS-51): bind, change and
// remove the client in place, the conflict with a link to the App holding
// the client, and the approval banner of an auto-provisioned App.

jest.mock("../../context/PermissionsContext", () => ({
  usePermissions: jest.fn(),
}));
jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../../../components/common/Icon", () => (props) => <div data-testid="mock-icon">{props.name}</div>);

const stored = {
  app_id: 7,
  issuer_id: 1,
  tenant_id: "t1",
  client_id: "c1",
  approval_status: "approved",
  auto_provisioned: false,
  issuer: TOKEN_ISSUERS[0],
};
const pending = {
  ...stored,
  approval_status: "pending",
  auto_provisioned: true,
  provisioned_permissions: ["billing.read"],
  provisioned_template_ids: [2, 3],
};

let binding;
let identities; // the App's bindings of every kind
const notFound = () => Promise.reject({ response: { status: 404, data: { errors: [{ detail: "Not found" }] } } });

beforeEach(() => {
  jest.clearAllMocks();
  binding = stored;
  identities = [];
  usePermissions.mockReturnValue({ isAdmin: false, can: () => true, canIn: () => true, canAnywhere: () => true });
  apiClient.get.mockImplementation((url) => {
    if (url === "/apps/7/bindings") return Promise.resolve({ data: { data: identities } });
    if (url === "/apps/7/token-binding") return binding ? Promise.resolve({ data: { data: binding } }) : notFound();
    if (url === "/token-auth/issuer-options") return Promise.resolve({ data: { data: TOKEN_ISSUERS } });
    if (url === "/apps/2") return Promise.resolve({ data: { data: { id: "2", attributes: { name: "Billing template" } } } });
    if (url === "/apps/3") return Promise.reject({ response: { status: 403 } });
    return Promise.resolve({ data: { data: [] } });
  });
  apiClient.put.mockImplementation((url, body) => Promise.resolve({ data: { data: { ...stored, ...body } } }));
  apiClient.delete.mockResolvedValue({ status: 204 });
  apiClient.post.mockResolvedValue({ data: { data: {} } });
});

const renderPanel = (props = {}) => {
  const onApproved = jest.fn();
  const onRejected = jest.fn();
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <AppTokenClientPanel appId="7" canWrite canApprove canReject onApproved={onApproved} onRejected={onRejected} {...props} />
      </MemoryRouter>
    </ThemeProvider>,
  );
  return { onApproved, onRejected };
};

const panel = () => screen.getByTestId("token-client-panel");

it("binds a client to an App without one", async () => {
  binding = null;
  renderPanel();
  await waitFor(() => expect(within(panel()).getByLabelText("Client ID")).toBeEnabled());
  fireEvent.mouseDown(within(panel()).getByLabelText("Issuer"));
  fireEvent.click(await screen.findByRole("option", { name: "Okta" }));
  fireEvent.change(within(panel()).getByLabelText("Tenant ID"), { target: { value: " t9 " } });
  fireEvent.change(within(panel()).getByLabelText("Client ID"), { target: { value: "c9" } });
  fireEvent.click(within(panel()).getByRole("button", { name: "Save client" }));
  await waitFor(() =>
    expect(apiClient.put).toHaveBeenCalledWith("/apps/7/token-binding", { issuer_id: 2, tenant_id: "t9", client_id: "c9" }),
  );
  expect(await within(panel()).findByText(/Saved\./)).toBeInTheDocument();
});

it("asks for the tenant id instead of sending a client without it", async () => {
  binding = null;
  renderPanel();
  await waitFor(() => expect(within(panel()).getByLabelText("Client ID")).toBeEnabled());
  expect(within(panel()).getByText(/tenant claim .* Required\./)).toBeInTheDocument();
  fireEvent.mouseDown(within(panel()).getByLabelText("Issuer"));
  fireEvent.click(await screen.findByRole("option", { name: "Entra" }));
  fireEvent.change(within(panel()).getByLabelText("Client ID"), { target: { value: "c9" } });
  fireEvent.click(within(panel()).getByRole("button", { name: "Save client" }));
  expect(await screen.findByTestId("token-client-error")).toHaveTextContent("enter the tenant id and the client id");
  expect(apiClient.put).not.toHaveBeenCalled();
});

it("changes and removes the stored client", async () => {
  renderPanel();
  await waitFor(() => expect(within(panel()).getByLabelText("Client ID")).toHaveValue("c1"));
  fireEvent.change(within(panel()).getByLabelText("Client ID"), { target: { value: "c2" } });
  fireEvent.click(within(panel()).getByRole("button", { name: "Save client" }));
  await waitFor(() =>
    expect(apiClient.put).toHaveBeenCalledWith("/apps/7/token-binding", { issuer_id: 1, tenant_id: "t1", client_id: "c2" }),
  );

  await waitFor(() => expect(within(panel()).getByRole("button", { name: "Remove client" })).toBeEnabled());
  fireEvent.click(within(panel()).getByRole("button", { name: "Remove client" }));
  fireEvent.click(within(panel()).getByRole("button", { name: "Save client" }));
  await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/apps/7/token-binding"));
});

it("names the App holding the client, with a link to it", async () => {
  apiClient.put.mockRejectedValue({
    response: { status: 409, data: { errors: [{ detail: 'the client is already bound to App "Billing" (id 12)', meta: { app_id: 12 } }] } },
  });
  renderPanel();
  await waitFor(() => expect(within(panel()).getByLabelText("Client ID")).toHaveValue("c1"));
  fireEvent.change(within(panel()).getByLabelText("Client ID"), { target: { value: "taken" } });
  fireEvent.click(within(panel()).getByRole("button", { name: "Save client" }));
  const error = await screen.findByTestId("token-client-error");
  expect(error).toHaveTextContent('already bound to App "Billing"');
  expect(within(error).getByRole("link", { name: "Open that App" })).toHaveAttribute("href", "/admin/apps/12");
});

it("shows a reader the client read-only, with the issuer's name", async () => {
  renderPanel({ canWrite: false });
  await waitFor(() => expect(panel()).toHaveTextContent("Entra, tenant t1, client c1"));
  expect(within(panel()).queryByRole("button", { name: "Save client" })).not.toBeInTheDocument();
  expect(apiClient.get).not.toHaveBeenCalledWith("/token-auth/issuer-options");
});

it("approves a pending App from its banner", async () => {
  binding = pending;
  const { onApproved } = renderPanel();
  const banner = await screen.findByTestId("token-client-pending");
  expect(within(banner).getByText("billing.read")).toBeInTheDocument();
  expect(await within(banner).findByRole("link", { name: "Billing template" })).toHaveAttribute("href", "/admin/apps/2");
  expect(within(banner).getByRole("link", { name: "App 3" })).toBeInTheDocument();

  binding = { ...pending, approval_status: "approved" };
  fireEvent.click(within(banner).getByRole("button", { name: "Approve" }));
  await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/apps/7/token-binding/approve"));
  await waitFor(() => expect(onApproved).toHaveBeenCalled());
  await waitFor(() => expect(screen.queryByTestId("token-client-pending")).not.toBeInTheDocument());
});

it("asks before rejecting, then rejects", async () => {
  binding = pending;
  const { onRejected } = renderPanel();
  const banner = await screen.findByTestId("token-client-pending");
  fireEvent.click(within(banner).getByRole("button", { name: "Reject" }));
  expect(await screen.findByText("Reject this App?")).toBeInTheDocument();
  expect(apiClient.post).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Reject and delete" }));
  await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/apps/7/token-binding/reject"));
  await waitFor(() => expect(onRejected).toHaveBeenCalled());
});

it("shows a pending App's banner without actions to a reader", async () => {
  binding = pending;
  renderPanel({ canWrite: false, canApprove: false, canReject: false });
  const banner = await screen.findByTestId("token-client-pending");
  expect(within(banner).queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
  expect(within(banner).queryByRole("button", { name: "Reject" })).not.toBeInTheDocument();
});

it("offers Approve only with canApprove and Reject only with canReject", async () => {
  binding = pending;
  renderPanel({ canApprove: false });
  let banner = await screen.findByTestId("token-client-pending");
  expect(within(banner).queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
  expect(within(banner).getByRole("button", { name: "Reject" })).toBeInTheDocument();
  cleanup();

  renderPanel({ canReject: false });
  banner = await screen.findByTestId("token-client-pending");
  expect(within(banner).getByRole("button", { name: "Approve" })).toBeInTheDocument();
  expect(within(banner).queryByRole("button", { name: "Reject" })).not.toBeInTheDocument();
});

it("approves an agent registered in the portal without a client", async () => {
  binding = null;
  const { onApproved } = renderPanel({ awaitingPortalApproval: true, projectAgent: true });
  const banner = await screen.findByTestId("token-client-pending");
  await waitFor(() => expect(banner).toHaveTextContent(/registered in the portal with a generated key and awaits/));
  expect(within(banner).queryByText("Templates:")).not.toBeInTheDocument();
  expect(within(banner).getByRole("link", { name: "See the agent's identity" })).toHaveAttribute("href", "/admin/agent-identities/7");
  await waitFor(() => expect(within(banner).getByRole("button", { name: "Approve" })).toBeEnabled());
  fireEvent.click(within(banner).getByRole("button", { name: "Approve" }));
  await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/apps/7/token-binding/approve"));
  await waitFor(() => expect(onApproved).toHaveBeenCalled());
});

it("approves an agent whose pending SPIFFE ID was removed", async () => {
  binding = null;
  renderPanel({ awaitingPortalApproval: true });
  const banner = await screen.findByTestId("token-client-pending");
  await waitFor(() => expect(banner).toHaveTextContent(/The identity this agent awaited approval for is no longer pending/));
  expect(within(banner).getByRole("button", { name: "Approve" })).toBeEnabled();
});

it("does not name the identity of a portal agent when it cannot be read", async () => {
  binding = null;
  const get = apiClient.get.getMockImplementation();
  apiClient.get.mockImplementation((url) => (url === "/apps/7/bindings" ? Promise.reject(new Error("down")) : get(url)));
  renderPanel({ awaitingPortalApproval: true });
  const banner = await screen.findByTestId("token-client-pending");
  await waitFor(() => expect(within(banner).getByRole("button", { name: "Approve" })).toBeEnabled());
  expect(banner).toHaveTextContent(/with a SPIFFE ID or a generated key/);
});

it("lets only an administrator approve a SPIFFE ID, and anyone who may reject it do so", async () => {
  binding = null;
  identities = [{ id: 1, kind: "spiffe", value: "spiffe://example.org/w", approval_status: "pending" }];
  renderPanel({ awaitingPortalApproval: true });
  let banner = await screen.findByTestId("token-client-pending");
  expect(await within(banner).findByText("An administrator must approve a SPIFFE ID.")).toBeInTheDocument();
  expect(banner).toHaveTextContent("spiffe://example.org/w");
  expect(within(banner).getByRole("button", { name: "Approve" })).toBeDisabled();
  expect(within(banner).getByRole("button", { name: "Reject" })).toBeEnabled();
  cleanup();

  usePermissions.mockReturnValue({ isAdmin: true, can: () => true, canIn: () => true, canAnywhere: () => true });
  renderPanel({ awaitingPortalApproval: true });
  banner = await screen.findByTestId("token-client-pending");
  await waitFor(() => expect(within(banner).getByRole("button", { name: "Approve" })).toBeEnabled());
  expect(within(banner).queryByText("An administrator must approve a SPIFFE ID.")).not.toBeInTheDocument();
});

it("still asks for the SPIFFE ID's approval when the agent has a client already", async () => {
  binding = stored;
  identities = [{ id: 1, kind: "spiffe", value: "spiffe://example.org/w", approval_status: "pending" }];
  renderPanel({ awaitingPortalApproval: true });
  const banner = await screen.findByTestId("token-client-pending");
  await waitFor(() => expect(banner).toHaveTextContent("spiffe://example.org/w"));
  expect(within(banner).getByRole("button", { name: "Approve" })).toBeDisabled();
});

it("says a project's agent is revoked, not deleted, when it is rejected", async () => {
  binding = null;
  const { onRejected } = renderPanel({ awaitingPortalApproval: true, projectAgent: true });
  const banner = await screen.findByTestId("token-client-pending");
  fireEvent.click(within(banner).getByRole("button", { name: "Reject" }));
  expect(await screen.findByText(/revokes the agent permanently/)).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Reject and revoke" }));
  await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/apps/7/token-binding/reject"));
  await waitFor(() => expect(onRejected).toHaveBeenCalled());
});

it("calls an agent an agent when it is rejected", async () => {
  binding = null;
  renderPanel({ awaitingPortalApproval: true, agent: true });
  fireEvent.click(within(await screen.findByTestId("token-client-pending")).getByRole("button", { name: "Reject" }));
  expect(await screen.findByText("Reject this agent?")).toBeInTheDocument();
  expect(screen.getByText("Rejecting deletes the agent. Its key or client stays refused.")).toBeInTheDocument();
});

it("does not call a client registered in the portal auto-provisioned", async () => {
  binding = { ...stored, approval_status: "pending" };
  renderPanel();
  const banner = await screen.findByTestId("token-client-pending");
  expect(banner).toHaveTextContent(/registered in the portal for the client below/);
  expect(within(banner).getByTestId("token-client-identity")).toHaveTextContent("Client ID: c1Issuer: Entra (entra)Tenant: t1");
  expect(within(banner).queryByText("Permissions:")).not.toBeInTheDocument();
});

it("shows no banner for an App that awaits nothing", async () => {
  binding = null;
  renderPanel();
  await waitFor(() => expect(apiClient.get).toHaveBeenCalledWith("/apps/7/token-binding"));
  expect(screen.queryByTestId("token-client-pending")).not.toBeInTheDocument();
});

describe("an agent that registered with a Workload Authorization Grant", () => {
  const admin = { isAdmin: true, can: () => true, canIn: () => true, canAnywhere: () => true };
  beforeEach(() => {
    binding = { ...pending, origin: "wag", tenant_id: "https://idp/", client_id: "spiffe://example.org/bill\u202eing\u200b" };
  });

  it("is named in the banner with its hidden characters shown", async () => {
    usePermissions.mockReturnValue(admin);
    renderPanel({ agent: true });
    const banner = await screen.findByTestId("token-client-pending");
    const sub = within(banner).getByTestId("identity-client");
    expect(sub).toHaveTextContent("spiffe://example.org/billbidi control RLO U+202Eingzero-width ZWSP U+200B");
    expect(banner.textContent).not.toMatch(/[\u202e\u200b]/);
    expect(within(banner).getByTestId("identity-tenant").textContent).toBe("https://idp/");
    expect(banner).toHaveTextContent("Issuer: Entra (entra)");
    expect(within(banner).getByRole("button", { name: "Approve" })).toBeEnabled();
  });

  it("is approved by an administrator only", async () => {
    renderPanel({ agent: true });
    const banner = await screen.findByTestId("token-client-pending");
    expect(within(banner).getByText("An administrator must approve an agent that uses Workload Authorization Grants.")).toBeInTheDocument();
    expect(within(banner).getByRole("button", { name: "Approve" })).toBeDisabled();
    expect(within(banner).getByRole("button", { name: "Reject" })).toBeEnabled();
  });

  it("is kept and revoked when it is rejected", async () => {
    const { onRejected } = renderPanel({ agent: true });
    fireEvent.click(within(await screen.findByTestId("token-client-pending")).getByRole("button", { name: "Reject" }));
    expect(await screen.findByText(/revokes the agent permanently\. Its client stays refused until/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Reject and revoke" }));
    await waitFor(() => expect(onRejected).toHaveBeenCalledWith(true));
  });
});
