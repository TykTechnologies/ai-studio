import React from "react";
import { screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { renderWithRoutesAndTheme } from "../../test-utils/render-with-theme";
import MCPServerDetail from "./MCPServerDetail";
import apiClient from "../utils/apiClient";

jest.mock("../utils/apiClient");

jest.mock("../context/PermissionsContext", () => ({
  usePermissions: () => ({
    can: () => true,
    canAny: () => true,
    canAll: () => true,
    isFullAdmin: true,
    hasAdminAccess: true,
    rbacEnabled: false,
  }),
}));

const definition = { openapi: "3.0.3", "x-tyk-api-gateway": { info: { id: "mcp-1" }, upstream: { url: "https://w.example.com" }, middleware: { global: { transformRequestHeaders: { add: [{ name: "Authorization", value: "***" }] } } } } };

const server = {
  id: 7,
  connection_id: 1,
  connection_name: "Prod",
  tyk_api_id: "mcp-1",
  name: "Weather",
  slug: "weather",
  kind: "remote",
  listen_path: "/weather/",
  endpoint_url: "https://gw.example.com/weather/mcp",
  auth_mode: "auth_token",
  auth_details: {},
  primitives: [],
  gateway_tags: { enabled: false, tags: [] },
  dashboard_state: "active",
  origin: "studio",
  privacy_score: 10,
  is_active: false,
  brokerable: false,
  lock_version: 1,
  definition: JSON.stringify(definition),
  definition_hash: "hash-1",
  tool_catalogue_ids: [2],
  tool_catalogues: [{ id: 2, name: "Ops tools" }],
  bundle: [],
};

const catalogues = {
  data: [
    { id: "2", type: "ToolCatalogue", attributes: { name: "Ops tools" } },
    { id: "3", type: "ToolCatalogue", attributes: { name: "Research" } },
  ],
};

const renderDetail = () =>
  renderWithRoutesAndTheme(null, {
    initialEntry: "/admin/mcp-servers/7",
    routes: [
      { path: "/admin/mcp-servers/:id", element: <MCPServerDetail /> },
      { path: "/admin/mcp-servers", element: <div data-testid="list-page" /> },
    ],
  });

const mockGets = (srv = server, mode = "full", kind = "dashboard") => {
  apiClient.get.mockImplementation((path) => {
    if (path === "/mcp-servers/7") return Promise.resolve({ data: srv });
    if (path === "/tyk-connections/1/policies") return Promise.resolve({ data: [] });
    if (path === "/tyk-connections/1") return Promise.resolve({ data: { id: 1, name: "Prod", status: "active", effective_mode: mode, kind } });
    if (path === "/tool-catalogues") return Promise.resolve({ data: catalogues });
    return Promise.reject(new Error("unexpected " + path));
  });
};

const mockGetsWithPolicies = (policies) => {
  const base = apiClient.get.getMockImplementation();
  apiClient.get.mockImplementation((path) => (path === "/tyk-connections/1/policies" ? Promise.resolve({ data: policies }) : base(path)));
};

describe("MCPServerDetail registration controls", () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it("validates and pushes an edited definition with the loaded hash", async () => {
    mockGets();
    apiClient.post.mockImplementation((path) => {
      if (path.endsWith("?dry_run=1")) return Promise.resolve({ data: { definition: {}, warnings: ["Consumer authentication changes from auth_token to keyless; minted keys are re-evaluated."] } });
      return Promise.resolve({ data: { server: { ...server, definition_hash: "hash-2", upstream_url: "https://w2.example.com" }, warnings: [] } });
    });
    renderDetail();

    const editor = await screen.findByTestId("definition-editor");
    expect(editor.value).toContain('"***"');
    const edited = { ...definition, "x-tyk-api-gateway": { ...definition["x-tyk-api-gateway"], upstream: { url: "https://w2.example.com" } } };
    fireEvent.change(editor, { target: { value: JSON.stringify(edited) } });
    fireEvent.click(screen.getByTestId("validate-definition"));
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/mcp-servers/7/push?dry_run=1", { definition: edited, expected_hash: "hash-1", confirm_dashboard_origin: false }));
    expect(await screen.findByText(/minted keys are re-evaluated/)).toBeInTheDocument();

    fireEvent.click(screen.getByTestId("push-definition"));
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/mcp-servers/7/push", { definition: edited, expected_hash: "hash-1", confirm_dashboard_origin: false }));
    expect(await screen.findByText("Pushed to the Dashboard")).toBeInTheDocument();
  });

  it("sends the accepted upstream audience only with token exchange and when confirmed", async () => {
    mockGets({ ...server, auth_mode: "oauth21" });
    apiClient.post.mockRejectedValueOnce({ response: { data: { errors: [{ detail: "accept it first" }] } } });
    apiClient.post.mockResolvedValue({ data: { definition: {}, warnings: [] } });
    renderDetail();
    const editor = await screen.findByTestId("definition-editor");
    expect(screen.queryByTestId("accept-upstream-audience")).not.toBeInTheDocument();
    const exchanging = (audience, enabled = true) => ({
      ...definition,
      info: { ...definition.info, description: 'about "tokenExchange"' },
      "x-tyk-api-gateway": {
        ...definition["x-tyk-api-gateway"],
        server: { authentication: { securitySchemes: { oauth21: { tokenExchange: { enabled, providers: [{ defaultTarget: { audience } }] } } } } },
      },
    });
    fireEvent.change(editor, { target: { value: JSON.stringify(exchanging("api://a", false)) } });
    expect(screen.queryByTestId("accept-upstream-audience")).not.toBeInTheDocument();
    const edited = exchanging("api://a");
    fireEvent.change(editor, { target: { value: JSON.stringify(edited) } });
    expect(screen.getByTestId("accept-audience-box")).toHaveTextContent("tokens issued for api://a");
    const body = { definition: edited, expected_hash: "hash-1", confirm_dashboard_origin: false };
    fireEvent.click(screen.getByTestId("validate-definition"));
    await waitFor(() => expect(apiClient.post).toHaveBeenLastCalledWith("/mcp-servers/7/push?dry_run=1", body));
    expect(await screen.findByTestId("definition-error")).toHaveTextContent("accept it first");
    await waitFor(() => expect(screen.getByTestId("validate-definition")).toBeEnabled());
    fireEvent.click(screen.getByTestId("accept-upstream-audience"));
    fireEvent.click(screen.getByTestId("validate-definition"));
    await waitFor(() => expect(apiClient.post).toHaveBeenLastCalledWith("/mcp-servers/7/push?dry_run=1", { ...body, accept_upstream_audience: true }));
    expect(screen.queryByTestId("definition-error")).not.toBeInTheDocument();
    // Without an audience there is nothing to accept.
    fireEvent.change(editor, { target: { value: JSON.stringify(exchanging(undefined)) } });
    expect(screen.queryByTestId("accept-upstream-audience")).not.toBeInTheDocument();
    // Another audience needs a new confirmation.
    fireEvent.change(editor, { target: { value: JSON.stringify(exchanging("api://b")) } });
    expect(screen.getByTestId("accept-upstream-audience")).not.toBeChecked();
    fireEvent.change(editor, { target: { value: "{" } });
    expect(screen.queryByTestId("accept-upstream-audience")).not.toBeInTheDocument();
  });

  // The server page and the editor go by the same condition: who is told to
  // accept the audience with a push has the checkbox for it.
  it.each([
    ["a server of AI Studio", {}, "full", "dashboard", true, true],
    ["a submitted server", { origin: "submission" }, "full", "dashboard", true, true],
    ["another sign-in method", { auth_mode: "auth_token" }, "full", "dashboard", true, false],
    ["a proxy made on the Dashboard", { origin: "dashboard" }, "full", "dashboard", true, false],
    ["a server on a Gateway connection", {}, "full", "gateway", true, false],
    ["a proxy made on a Gateway", { origin: "gateway" }, "full", "gateway", false, false],
    ["a connection that is not in full mode", {}, "broker", "dashboard", false, false],
  ])("offers the audience choice only where a push can take it: %s", async (_, over, mode, kind, edits, offered) => {
    const upstream_identity = { mode: "token_exchange", providers: [{ name: "corp", token_endpoint: "https://idp/token", grant_type: "token-exchange", audience: "api://a" }] };
    mockGets({ ...server, auth_mode: "oauth21", origin: "studio", upstream_identity, auth_details: { token_validation: { audiences: ["https://gw/own"] } }, ...over }, mode, kind);
    renderDetail();
    const told = await screen.findByTestId("audience-not-accepted");
    await waitFor(() => expect(!!screen.queryByTestId("definition-editor")).toBe(edits));
    await waitFor(() => expect(told).toHaveTextContent(offered ? "Accept it when you push the definition." : "JWT scheme at Tyk."));
    if (!edits) return;
    const editor = screen.getByTestId("definition-editor");
    const doc = { "x-tyk-api-gateway": { server: { authentication: { securitySchemes: { oauth21: { tokenExchange: { enabled: true, providers: [{ defaultTarget: { audience: "api://a" } }] } } } } } } };
    fireEvent.change(editor, { target: { value: JSON.stringify(doc) } });
    expect(!!screen.queryByTestId("accept-upstream-audience")).toBe(offered);
  });

  it("shows a refused validation or push at the editor until the next attempt", async () => {
    mockGets();
    const refuse = (detail) => apiClient.post.mockRejectedValueOnce({ response: { data: { errors: [{ detail }] } } });
    renderDetail();
    const editor = await screen.findByTestId("definition-editor");
    expect(screen.getByText(/If you rename an entry or change its endpoint, enter its real secrets\./)).toBeInTheDocument();

    refuse("The upstream URL is not allowed.");
    fireEvent.click(screen.getByTestId("validate-definition"));
    expect(await screen.findByTestId("definition-error")).toHaveTextContent("The upstream URL is not allowed.");

    refuse("The proxy changed on the Dashboard.");
    fireEvent.click(screen.getByTestId("push-definition"));
    await waitFor(() => expect(screen.getByTestId("definition-error")).toHaveTextContent("The proxy changed on the Dashboard."));
    expect(screen.queryByTestId("page-error")).not.toBeInTheDocument();

    apiClient.post.mockResolvedValueOnce({ data: { server: { ...server, definition_hash: "hash-2" }, warnings: [] } });
    fireEvent.click(screen.getByTestId("push-definition"));
    expect(await screen.findByText("Pushed to the Dashboard")).toBeInTheDocument();
    expect(screen.queryByTestId("definition-error")).not.toBeInTheDocument();

    apiClient.post.mockClear();
    fireEvent.change(editor, { target: { value: "{" } });
    fireEvent.click(screen.getByTestId("push-definition"));
    expect(await screen.findByTestId("definition-error")).toHaveTextContent("not valid JSON");
    expect(apiClient.post).not.toHaveBeenCalled();
  });

  it("requires the confirmation for Dashboard-origin proxies and hides delete", async () => {
    mockGets({ ...server, origin: "dashboard" });
    renderDetail();
    await screen.findByTestId("definition-editor");
    expect(screen.getByTestId("push-definition")).toBeDisabled();
    fireEvent.click(screen.getByTestId("confirm-origin"));
    expect(screen.getByTestId("push-definition")).toBeEnabled();
    expect(screen.queryByTestId("delete-server")).not.toBeInTheDocument();
  });

  it("hides the editor, creator and delete outside full mode", async () => {
    mockGets(server, "broker");
    renderDetail();
    await screen.findByText(/As synced from the Dashboard/);
    expect(screen.queryByTestId("definition-editor")).not.toBeInTheDocument();
    expect(screen.queryByTestId("open-policy-creator")).not.toBeInTheDocument();
    expect(screen.queryByTestId("delete-server")).not.toBeInTheDocument();
  });

  it("saves tool catalogue membership with numeric ids and explains non-brokerable servers", async () => {
    mockGets({ ...server, auth_mode: "oauth21" });
    apiClient.put.mockResolvedValue({ data: { ...server, tool_catalogue_ids: [2, 3], tool_catalogues: [{ id: 2, name: "Ops tools" }, { id: 3, name: "Research" }] } });
    renderDetail();

    const picker = await screen.findByTestId("relationship-picker");
    expect(within(picker).getByLabelText("Remove Ops tools")).toBeInTheDocument();
    expect(screen.getByTestId("not-brokerable")).toHaveTextContent("an OAuth token from the advertised authorization server");

    const input = within(picker).getByRole("combobox", { name: "Add catalog" });
    fireEvent.mouseDown(input);
    fireEvent.click(await screen.findByRole("option", { name: "Research" }));
    expect(within(picker).getByLabelText("Remove Research")).toBeInTheDocument();

    fireEvent.click(screen.getByTestId("save-catalogues"));
    await waitFor(() => expect(apiClient.put).toHaveBeenCalledWith("/mcp-servers/7/catalogues", { tool_catalogue_ids: [2, 3] }));
    expect(await screen.findByText("Catalogs saved")).toBeInTheDocument();
  });

  it("shows an OAuth 2.1 proxy's token validation and its bound policy", async () => {
    mockGets({
      ...server,
      auth_mode: "oauth21",
      auth_details: {
        token_validation: { issuers: ["https://idp.example.com"], audiences: ["https://gw.example.com/w/mcp"], signing_method: "rsa", default_policies: ["pol-9"] },
      },
    });
    mockGetsWithPolicies([{ tyk_policy_id: "pol-9", name: "AI Studio OAuth 2.1 access: Weather" }]);
    renderDetail();
    expect(await screen.findByTestId("token-validation")).toHaveTextContent(
      "RSA JWTs from https://idp.example.com · audience https://gw.example.com/w/mcp · policy AI Studio OAuth 2.1 access: Weather (pol-9)"
    );
  });

  it("warns when an OAuth 2.1 proxy has no token validation", async () => {
    mockGets({ ...server, auth_mode: "oauth21", auth_details: {} });
    renderDetail();
    expect(await screen.findByTestId("token-validation")).toHaveTextContent("Tyk refuses every token");
  });

  it("creates and pins a consumption policy through the creator", async () => {
    mockGets();
    apiClient.post.mockResolvedValue({ data: { tyk_policy_id: "pol-new", name: "Gold" } });
    renderDetail();
    fireEvent.click(await screen.findByTestId("open-policy-creator"));
    const dialog = await screen.findByTestId("policy-creator");
    const kind = dialog.querySelector('[data-testid="policy-kind"]');
    fireEvent.mouseDown(kind.parentElement.querySelector('[role="combobox"]') || kind.parentElement);
    fireEvent.click(await screen.findByRole("option", { name: /Consumption/ }));
    fireEvent.change(screen.getByTestId("policy-name"), { target: { value: "Gold" } });
    fireEvent.change(screen.getByTestId("policy-rate"), { target: { value: "100" } });
    fireEvent.click(screen.getByTestId("policy-create"));
    await waitFor(() =>
      expect(apiClient.post).toHaveBeenCalledWith("/tyk-connections/1/policies", { kind: "consumption", name: "Gold", server_id: 7, pin: true, rate: 100, per: 60, quota_max: 0, quota_renewal_rate: 3600, key_expires_in: 0 })
    );
    expect(await screen.findByText(/Policy Gold created/)).toBeInTheDocument();
  });

  it("publishes through the switch and pins a bundle from the cached policies", async () => {
    const policies = [
      { tyk_policy_id: "acl-1", name: "Weather access", api_ids: ["mcp-1"], is_partitioned: true, partitions: { acl: true } },
      { tyk_policy_id: "gold", name: "Gold", api_ids: [], is_partitioned: true, partitions: { rate_limit: true } },
    ];
    apiClient.get.mockImplementation((path) => {
      if (path === "/mcp-servers/7") return Promise.resolve({ data: server });
      if (path === "/tyk-connections/1/policies") return Promise.resolve({ data: policies });
      if (path === "/tyk-connections/1") return Promise.resolve({ data: { id: 1, name: "Prod", status: "active", effective_mode: "full" } });
      if (path === "/tool-catalogues") return Promise.resolve({ data: catalogues });
      return Promise.reject(new Error("unexpected " + path));
    });
    apiClient.post.mockResolvedValue({ data: { ...server, is_active: true } });
    apiClient.put.mockResolvedValue({ data: { ...server, brokerable: true, bundle: [{ role: "access", policy: policies[0] }] } });
    renderDetail();

    fireEvent.click(await screen.findByRole("checkbox", { name: "Published" }));
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/mcp-servers/7/activate", {}));
    expect(await screen.findByText("Published to the portal")).toBeInTheDocument();

    const access = screen.getByTestId("access-select");
    fireEvent.mouseDown(access.parentElement.querySelector('[role="combobox"]') || access.parentElement);
    fireEvent.click(await screen.findByRole("option", { name: /Weather access/ }));
    fireEvent.click(screen.getByTestId("save-bundle"));
    await waitFor(() => expect(apiClient.put).toHaveBeenCalledWith("/mcp-servers/7/bundle", { pins: [{ tyk_policy_id: "acl-1", role: "access" }] }));
    expect(await screen.findByText("Brokerable")).toBeInTheDocument();
  });

  it("deletes a Studio-registered proxy with force", async () => {
    mockGets();
    apiClient.delete.mockResolvedValue({});
    renderDetail();
    fireEvent.click(await screen.findByTestId("delete-server"));
    const dialog = await screen.findByTestId("delete-dialog");
    fireEvent.click(within(dialog).getByTestId("delete-force"));
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/mcp-servers/7?force=true"));
    expect(await screen.findByTestId("list-page")).toBeInTheDocument();
  });
});

// w4e: an administrator sees the stored Allow internal host switch and can
// change it; the change is sent only when it differs.
describe("MCPServerDetail Allow internal host", () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it("shows the stored switch and sends an administrator's change", async () => {
    mockGets({ ...server, allow_internal_host: true });
    apiClient.patch
      .mockResolvedValueOnce({ data: { ...server, allow_internal_host: true } })
      .mockResolvedValueOnce({ data: { ...server, allow_internal_host: false } });
    renderDetail();
    const toggle = await screen.findByRole("checkbox", { name: "Allow internal host" });
    expect(toggle).toBeChecked();

    fireEvent.click(screen.getByTestId("save-presentation"));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalledTimes(1));
    expect(apiClient.patch.mock.calls[0][1]).not.toHaveProperty("allow_internal_host");

    fireEvent.click(toggle);
    fireEvent.click(screen.getByTestId("save-presentation"));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalledTimes(2));
    expect(apiClient.patch.mock.calls[1][1].allow_internal_host).toBe(false);
  });
});
