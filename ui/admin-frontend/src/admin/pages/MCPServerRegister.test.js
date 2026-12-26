import React from "react";
import { screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { renderWithRoutesAndTheme } from "../../test-utils/render-with-theme";
import MCPServerRegister, { buildPayload, parseOverrides } from "./MCPServerRegister";
import apiClient from "../utils/apiClient";
import { usePermissions } from "../context/PermissionsContext";

jest.mock("../utils/apiClient");
// The real hook, which tests of the administrator-only switch override.
jest.mock("../context/PermissionsContext", () => {
  const actual = jest.requireActual("../context/PermissionsContext");
  return { ...actual, usePermissions: jest.fn(actual.usePermissions) };
});
// Jest's resetMocks clears the implementation before each test.
beforeEach(() => {
  usePermissions.mockImplementation(jest.requireActual("../context/PermissionsContext").usePermissions);
});

const connections = [
  { id: 1, name: "Prod", status: "active", effective_mode: "full", capabilities: { rest_to_mcp_supported: { state: "ok" } } },
  { id: 2, name: "Catalogue only", status: "active", effective_mode: "catalogue", capabilities: {} },
  { id: 3, name: "OSS gateways", kind: "gateway", status: "active", effective_mode: "full", capabilities: {} },
];

const renderPage = () =>
  renderWithRoutesAndTheme(null, {
    initialEntry: "/admin/mcp-servers/register",
    routes: [
      { path: "/admin/mcp-servers/register", element: <MCPServerRegister /> },
      { path: "/admin/mcp-servers/:id", element: <div data-testid="detail-page" /> },
    ],
  });

const selectOption = async (testId, label) => {
  const input = screen.getByTestId(testId);
  fireEvent.mouseDown(input.parentElement.querySelector('[role="combobox"]') || input.parentElement);
  fireEvent.click(await screen.findByRole("option", { name: label }));
};

describe("MCPServerRegister", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockImplementation((path) => {
      if (path === "/tyk-mcp/status") return Promise.resolve({ data: { available: true, enabled: true } });
      if (path === "/tyk-connections") return Promise.resolve({ data: connections });
      if (path === "/tool-catalogues") return Promise.resolve({ data: { data: [{ id: "4", type: "ToolCatalogue", attributes: { name: "Ops tools" } }] } });
      if (path === "/tyk-connections/1/gateway-tags") return Promise.resolve({ data: [{ tag: "edge-eu", label: "EU edge", verified: false, sources: ["known"], data_planes: [] }] });
      if (path === "/tyk-connections/1/apis") return Promise.resolve({ data: [{ api_id: "api-orders", name: "Orders API", listen_path: "/orders/", active: true }] });
      if (path === "/tyk-connections/1/apis/api-orders/operations") return Promise.resolve({ data: [{ operation_id: "getOrder", method: "GET", path: "/orders/{id}", summary: "Get order" }] });
      return Promise.reject(new Error("unexpected " + path));
    });
  });

  it("walks a remote registration through dry run to create", async () => {
    apiClient.post.mockImplementation((path) => {
      if (path === "/mcp-servers/register?dry_run=1") {
        return Promise.resolve({ data: { definition: { openapi: "3.0.3" }, warnings: ["Tag edge-eu is not reported by any data plane right now."], endpoint_url: "https://gw.example.com/weather-mcp/mcp" } });
      }
      return Promise.resolve({ data: { server: { id: 42 }, warnings: [] } });
    });
    renderPage();

    // Only full-mode connections are offered.
    await screen.findByTestId("connection");
    await selectOption("connection", "Prod");
    expect(screen.queryByRole("option", { name: "Catalogue only" })).not.toBeInTheDocument();
    fireEvent.click(screen.getByTestId("next"));

    fireEvent.change(await screen.findByTestId("name"), { target: { value: "Weather MCP" } });
    fireEvent.change(screen.getByTestId("listen-path"), { target: { value: "/weather-mcp/" } });
    fireEvent.click(screen.getByTestId("next"));
    expect(await screen.findByTestId("page-error")).toHaveTextContent("upstream MCP URL");
    fireEvent.change(screen.getByTestId("upstream-url"), { target: { value: "https://weather.example.com/mcp" } });
    fireEvent.change(screen.getByTestId("upstream-token"), { target: { value: "s3cr3t" } });
    fireEvent.click(screen.getByTestId("next"));

    // Deployment target control renders because the connection knows tags.
    await screen.findByTestId("gateway-tags");
    fireEvent.click(screen.getByTestId("next"));
    expect(await screen.findByTestId("page-error")).toHaveTextContent("deployment target");
    fireEvent.click(screen.getByTestId("confirm-no-tags"));
    fireEvent.change(screen.getByTestId("privacy-score"), { target: { value: "20" } });
    fireEvent.click(screen.getByTestId("publish"));
    // Catalogue membership is chosen in the wizard and sent as numeric ids.
    const picker = screen.getByTestId("relationship-picker");
    fireEvent.mouseDown(within(picker).getByRole("combobox", { name: "Add catalog" }));
    fireEvent.click(await screen.findByRole("option", { name: "Ops tools" }));
    expect(within(picker).getByLabelText("Remove Ops tools")).toBeInTheDocument();
    fireEvent.click(screen.getByTestId("next"));

    await screen.findByTestId("preview");
    expect(apiClient.post).toHaveBeenCalledWith(
      "/mcp-servers/register?dry_run=1",
      expect.objectContaining({ connection_id: 1, kind: "remote", name: "Weather MCP", listen_path: "/weather-mcp/", upstream_url: "https://weather.example.com/mcp", upstream_auth_token: "s3cr3t", upstream_auth_header_name: "Authorization", confirm_no_gateway_tags: true, privacy_score: 20, publish: true, tool_catalogue_ids: [4] })
    );
    expect(screen.getByText(/not reported by any data plane/)).toBeInTheDocument();
    expect(screen.getByTestId("preview")).toHaveTextContent("https://gw.example.com/weather-mcp/mcp");
    expect(screen.getByTestId("create")).toHaveTextContent("Create on the Dashboard");

    fireEvent.click(screen.getByTestId("create"));
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/mcp-servers/register", expect.objectContaining({ name: "Weather MCP" })));
    expect(await screen.findByTestId("detail-page")).toBeInTheDocument();
  });

  const previewWithAudiences = async (isFullAdmin) => {
    const actual = jest.requireActual("../context/PermissionsContext");
    usePermissions.mockImplementation(() => ({ ...actual.usePermissions(), isFullAdmin }));
    apiClient.post.mockImplementation((path) => Promise.resolve({ data: path.endsWith("?dry_run=1") ? { definition: {}, warnings: [], upstream_audiences: ["a", "b"] } : { server: { id: 42 }, warnings: [] } }));
    renderPage();
    await screen.findByTestId("connection");
    await selectOption("connection", "Prod");
    fireEvent.click(screen.getByTestId("next"));
    fireEvent.change(await screen.findByTestId("name"), { target: { value: "Weather" } });
    fireEvent.change(screen.getByTestId("upstream-url"), { target: { value: "https://weather.example.com" } });
    fireEvent.click(screen.getByTestId("next"));
    fireEvent.click(await screen.findByTestId("confirm-no-tags"));
    fireEvent.click(screen.getByTestId("next"));
    return screen.findByTestId("accept-upstream-audiences");
  };

  it("lets only an administrator accept the audiences of the preview", async () => {
    expect(await previewWithAudiences(false)).toBeDisabled();
    expect(screen.getByTestId("create")).toBeDisabled();
    expect(screen.getByTestId("accept-audiences")).toHaveTextContent("Only an administrator can accept them.");
  });

  it("creates only with the audiences of the preview accepted", async () => {
    const choice = await previewWithAudiences(true);
    expect(screen.getByTestId("create")).toBeDisabled();
    fireEvent.click(choice);
    expect(screen.getByTestId("create")).toBeEnabled();
    // Validated again, accepted again.
    fireEvent.click(screen.getByTestId("back"));
    fireEvent.click(await screen.findByTestId("next"));
    expect(await screen.findByTestId("accept-upstream-audiences")).not.toBeChecked();
    expect(screen.getByTestId("create")).toBeDisabled();
    fireEvent.click(screen.getByTestId("accept-upstream-audiences"));
    fireEvent.click(screen.getByTestId("create"));
    await screen.findByTestId("detail-page");
    const [dry, , create] = apiClient.post.mock.calls;
    expect(dry[1]).not.toHaveProperty("accepted_upstream_audiences");
    expect(create).toEqual(["/mcp-servers/register", { ...dry[1], accepted_upstream_audiences: ["a", "b"] }]);
  });

  it("names the Gateway, not a Dashboard, on a Tyk OSS Gateway connection", async () => {
    apiClient.post.mockResolvedValue({ data: { definition: {}, warnings: [], endpoint_url: "https://gw.example.com/wiki/mcp", dashboard_validated: true } });
    renderPage();
    await screen.findByTestId("connection");
    expect(screen.getByText(/connected Tyk Dashboard or Tyk Gateway/)).toBeInTheDocument();
    await selectOption("connection", "OSS gateways");
    expect(screen.getByText(/Create an MCP proxy on a connected Tyk Gateway from here/)).toBeInTheDocument();
    fireEvent.click(screen.getByTestId("next"));
    fireEvent.change(await screen.findByTestId("name"), { target: { value: "Wiki" } });
    fireEvent.change(screen.getByTestId("upstream-url"), { target: { value: "https://wiki.example.com" } });
    fireEvent.click(screen.getByTestId("next"));
    fireEvent.click(await screen.findByTestId("next"));

    const preview = await screen.findByTestId("preview");
    expect(preview).toHaveTextContent("The Tyk Gateway validated this definition.");
    expect(screen.getByText(/The definition AI Studio sends to the Gateway/)).toBeInTheDocument();
    expect(screen.getByTestId("create")).toHaveTextContent("Create on the Gateway");
    expect(screen.queryByText(/Dashboard/)).not.toBeInTheDocument();
  });

  it("builds a REST-to-MCP payload from picked operations", async () => {
    const actual = jest.requireActual("../context/PermissionsContext");
    usePermissions.mockImplementation(() => ({ ...actual.usePermissions(), isFullAdmin: true }));
    renderPage();
    await screen.findByTestId("connection");
    await selectOption("connection", "Prod");
    await selectOption("kind", /REST API to MCP/);
    fireEvent.click(screen.getByTestId("next"));

    fireEvent.change(await screen.findByTestId("name"), { target: { value: "Orders MCP" } });
    await selectOption("source-api", /Orders API/);
    await screen.findByTestId("operations");
    fireEvent.click(screen.getByTestId("op-0"));
    fireEvent.change(screen.getByTestId("op-name-0"), { target: { value: "get_order" } });

    // Surface the wizard state through buildPayload via the dry run.
    apiClient.post.mockResolvedValue({ data: { definition: {}, warnings: [], endpoint_url: "" } });
    fireEvent.click(screen.getByTestId("next"));
    await selectOption("consumer-auth", /OAuth 2.1/);
    fireEvent.change(screen.getByTestId("authorization-servers"), { target: { value: "https://auth.example.com" } });
    expect(screen.getByTestId("oauth21-validation-note")).toHaveTextContent("opaque tokens is refused");
    fireEvent.change(screen.getByTestId("token-audience"), { target: { value: " api://orders " } });
    fireEvent.change(screen.getByTestId("jwt-policy-id"), { target: { value: "pol-1" } });
    fireEvent.click(screen.getByTestId("confirm-no-tags"));
    fireEvent.click(screen.getByTestId("next"));
    await screen.findByTestId("preview");
    const body = apiClient.post.mock.calls[0][1];
    expect(body.kind).toBe("rest_to_mcp");
    expect(body.source_api_id).toBe("api-orders");
    expect(body.primitives).toEqual([{ operation_id: "getOrder", method: "GET", path: "/orders/{id}", name: "get_order", description: "Get order" }]);
    expect(body.authorization_servers).toEqual(["https://auth.example.com"]);
    expect(body.token_audience).toBe("api://orders");
    expect(body.jwt_policy_id).toBe("pol-1");
    expect(body.upstream_auth_token).toBeUndefined();
  });

  it("offers the OAuth 2.1 access policy to administrators only (znqr.152)", async () => {
    renderPage();
    await screen.findByTestId("connection");
    await selectOption("connection", "Prod");
    fireEvent.click(screen.getByTestId("next"));
    fireEvent.change(await screen.findByTestId("name"), { target: { value: "X" } });
    fireEvent.change(screen.getByTestId("upstream-url"), { target: { value: "https://x.example.com" } });
    apiClient.post.mockResolvedValue({ data: { definition: {}, warnings: [], endpoint_url: "" } });
    fireEvent.click(screen.getByTestId("next"));
    await selectOption("consumer-auth", /OAuth 2.1/);
    expect(screen.getByTestId("token-audience")).toBeInTheDocument();
    expect(screen.queryByTestId("jwt-policy-id")).not.toBeInTheDocument();
    fireEvent.change(screen.getByTestId("authorization-servers"), { target: { value: "https://auth.example.com" } });
    fireEvent.click(screen.getByTestId("confirm-no-tags"));
    fireEvent.click(screen.getByTestId("next"));
    await screen.findByTestId("preview");
    expect(apiClient.post.mock.calls[0][1].jwt_policy_id).toBeUndefined();
  });

  it("surfaces the Dashboard's rejection on the review step", async () => {
    apiClient.post.mockRejectedValue({ response: { data: { errors: [{ detail: "invalid input: the Tyk Dashboard rejected the request: listen path in use" }] } } });
    renderPage();
    await screen.findByTestId("connection");
    await selectOption("connection", "Prod");
    fireEvent.click(screen.getByTestId("next"));
    fireEvent.change(await screen.findByTestId("name"), { target: { value: "X" } });
    fireEvent.change(screen.getByTestId("upstream-url"), { target: { value: "https://x.example.com" } });
    fireEvent.click(screen.getByTestId("next"));
    await screen.findByTestId("gateway-tags");
    fireEvent.click(screen.getByTestId("confirm-no-tags"));
    fireEvent.click(screen.getByTestId("next"));
    expect(await screen.findByTestId("page-error")).toHaveTextContent("listen path in use");
    expect(screen.queryByTestId("preview")).not.toBeInTheDocument();
  });

  describe("tool discovery", () => {
    const toProxyDetails = async () => {
      renderPage();
      await screen.findByTestId("connection");
      await selectOption("connection", "Prod");
      fireEvent.click(screen.getByTestId("next"));
      fireEvent.change(await screen.findByTestId("name"), { target: { value: "Orders MCP" } });
      fireEvent.change(screen.getByTestId("upstream-url"), { target: { value: "https://orders.example.com" } });
      fireEvent.change(screen.getByTestId("upstream-token"), { target: { value: "Bearer k1" } });
    };
    const dryRunBody = async () => {
      fireEvent.click(screen.getByTestId("next"));
      await screen.findByTestId("gateway-tags");
      fireEvent.click(screen.getByTestId("confirm-no-tags"));
      fireEvent.click(screen.getByTestId("next"));
      await screen.findByTestId("preview");
      return apiClient.post.mock.calls.find((c) => c[0] === "/mcp-servers/register?dry_run=1")[1];
    };

    it("sends the administrator's Allow internal host switch with discovery (w4e)", async () => {
      const actual = jest.requireActual("../context/PermissionsContext");
      usePermissions.mockImplementation(() => ({ ...actual.usePermissions(), isFullAdmin: true }));
      apiClient.post.mockImplementation((path) =>
        path === "/mcp-servers/discover-tools"
          ? Promise.resolve({ data: { endpoint: "http://orders.internal/mcp", server_name: "orders", tools: [{ name: "get_order" }] } })
          : Promise.resolve({ data: { definition: {}, warnings: [], endpoint_url: "" } })
      );
      await toProxyDetails();
      fireEvent.click(screen.getByRole("checkbox", { name: "Allow internal host" }));
      fireEvent.click(screen.getByTestId("tools-selected"));
      await screen.findByTestId("discovered-tools");
      expect(apiClient.post).toHaveBeenCalledWith("/mcp-servers/discover-tools", expect.objectContaining({ allow_internal_host: true }));
    });

    it("offers the upstream's tools as a checklist", async () => {
      apiClient.post.mockImplementation((path) => {
        if (path === "/mcp-servers/discover-tools") {
          return Promise.resolve({ data: { endpoint: "https://orders.example.com/mcp", server_name: "orders", tools: [{ name: "get_order", description: "Fetch one order" }, { name: "list_orders", description: "List orders" }] } });
        }
        return Promise.resolve({ data: { definition: {}, warnings: [], endpoint_url: "" } });
      });
      await toProxyDetails();

      // Choosing an allow-list discovers the tools with the typed credential.
      fireEvent.click(screen.getByTestId("tools-selected"));
      await screen.findByTestId("discovered-tools");
      expect(apiClient.post).toHaveBeenCalledWith("/mcp-servers/discover-tools", { upstream_url: "https://orders.example.com", upstream_auth_header_name: "Authorization", upstream_auth_token: "Bearer k1" });
      expect(screen.getByTestId("discovery-summary")).toHaveTextContent("2 tools offered by orders");
      expect(screen.getByText("Fetch one order")).toBeInTheDocument();

      // Nothing ticked yet: the step refuses to continue.
      fireEvent.click(screen.getByTestId("next"));
      expect(await screen.findByTestId("page-error")).toHaveTextContent("Select at least one tool");
      fireEvent.click(screen.getByTestId("tool-get_order"));

      const body = await dryRunBody();
      expect(body.allowed_tools).toEqual(["get_order"]);
      // The discovered list goes along, so AI Studio knows the server's tools.
      expect(body.discovered_tools).toEqual([
        { name: "get_order", title: undefined, description: "Fetch one order" },
        { name: "list_orders", title: undefined, description: "List orders" },
      ]);
    });

    it("sends the discovered tools when every tool is allowed", async () => {
      apiClient.post.mockImplementation((path) =>
        path === "/mcp-servers/discover-tools"
          ? Promise.resolve({ data: { endpoint: "https://orders.example.com/mcp", tools: [{ name: "get_order", description: "Fetch one order" }] } })
          : Promise.resolve({ data: { server: { id: 9 }, definition: {}, warnings: [], endpoint_url: "" } })
      );
      await toProxyDetails();
      fireEvent.click(screen.getByTestId("discover-tools"));
      await screen.findByTestId("discovered-tools");
      const body = await dryRunBody();
      expect(body.allowed_tools).toEqual([]);
      expect(body.discovered_tools).toEqual([{ name: "get_order", title: undefined, description: "Fetch one order" }]);
    });

    it("keeps typed names across discovery and flags the ones the server lacks", async () => {
      apiClient.post.mockResolvedValue({ data: { endpoint: "https://orders.example.com/mcp", tools: [{ name: "get_order" }] } });
      await toProxyDetails();
      // Choose the allow-list before a URL exists so discovery is not automatic.
      fireEvent.change(screen.getByTestId("upstream-url"), { target: { value: "" } });
      fireEvent.click(screen.getByTestId("tools-selected"));
      fireEvent.change(screen.getByTestId("upstream-url"), { target: { value: "https://orders.example.com" } });
      fireEvent.change(screen.getByTestId("allowed-tools"), { target: { value: "get_order, get_ordr" } });
      fireEvent.click(screen.getByTestId("discover-tools"));

      expect(await screen.findByTestId("unknown-tool-get_ordr")).toHaveTextContent("Not offered by this server");
      expect(screen.getByTestId("tool-get_order")).toBeChecked();
      fireEvent.click(within(screen.getByTestId("unknown-tool-get_ordr")).getByRole("checkbox"));
      expect(screen.queryByTestId("unknown-tool-get_ordr")).not.toBeInTheDocument();

      // Changing the URL drops the stale list; ticked names become typed ones.
      fireEvent.change(screen.getByTestId("upstream-url"), { target: { value: "https://orders2.example.com" } });
      expect(screen.queryByTestId("discovered-tools")).not.toBeInTheDocument();
      expect(screen.getByTestId("allowed-tools")).toHaveValue("get_order");
    });

    it("falls back to typed names when the server cannot be reached", async () => {
      apiClient.post.mockImplementation((path) => {
        if (path === "/mcp-servers/discover-tools") {
          return Promise.reject({ response: { data: { errors: [{ detail: "url is not allowed by the Tyk Dashboard URL policy: AI Studio does not call internal MCP hosts" }] } } });
        }
        return Promise.resolve({ data: { definition: {}, warnings: [], endpoint_url: "" } });
      });
      await toProxyDetails();
      fireEvent.click(screen.getByTestId("discover-tools"));
      expect(await screen.findByTestId("discovery-error")).toHaveTextContent("does not call internal MCP hosts");

      fireEvent.click(screen.getByTestId("tools-selected"));
      fireEvent.change(screen.getByTestId("allowed-tools"), { target: { value: "get_order, list_orders" } });
      const body = await dryRunBody();
      expect(body.allowed_tools).toEqual(["get_order", "list_orders"]);
    });
  });

  it("buildPayload omits upstream auth when no token is given and parses lists", () => {
    const body = buildPayload({
      connection_id: "1", kind: "remote", name: "A", listen_path: "", consumer_auth: "auth_token", gateway_tags: ["edge-eu"], confirm_no_gateway_tags: false,
      description: "", long_description: "", tags: "a, b", privacy_score: "", publish: false, upstream_url: "https://u", upstream_auth_header_name: "X", upstream_auth_token: "", tool_access: "selected", allowed_tools: ["t1"], manual_tools: "t2, t1", primitives: [],
      tool_catalogues: [{ id: "4", name: "Ops tools" }, { id: 5, name: "Research" }],
    });
    expect(body.tool_catalogue_ids).toEqual([4, 5]);
    expect(body.upstream_auth_token).toBeUndefined();
    expect(body.upstream_auth_header_name).toBeUndefined();
    expect(body.allowed_tools).toEqual(["t1", "t2"]);
    expect(buildPayload({ kind: "remote", tool_access: "all", allowed_tools: ["t1"], manual_tools: "t2", primitives: [], gateway_tags: [] }).allowed_tools).toEqual([]);
    // The Allow internal host switch is stored with the server, sent only when on (w4e).
    const remote = { kind: "remote", tool_access: "all", allowed_tools: [], manual_tools: "", primitives: [], gateway_tags: [] };
    expect(buildPayload({ ...remote, allow_internal_host: true }).allow_internal_host).toBe(true);
    expect(buildPayload(remote)).not.toHaveProperty("allow_internal_host");
    // Without a finished discovery there is no tool list to keep.
    expect(buildPayload(remote)).not.toHaveProperty("discovered_tools");
    expect(buildPayload(remote, [])).not.toHaveProperty("discovered_tools");
    expect(body.tags).toEqual(["a", "b"]);
    expect(body.privacy_score).toBeUndefined();
    expect(body.gateway_tags).toEqual(["edge-eu"]);
  });

  it("parseOverrides accepts a JSON object merge-patch and explains anything else", () => {
    expect(parseOverrides("")).toEqual({ value: null, error: null });
    expect(parseOverrides("  {}  ")).toEqual({ value: null, error: null });
    expect(parseOverrides('{"middleware":{"global":{"trafficLogs":null}}}')).toEqual({ value: { middleware: { global: { trafficLogs: null } } }, error: null });
    expect(parseOverrides('{"middleware":').error).toMatch(/not valid JSON/);
    expect(parseOverrides('[{"op":"add"}]').error).toMatch(/must be a JSON object/);
    expect(parseOverrides("null").error).toMatch(/must be a JSON object/);
  });

  it("buildPayload sends the x-tyk-api-gateway overrides only when set", () => {
    const remote = { kind: "remote", tool_access: "all", allowed_tools: [], manual_tools: "", primitives: [], gateway_tags: [] };
    expect(buildPayload(remote)).not.toHaveProperty("gateway_overrides");
    expect(buildPayload({ ...remote, gateway_overrides: " {} " })).not.toHaveProperty("gateway_overrides");
    expect(buildPayload({ ...remote, gateway_overrides: '{"x-tyk-future":{"on":true}}' }).gateway_overrides).toEqual({ "x-tyk-future": { on: true } });
  });

  it("explains how each connection kind checks the x-tyk-api-gateway overrides", async () => {
    apiClient.post.mockResolvedValue({ data: { definition: {}, warnings: [], endpoint_url: "" } });
    renderPage();
    await screen.findByTestId("connection");
    await selectOption("connection", "Prod");
    fireEvent.click(screen.getByTestId("next"));
    fireEvent.change(await screen.findByTestId("name"), { target: { value: "Weather" } });
    fireEvent.change(screen.getByTestId("upstream-url"), { target: { value: "https://weather.example.com" } });
    fireEvent.click(screen.getByTestId("next"));

    // A Dashboard is never sent a dry run: the text says so.
    const field = await screen.findByTestId("gateway-overrides");
    expect(screen.getByText(/AI Studio checks the overrides locally. The Dashboard validates them when the proxy is saved/)).toBeInTheDocument();
    expect(screen.queryByText(/dry run/i)).not.toBeInTheDocument();

    // Not a JSON object: refused before any request.
    fireEvent.change(field, { target: { value: "[1]" } });
    fireEvent.click(screen.getByTestId("confirm-no-tags"));
    fireEvent.click(screen.getByTestId("next"));
    expect(await screen.findByTestId("page-error")).toHaveTextContent("must be a JSON object");
    expect(apiClient.post).not.toHaveBeenCalled();

    fireEvent.change(field, { target: { value: '{"middleware":{"global":{"contextVariables":{"enabled":true}}}}' } });
    fireEvent.click(screen.getByTestId("next"));
    await screen.findByTestId("preview");
    expect(apiClient.post.mock.calls[0][1].gateway_overrides).toEqual({ middleware: { global: { contextVariables: { enabled: true } } } });
  });

  it("says a Tyk Gateway checks the overrides in a dry run", async () => {
    renderPage();
    await screen.findByTestId("connection");
    await selectOption("connection", "OSS gateways");
    fireEvent.click(screen.getByTestId("next"));
    fireEvent.change(await screen.findByTestId("name"), { target: { value: "Wiki" } });
    fireEvent.change(screen.getByTestId("upstream-url"), { target: { value: "https://wiki.example.com" } });
    fireEvent.click(screen.getByTestId("next"));
    await screen.findByTestId("gateway-overrides");
    expect(screen.getByText(/to a Tyk Gateway node as a dry run/)).toBeInTheDocument();
  });
});
