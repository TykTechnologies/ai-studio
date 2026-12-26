import React, { useState } from "react";
import { screen, fireEvent } from "@testing-library/react";
import "@testing-library/jest-dom";
import { renderWithTheme } from "../../test-utils/render-with-theme";
import {
  UpstreamIdentityFields,
  ToolOverridesFields,
  UpstreamIdentitySummary,
  buildUpstreamIdentity,
  exchangeAudiences,
  initialUpstream,
  upstreamIdentityProblem,
} from "./MCPUpstreamIdentity";

// A Tyk 5.15 connection lacks the 5.17 MCP features; a 5.17 one has them.
const tyk515 = { id: 1, capabilities: { token_exchange_actor: { state: "no" }, remote_tool_overrides: { state: "no" } } };
const tyk517 = { id: 2, capabilities: { token_exchange_actor: { state: "ok" }, remote_tool_overrides: { state: "ok" } } };

const exchangeForm = (upstream = {}) => ({
  kind: "remote",
  consumer_auth: "oauth21",
  upstream_auth_token: "",
  upstream_auth_header_name: "Authorization",
  upstream: { ...initialUpstream, token_exchange: true, token_endpoint: "https://idp.example.com/token", client_id: "gw", client_secret: "vault://kv/gw", audience: "https://orders", accept_upstream_audience: true, scopes: "a, b", ...upstream },
  tool_overrides: [],
});

const Harness = ({ initial, connection }) => {
  const [form, setForm] = useState(initial);
  return (
    <>
      <UpstreamIdentityFields form={form} setForm={setForm} connection={connection} />
      <ToolOverridesFields form={form} setForm={setForm} connection={connection} />
      <pre data-testid="payload">{JSON.stringify(buildUpstreamIdentity(form, connection))}</pre>
    </>
  );
};

const payload = () => JSON.parse(screen.getByTestId("payload").textContent);

describe("MCPUpstreamIdentity", () => {
  it("builds impersonation, and delegation only on a connection that supports it", () => {
    const delegated = exchangeForm({ delegation: true, actor_source: "header", actor_header_name: "X-Actor-Token" });
    const on517 = buildUpstreamIdentity(delegated, tyk517);
    expect(on517.upstream_identity).toEqual({
      mode: "token_exchange",
      token_exchange: {
        provider_name: "",
        token_endpoint: "https://idp.example.com/token",
        issuers: [],
        grant_type: "token-exchange",
        client_auth_method: "client_secret_basic",
        client_id: "gw",
        client_secret: "vault://kv/gw",
        audience: "https://orders",
        accept_upstream_audience: true,
        scopes: ["a", "b"],
        timeout: "",
        actor: { source: "header", actor_token_type: "urn:ietf:params:oauth:token-type:access_token", require_may_act: false, header_name: "X-Actor-Token", strip: true, required: true },
      },
    });
    expect(buildUpstreamIdentity(delegated, tyk515).upstream_identity.token_exchange.actor).toBeUndefined();
    // Token exchange needs OAuth 2.1 consumer authentication.
    expect(buildUpstreamIdentity({ ...delegated, consumer_auth: "auth_token" }, tyk517)).toEqual({});
    // private_key_jwt sends the certificate id, never a secret.
    const pk = buildUpstreamIdentity(exchangeForm({ client_auth_method: "private_key_jwt", cert_id: "cert-1" }), tyk517).upstream_identity.token_exchange;
    expect(pk.cert_id).toBe("cert-1");
    expect(pk).not.toHaveProperty("client_secret");
  });

  it("sends tool overrides only on a connection that supports them", () => {
    const f = { ...exchangeForm(), upstream: initialUpstream, tool_overrides: [{ tool_name: " get_order ", name: "orders_get", description: "" }, { tool_name: "", name: "x", description: "" }] };
    expect(buildUpstreamIdentity(f, tyk517)).toEqual({ tool_overrides: [{ tool_name: "get_order", name: "orders_get", description: "" }] });
    expect(buildUpstreamIdentity(f, tyk515)).toEqual({});
  });

  it("names what is missing", () => {
    expect(upstreamIdentityProblem(exchangeForm())).toBeNull();
    expect(upstreamIdentityProblem({ ...exchangeForm(), upstream_auth_token: "x", upstream_auth_header_name: "X-API-Key" })).toMatch(/clear it/);
    expect(upstreamIdentityProblem({ ...exchangeForm(), upstream_auth_token: "x" })).toMatch(/clear it/);
    expect(upstreamIdentityProblem(exchangeForm({ audience: " " }))).toMatch(/audience that the exchanged token carries/);
    expect(upstreamIdentityProblem(exchangeForm({ accept_upstream_audience: false }))).toMatch(/accept tokens for the upstream's audience/);
    // A fixed credential in Authorization would replace the client's token.
    const fixed = { ...exchangeForm(), upstream: initialUpstream, upstream_auth_token: "x" };
    for (const name of ["Authorization", " authorization ", ""]) expect(upstreamIdentityProblem({ ...fixed, upstream_auth_header_name: name })).toMatch(/X-API-Key/);
    expect(upstreamIdentityProblem({ ...fixed, upstream_auth_header_name: "X-API-Key" })).toBeNull();
    expect(upstreamIdentityProblem({ ...fixed, consumer_auth: "auth_token" })).toBeNull();
    expect(upstreamIdentityProblem(exchangeForm({ token_endpoint: "" }))).toMatch(/token endpoint/);
    expect(upstreamIdentityProblem(exchangeForm({ client_secret: "" }))).toMatch(/client secret/);
    expect(upstreamIdentityProblem(exchangeForm({ delegation: true, actor_source: "static" }), tyk517)).toMatch(/static actor token/);
    expect(upstreamIdentityProblem(exchangeForm({ delegation: true, actor_source: "client_credentials" }), tyk517)).toMatch(/actor token endpoint/);
    expect(upstreamIdentityProblem(exchangeForm({ delegation: true, actor_source: "header", actor_header_name: " " }), tyk517)).toMatch(/header the caller sends/);
    expect(upstreamIdentityProblem(exchangeForm({ client_auth_method: "private_key_jwt", cert_id: "" }))).toMatch(/certificate in Tyk/);
    expect(upstreamIdentityProblem({ ...exchangeForm(), consumer_auth: "keyless" })).toBeNull();
  });

  it("does not check what the connection cannot take", () => {
    // Delegation switched on, then a 5.15 connection chosen: the actor is
    // not sent, so its hidden fields do not block the wizard.
    expect(upstreamIdentityProblem(exchangeForm({ delegation: true, actor_source: "static" }), tyk515)).toBeNull();
    const dup = { ...exchangeForm(), tool_overrides: [{ tool_name: "get_order", name: "a", description: "" }, { tool_name: " get_order ", name: "b", description: "" }] };
    expect(upstreamIdentityProblem(dup, tyk517)).toMatch(/get_order has more than one override/);
    expect(upstreamIdentityProblem(dup, tyk515)).toBeNull();
  });

  it("hides the 5.17 options on a Tyk 5.15 connection", () => {
    renderWithTheme(<Harness initial={exchangeForm()} connection={tyk515} />);
    expect(screen.getByTestId("token-exchange")).toBeInTheDocument();
    expect(screen.queryByTestId("delegation")).not.toBeInTheDocument();
    expect(screen.getByTestId("impersonation-only")).toHaveTextContent("needs Tyk 5.17");
    expect(screen.queryByTestId("tool-overrides")).not.toBeInTheDocument();
  });

  it("offers delegation and tool overrides on a Tyk 5.17 connection", () => {
    renderWithTheme(<Harness initial={exchangeForm()} connection={tyk517} />);
    expect(screen.queryByTestId("impersonation-only")).not.toBeInTheDocument();
    fireEvent.click(screen.getByTestId("delegation"));
    expect(screen.getByTestId("actor-token-endpoint")).toBeInTheDocument();
    fireEvent.change(screen.getByTestId("actor-token-endpoint"), { target: { value: "https://idp.example.com/token" } });
    fireEvent.change(screen.getByTestId("actor-client-id"), { target: { value: "agent-7" } });
    fireEvent.change(screen.getByTestId("actor-client-secret"), { target: { value: "env://AGENT_SECRET" } });
    expect(payload().upstream_identity.token_exchange.actor).toMatchObject({ source: "client_credentials", token_endpoint: "https://idp.example.com/token", client_id: "agent-7", client_secret: "env://AGENT_SECRET" });

    // The jwt-bearer grant is labelled as delegation at the identity
    // provider, not Tyk's own upstream JWT bearer.
    expect(screen.getByText(/It is not Tyk's upstream JWT bearer/)).toBeInTheDocument();

    fireEvent.click(screen.getByTestId("add-tool-override"));
    fireEvent.change(screen.getByTestId("override-tool-0"), { target: { value: "get_order" } });
    fireEvent.change(screen.getByTestId("override-name-0"), { target: { value: "orders_get" } });
    expect(payload().tool_overrides).toEqual([{ tool_name: "get_order", name: "orders_get", description: "" }]);
  });

  it("offers no actor token with the jwt-bearer grant", () => {
    // Delegation was switched on before the grant changed.
    const f = exchangeForm({ delegation: true, actor_source: "static", grant_type: "jwt-bearer" });
    renderWithTheme(<Harness initial={f} connection={tyk517} />);
    expect(screen.queryByTestId("delegation")).not.toBeInTheDocument();
    expect(screen.queryByTestId("actor-static-token")).not.toBeInTheDocument();
    expect(screen.getByTestId("impersonation-only")).toHaveTextContent("needs the token exchange grant");
    expect(payload().upstream_identity.token_exchange.grant_type).toBe("jwt-bearer");
    expect(payload().upstream_identity.token_exchange.actor).toBeUndefined();
    expect(upstreamIdentityProblem(f, tyk517)).toBeNull();
  });

  it("shows nothing without OAuth 2.1 consumer authentication", () => {
    renderWithTheme(<Harness initial={{ ...exchangeForm(), consumer_auth: "auth_token" }} connection={tyk517} />);
    expect(screen.queryByTestId("token-exchange")).not.toBeInTheDocument();
  });

  it("asks to accept the upstream's audience, off by default, and names both limits", () => {
    expect(initialUpstream.accept_upstream_audience).toBe(false);
    renderWithTheme(<Harness initial={exchangeForm({ accept_upstream_audience: false })} connection={tyk517} />);
    const box = screen.getByTestId("accept-audience-box");
    expect(box).toHaveTextContent("also accepts tokens issued for https://orders");
    expect(box).toHaveTextContent("Analytics do not name the calling agent, and its calls are not booked to an App");
    expect(payload().upstream_identity.token_exchange.accept_upstream_audience).toBe(false);
    fireEvent.click(screen.getByTestId("accept-upstream-audience"));
    expect(payload().upstream_identity.token_exchange.accept_upstream_audience).toBe(true);
  });

  it("reads the audiences of a definition's token exchange", () => {
    const doc = (schemes, middleware) => JSON.stringify({ "x-tyk-api-gateway": { server: { authentication: { securitySchemes: schemes } }, middleware } });
    const te = { oauth21: { tokenExchange: { enabled: true, providers: [{ defaultTarget: { audience: "b" } }, { name: "none" }] } } };
    expect(exchangeAudiences(doc(te))).toEqual(["b"]);
    expect(exchangeAudiences(doc(te, { mcpTools: { x: { exchange: { enabled: true, audience: "a" } }, y: { exchange: { audience: "off" } } } }))).toEqual(["a", "b"]);
    expect(exchangeAudiences(doc({ oauth21: { tokenExchange: { enabled: true } } }))).toEqual([]);
    for (const text of ["", "{", "null", "{}", doc(null), doc({ a: null }), JSON.stringify({ tokenExchange: { enabled: true } })]) expect(exchangeAudiences(text)).toBeNull();
  });

  it("tells on the server page whether the upstream's audience is accepted", () => {
    const identity = { mode: "token_exchange", providers: [{ name: "corp", token_endpoint: "https://idp/token", grant_type: "token-exchange", audience: "https://orders" }] };
    const { rerender } = renderWithTheme(<UpstreamIdentitySummary identity={identity} audiences={["https://gw/orders", "https://orders"]} />);
    expect(screen.getByTestId("audience-accepted")).toHaveTextContent("A client that has one can call it without a token made for this server. Analytics do not name the calling agent, and its calls are not booked to an App.");
    expect(screen.queryByTestId("audience-not-accepted")).not.toBeInTheDocument();
    rerender(<UpstreamIdentitySummary identity={identity} audiences={["https://gw/orders"]} ownValidation />);
    expect(screen.getByTestId("audience-not-accepted")).toHaveTextContent("Tyk refuses the calls");
    expect(screen.queryByTestId("audience-accepted")).not.toBeInTheDocument();
    expect(screen.getByTestId("audience-not-accepted")).toHaveTextContent("Accept it when you push the definition");
    rerender(<UpstreamIdentitySummary identity={identity} audiences={["https://gw/orders"]} />);
    expect(screen.getByTestId("audience-not-accepted")).toHaveTextContent("at Tyk");
    // Without an audience nothing is exchanged, and no call is refused.
    const untargeted = { ...identity, providers: [{ ...identity.providers[0], audience: undefined }] };
    rerender(<UpstreamIdentitySummary identity={untargeted} audiences={["https://gw/orders"]} />);
    expect(screen.getByTestId("audience-missing")).toHaveTextContent("Tyk does not exchange the caller's token");
    expect(screen.queryByTestId("audience-not-accepted")).not.toBeInTheDocument();
    // With the JWT bearer grant it is exchanged, for an audience not known here.
    rerender(<UpstreamIdentitySummary identity={{ ...identity, providers: [{ ...untargeted.providers[0], grant_type: "jwt-bearer" }] }} audiences={["https://gw/orders"]} />);
    expect(screen.getByTestId("audience-unknown")).toHaveTextContent("names no audience");
    expect(screen.queryByTestId("audience-not-accepted")).not.toBeInTheDocument();
    expect(screen.queryByTestId("audience-missing")).not.toBeInTheDocument();
    // A proxy that checks no audience at all is neither, but still needs a target.
    rerender(<UpstreamIdentitySummary identity={untargeted} />);
    expect(screen.getByTestId("audience-missing")).toBeInTheDocument();
    rerender(<UpstreamIdentitySummary identity={identity} />);
    expect(screen.queryByTestId("audience-not-accepted")).not.toBeInTheDocument();
  });

  it("summarises a server's upstream identity without credentials", () => {
    const { rerender } = renderWithTheme(
      <UpstreamIdentitySummary
        identity={{ mode: "token_exchange", providers: [{ name: "corp", token_endpoint: "https://idp/token", grant_type: "token-exchange", audience: "https://orders", delegation: true, actor: { source: "client_credentials", require_may_act: true } }] }}
      />
    );
    expect(screen.getByTestId("upstream-identity")).toHaveTextContent("This server receives a delegated user + agent token");
    expect(screen.getByTestId("upstream-identity")).toHaveTextContent("may_act");
    rerender(<UpstreamIdentitySummary identity={{ mode: "token_exchange", providers: [{ name: "corp", token_endpoint: "https://idp/token", grant_type: "jwt-bearer", delegation: false }] }} />);
    expect(screen.getByTestId("upstream-identity")).toHaveTextContent("a token for the user (impersonation)");
    rerender(<UpstreamIdentitySummary identity={{ mode: "static_header", header_name: "X-Api-Key" }} />);
    expect(screen.getByTestId("upstream-identity")).toHaveTextContent("X-Api-Key");
    rerender(<UpstreamIdentitySummary identity={{ mode: "none" }} />);
    expect(screen.getByTestId("upstream-identity")).toHaveTextContent("No fixed header or token exchange is set");
    // An unknown or empty mode shows nothing rather than an empty box.
    rerender(<UpstreamIdentitySummary identity={{ mode: "" }} />);
    expect(screen.queryByTestId("upstream-identity")).not.toBeInTheDocument();
  });
});
