import React from "react";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import EdgeTokenList from "./EdgeTokenList";

let mockMultiTenant = false;
jest.mock("../../hooks/useSystemFeatures", () => ({
  __esModule: true,
  default: () => ({ features: { hub_spoke_multi_tenant: mockMultiTenant } }),
}));

let mockCanExecute = true;
jest.mock("../../context/PermissionsContext", () => ({
  usePermissions: () => ({ can: (perm) => perm !== "edges:execute" || mockCanExecute }),
}));

jest.mock("../../services/edgeGatewayService", () => ({
  __esModule: true,
  default: {
    listEdgeTokens: jest.fn(),
    createEdgeToken: jest.fn(),
    revokeEdgeToken: jest.fn(),
  },
}));
const edgeGatewayService = require("../../services/edgeGatewayService").default;

const token = (id, extra = {}) => ({
  id,
  name: `token ${id}`,
  namespace: "default",
  prefix: `edg_${id}`,
  createdBy: 1,
  createdAt: "2026-12-01T10:00:00Z",
  lastUsedAt: null,
  revokedAt: null,
  ...extra,
});

const renderList = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <EdgeTokenList />
    </ThemeProvider>
  );

beforeEach(() => {
  jest.clearAllMocks();
  mockMultiTenant = false;
  mockCanExecute = true;
});

test("lists tokens by prefix, never a token value, with their status", async () => {
  edgeGatewayService.listEdgeTokens.mockResolvedValue([
    token("aaaa", { lastUsedAt: "2026-12-02T10:00:00Z" }),
    token("bbbb", { revokedAt: "2026-12-03T10:00:00Z" }),
  ]);
  renderList();
  const rows = await screen.findAllByTestId("edge-token-row");
  expect(rows).toHaveLength(2);
  expect(within(rows[0]).getByText("edg_aaaa_…")).toBeInTheDocument();
  expect(within(rows[0]).getByText("Active")).toBeInTheDocument();
  expect(within(rows[0]).getByTestId("edge-token-revoke")).toBeInTheDocument();
  expect(within(rows[1]).getByText("Revoked")).toBeInTheDocument();
  expect(within(rows[1]).queryByTestId("edge-token-revoke")).not.toBeInTheDocument();
  // Community Edition: no namespace column.
  expect(screen.queryByText("Namespace")).not.toBeInTheDocument();
});

test("creates a token and shows it once", async () => {
  edgeGatewayService.listEdgeTokens.mockResolvedValue([]);
  edgeGatewayService.createEdgeToken.mockResolvedValue({ token: "edg_cccc_secret", edgeToken: token("cccc") });
  renderList();
  await screen.findByText("No edge tokens");

  await userEvent.click(screen.getByTestId("edge-token-create"));
  // Community Edition: default namespace only, so no namespace field.
  expect(screen.queryByTestId("edge-token-namespace")).not.toBeInTheDocument();
  const submit = screen.getByTestId("edge-token-create-submit");
  expect(submit).toBeDisabled();
  await userEvent.type(screen.getByTestId("edge-token-name"), "eu edges");
  await userEvent.click(submit);

  expect(edgeGatewayService.createEdgeToken).toHaveBeenCalledWith({ name: "eu edges", namespace: "" });
  expect(await screen.findByTestId("edge-token-plaintext-value")).toHaveTextContent("edg_cccc_secret");
  expect(screen.getByText(/shown only once/)).toBeInTheDocument();
  expect(edgeGatewayService.listEdgeTokens).toHaveBeenCalledTimes(2);

  // Dismissed, the token is gone for good.
  await userEvent.click(within(screen.getByTestId("edge-token-plaintext")).getByLabelText("Close"));
  expect(screen.queryByText("edg_cccc_secret")).not.toBeInTheDocument();
});

test("Enterprise: a token is created for the namespace entered", async () => {
  mockMultiTenant = true;
  edgeGatewayService.listEdgeTokens.mockResolvedValue([token("aaaa", { namespace: "tenant-a" })]);
  edgeGatewayService.createEdgeToken.mockResolvedValue({ token: "edg_dddd_secret", edgeToken: token("dddd") });
  renderList();
  const row = await screen.findByTestId("edge-token-row");
  expect(within(row).getByText("tenant-a")).toBeInTheDocument();

  await userEvent.click(screen.getByTestId("edge-token-create"));
  await userEvent.type(screen.getByTestId("edge-token-name"), "t");
  await userEvent.type(screen.getByTestId("edge-token-namespace"), "tenant-b");
  await userEvent.click(screen.getByTestId("edge-token-create-submit"));
  expect(edgeGatewayService.createEdgeToken).toHaveBeenCalledWith({ name: "t", namespace: "tenant-b" });
});

test("shows the API's error when creating fails, and no token", async () => {
  edgeGatewayService.listEdgeTokens.mockResolvedValue([]);
  edgeGatewayService.createEdgeToken.mockRejectedValue(new Error("namespace \"x\": multi-tenant namespaces require Enterprise Edition"));
  renderList();
  await screen.findByText("No edge tokens");
  await userEvent.click(screen.getByTestId("edge-token-create"));
  await userEvent.type(screen.getByTestId("edge-token-name"), "t");
  await userEvent.click(screen.getByTestId("edge-token-create-submit"));
  expect(await screen.findByText(/require Enterprise Edition/)).toBeInTheDocument();
  expect(screen.queryByTestId("edge-token-plaintext")).not.toBeInTheDocument();
});

test("revokes a token after confirmation", async () => {
  edgeGatewayService.listEdgeTokens.mockResolvedValue([token("aaaa")]);
  edgeGatewayService.revokeEdgeToken.mockResolvedValue(token("aaaa", { revokedAt: "2026-12-04T10:00:00Z" }));
  renderList();
  await userEvent.click(await screen.findByTestId("edge-token-revoke"));
  expect(screen.getByText(/disconnected at their next heartbeat/)).toBeInTheDocument();
  expect(edgeGatewayService.revokeEdgeToken).not.toHaveBeenCalled();
  await userEvent.click(screen.getByTestId("edge-token-revoke-confirm"));
  await waitFor(() => expect(edgeGatewayService.revokeEdgeToken).toHaveBeenCalledWith("aaaa"));
  await waitFor(() => expect(edgeGatewayService.listEdgeTokens).toHaveBeenCalledTimes(2));
});

test("without edges:execute there is no create or revoke", async () => {
  mockCanExecute = false;
  edgeGatewayService.listEdgeTokens.mockResolvedValue([token("aaaa")]);
  renderList();
  await screen.findByTestId("edge-token-row");
  expect(screen.queryByTestId("edge-token-create")).not.toBeInTheDocument();
  expect(screen.queryByTestId("edge-token-revoke")).not.toBeInTheDocument();
});
