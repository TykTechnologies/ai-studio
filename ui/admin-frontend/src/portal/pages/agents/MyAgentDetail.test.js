import React from "react";
import { render, screen, fireEvent, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../../admin/utils/testTheme";
import MyAgentDetail from "./MyAgentDetail";
import { access, agent, usage } from "./fixtures";

jest.mock("../../../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn() },
}));
let mockEnterprise = true;
jest.mock("../../../admin/context/EditionContext", () => ({ useIsEnterprise: () => mockEnterprise }));
const mockNavigate = jest.fn();
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
}));

const pubClient = require("../../../admin/utils/pubClient").default;

const answer = (body) =>
  pubClient.get.mockImplementation((url) =>
    url === "/common/agent-identities/2" ? Promise.resolve({ data: body }) : Promise.reject({ response: { status: 404 } })
  );

const renderAt = (id = "2") =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[`/portal/agents/${id}`]}>
        <Routes>
          <Route path="/portal/agents/:id" element={<MyAgentDetail />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>
  );

const projectAgent = agent(2, {
  name: "Apollo: triage bot",
  description: "Sorts the inbox",
  owner_type: "project",
  mine: false,
  project_id: 42,
  project_name: "Apollo",
  agent_type: "codex",
  min_assurance: "delegated",
  can_manage: false,
  usage: usage({ current_spend: 7, percentage: 35 }),
  bindings: [
    { id: 5, kind: "key", value: "17", approval_status: "", assurance_levels: ["key"] },
    { id: 6, kind: "token_client", issuer_id: 3, tenant_id: "contoso", value: "client-abc", approval_status: "approved", assurance_levels: ["jwt", "delegated"] },
    { id: 8, kind: "spiffe", value: "spiffe://x/y", approval_status: "approved", assurance_levels: ["attested"] },
  ],
});

describe("MyAgentDetail", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockEnterprise = true;
  });

  it("shows owner, project, type, assurance, spend, last seen and the bound identities", async () => {
    answer({ data: { ...projectAgent, access: access() }, spend_tracked: true });
    renderAt();
    expect(await screen.findByText("Apollo: triage bot")).toBeInTheDocument();
    expect(screen.getByText("Sorts the inbox")).toBeInTheDocument();
    expect(screen.getByText("Read-only")).toBeInTheDocument();
    expect(screen.getByTestId("my-agent-owner")).toHaveTextContent("Project Apollo");
    expect(screen.getByTestId("my-agent-project")).toHaveTextContent("Apollo");
    expect(screen.getByText("codex")).toBeInTheDocument();
    expect(screen.getByText("delegated")).toBeInTheDocument();
    expect(screen.getByTestId("my-agent-spend")).toHaveTextContent("$7.00 of $20.00 (35%)");
    expect(screen.getByTestId("my-agent-last-seen")).toHaveTextContent(new Date("2026-12-20T10:00:00Z").toLocaleString());

    expect(screen.getByTestId("my-agent-access-intro")).toHaveTextContent("over the agent's budget or for how it signed in");

    const key = screen.getByTestId("my-agent-binding-5");
    expect(within(key).getByText("API key")).toBeInTheDocument();
    expect(within(key).getByText("17")).toBeInTheDocument();
    const client = screen.getByTestId("my-agent-binding-6");
    expect(within(client).getByText("Token client")).toBeInTheDocument();
    expect(within(client).getByText("client-abc")).toBeInTheDocument();
    expect(within(client).getByText("contoso")).toBeInTheDocument();
    expect(within(client).getByText("approved")).toBeInTheDocument();
    // How strongly each identifies the agent, apart from the required minimum.
    expect(within(key).getByText("key (shared secret)")).toBeInTheDocument();
    expect(within(client).getByText("jwt (agent alone), delegated (acting for a user)")).toBeInTheDocument();
    expect(within(screen.getByTestId("my-agent-binding-8")).getByText("attested (workload identity)")).toBeInTheDocument();
    expect(screen.getByText("Minimum assurance required")).toBeInTheDocument();
    expect(screen.getByLabelText("About assurance levels")).toBeInTheDocument();
  });

  it("says which calls last seen counts", async () => {
    answer({ data: agent(2, { last_seen_at: null }), spend_tracked: true });
    renderAt();
    expect(await screen.findByTestId("my-agent-last-seen")).toHaveTextContent("Not in the last 90 days");
    fireEvent.mouseOver(screen.getByLabelText("About last seen"));
    expect(await screen.findByRole("tooltip")).toHaveTextContent(
      "The latest model call, or MCP call through a Tyk Gateway, in the last 90 days. Calls to AI Studio's tools and data sources don't count."
    );
  });

  it("shows no Project field or assurance in the Community Edition, but a project that owns the agent", async () => {
    mockEnterprise = false;
    answer({ data: { ...projectAgent, min_assurance: "", access: access() }, spend_tracked: false });
    renderAt();
    const key = await screen.findByTestId("my-agent-binding-5");
    expect(screen.getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["Kind", "Identifier", "Tenant", "Approval"]);
    expect(within(key).getAllByRole("cell")).toHaveLength(4);
    // Owned by a project since an earlier Enterprise license: its owner is
    // still named, only the Project field is gone.
    expect(screen.getByTestId("my-agent-owner")).toHaveTextContent("Project Apollo");
    expect(screen.queryByTestId("my-agent-project")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("About assurance levels")).not.toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(/assurance|shared secret|delegated|attested/i);
  });

  it("shows a stored minimum assurance in the Community Edition, which refuses the agent's calls", async () => {
    mockEnterprise = false;
    answer({ data: agent(2, { min_assurance: "jwt" }), spend_tracked: false });
    renderAt();
    expect(await screen.findByText("Minimum assurance required")).toBeInTheDocument();
    expect(screen.getByText("jwt")).toBeInTheDocument();
  });

  it("shows my own agent as mine, without a budget in the Community Edition", async () => {
    mockEnterprise = false;
    answer({ data: agent(2, { name: "release-bot", bindings: undefined, access: access() }), spend_tracked: false });
    renderAt();
    expect(await screen.findByText("release-bot")).toBeInTheDocument();
    expect(screen.queryByText("Read-only")).not.toBeInTheDocument();
    expect(screen.getByTestId("my-agent-owner")).toHaveTextContent("You");
    expect(screen.queryByTestId("my-agent-project")).not.toBeInTheDocument();
    expect(screen.getByTestId("my-agent-access-intro")).toHaveTextContent("A call can still be refused, for example for how it signed in.");
    expect(document.body).not.toHaveTextContent(/budget|spend this period|\$/i);
    expect(screen.getByTestId("my-agent-no-bindings")).toBeInTheDocument();
  });

  it("says that my own agent has no project in the Enterprise Edition", async () => {
    answer({ data: agent(2), spend_tracked: true });
    renderAt();
    expect(await screen.findByTestId("my-agent-project")).toHaveTextContent("None");
  });

  it("leaves out the project of another member's agent when it is not one of mine", async () => {
    answer({ data: agent(2, { name: "colleague-bot", mine: false, can_manage: false, project_id: null }), spend_tracked: true });
    renderAt();
    expect(await screen.findByText("colleague-bot")).toBeInTheDocument();
    expect(screen.getByTestId("my-agent-owner")).toHaveTextContent("Another project member");
    expect(screen.queryByTestId("my-agent-project")).not.toBeInTheDocument();
    expect(screen.queryByText("None", { selector: "[data-testid=my-agent-project]" })).not.toBeInTheDocument();
  });

  const OFF_KEY = { id: 0, kind: "key", value: "17", approval_status: "approved", switched_off: true };
  const CLIENT = { id: 6, kind: "token_client", issuer_id: 3, tenant_id: "contoso", value: "client-abc", approval_status: "approved" };

  it("says that calls are refused when the key is off, with an approved client too", async () => {
    // Suspending it at its identity provider is not what stops it now.
    const servers = [{ id: 6, name: "Tickets", slug: "tickets", governance: { mode: "idp", issuers: ["https://idp.example"] } }];
    answer({
      data: agent(2, { key_active: false, bindings: [OFF_KEY, CLIENT], suspend_in: "idp", access: access({ mcp_servers: servers }) }),
      spend_tracked: true,
    });
    renderAt();
    expect(await screen.findByTestId("my-agent-off")).toHaveTextContent("key is switched off, so AI Studio's gateways refuse its calls");
    expect(within(screen.getByTestId("my-agent-binding-0")).getByText("Switched off")).toBeInTheDocument();
    expect(within(screen.getByTestId("my-agent-binding-6")).queryByText("Switched off")).not.toBeInTheDocument();
    expect(screen.getByText(/None of them works while its key is switched off/)).toBeInTheDocument();
    expect(screen.queryByTestId("my-agent-suspend-at-provider")).not.toBeInTheDocument();
  });

  it("says nothing of a key for an agent that has none", async () => {
    answer({ data: agent(2, { key_active: false, bindings: [CLIENT] }), spend_tracked: true });
    renderAt();
    await screen.findByTestId("my-agent-binding-6");
    expect(screen.queryByTestId("my-agent-off")).not.toBeInTheDocument();
    expect(screen.queryByText(/None of them works/)).not.toBeInTheDocument();
  });

  it("says when the App is off, not the key", async () => {
    answer({ data: agent(2, { app_active: false, bindings: [{ ...OFF_KEY, switched_off: undefined }] }), spend_tracked: true });
    renderAt();
    const notice = await screen.findByTestId("my-agent-off");
    expect(notice).toHaveTextContent("App is switched off, so AI Studio's gateways refuse its calls");
    expect(notice).not.toHaveTextContent("key");
    expect(screen.queryByText("Switched off")).not.toBeInTheDocument();
    expect(screen.queryByText(/None of them works/)).not.toBeInTheDocument();
  });

  it("lists a suspended agent's key as switched off", async () => {
    answer({ data: agent(2, { agent_status: "suspended", key_active: false, bindings: [OFF_KEY] }), spend_tracked: true });
    renderAt();
    expect(within(await screen.findByTestId("my-agent-binding-0")).getByText("Switched off")).toBeInTheDocument();
    expect(screen.queryByTestId("my-agent-off")).not.toBeInTheDocument();
  });

  const STUDIO = { mode: "studio" };
  const IDP = { mode: "idp", issuers: ["https://idp.example"] };

  it("lists what the agent can reach, each MCP server with who governs it", async () => {
    answer({
      data: agent(2, {
        suspend_in: "studio",
        access: access({
          models: [
            { kind: "llm", id: 1, name: "Claude EU", slug: "claude-eu", models: ["claude-*"], default_model: "claude-x", any_model: false },
            { kind: "llm", id: 2, name: "OpenAI", slug: "openai", models: [], default_model: "gpt-x", any_model: true },
            { kind: "model_router", id: 1, name: "Fast", slug: "fast", models: ["small"], any_model: false },
          ],
          tools: [{ id: 3, name: "Search", slug: "search", rest_access_enabled: true, mcp_access_enabled: true, operations: ["find", "get"] }],
          datasources: [{ id: 4, name: "Handbook" }],
          mcp_servers: [
            { id: 5, name: "Weather", slug: "weather", governance: STUDIO },
            { id: 6, name: "Tickets", slug: "tickets", governance: IDP },
            { id: 7, name: "Open", slug: "open", governance: { mode: "external" } },
            { id: 8, name: "Newer", slug: "newer", governance: { mode: "something" } },
          ],
        }),
      }),
      spend_tracked: true,
    });
    renderAt();
    const rowText = async (section, name) => within(await screen.findByTestId(section)).findByRole("row", { name: new RegExp(`^${name}`) });
    expect(await rowText("my-agent-models", "Claude EU")).toHaveTextContent("claude-* (default claude-x)");
    expect(await rowText("my-agent-models", "OpenAI")).toHaveTextContent("Any model (default gpt-x)");
    expect(await rowText("my-agent-models", "Fast")).toHaveTextContent("Model Router");
    expect(await rowText("my-agent-tools", "Search")).toHaveTextContent("REST, MCP");
    expect(await rowText("my-agent-tools", "Search")).toHaveTextContent("find, get");
    expect(await rowText("my-agent-mcp-servers", "Weather")).toHaveTextContent("Access managed by AI Studio");
    const tickets = await rowText("my-agent-mcp-servers", "Tickets");
    expect(tickets).toHaveTextContent("Access managed by your identity provider");
    expect(within(tickets).getByRole("link", { name: "https://idp.example" })).toBeInTheDocument();
    expect(await rowText("my-agent-mcp-servers", "Open")).toHaveTextContent("Access managed outside AI Studio");
    expect(await rowText("my-agent-mcp-servers", "Newer")).toHaveTextContent("cannot tell how access");
    expect(within(screen.getByTestId("my-agent-datasources")).getByText("Handbook")).toBeInTheDocument();
    expect(screen.queryByTestId("my-agent-suspend-at-provider")).not.toBeInTheDocument();
  });

  it("points to the identity provider when it governs everything the agent reaches", async () => {
    const data = agent(2, { suspend_in: "idp", access: access({ mcp_servers: [{ id: 6, name: "Tickets", slug: "tickets", governance: IDP }] }) });
    answer({ data, spend_tracked: true });
    const { unmount } = renderAt();
    const notice = await screen.findByTestId("my-agent-suspend-at-provider");
    expect(notice).toHaveTextContent("suspend it at your identity provider (https://idp.example)");
    expect(within(notice).getByRole("link", { name: "https://idp.example" })).toHaveAttribute("href", "https://idp.example");
    unmount();

    // Not to somebody who could not suspend it anyway.
    answer({ data: { ...data, can_manage: false }, spend_tracked: true });
    renderAt();
    expect(await screen.findByTestId("my-agent-mcp-servers")).toBeInTheDocument();
    expect(screen.queryByTestId("my-agent-suspend-at-provider")).not.toBeInTheDocument();
  });

  it("says that AI Studio refuses a suspended agent, and when it cannot tell", async () => {
    answer({ data: agent(2, { agent_status: "suspended", access: access() }), spend_tracked: true });
    const { unmount } = renderAt();
    expect(await screen.findByTestId("my-agent-access-intro")).toHaveTextContent("The agent is suspended");
    expect(screen.getByText("No MCP servers.")).toBeInTheDocument();
    unmount();

    answer({ data: agent(2, { suspend_in: "unknown" }), spend_tracked: true });
    renderAt();
    expect(await screen.findByTestId("my-agent-access-unknown")).toBeInTheDocument();
    expect(screen.getByTestId("my-agent-suspend-unknown")).toHaveTextContent("not known whether suspending");
    expect(screen.getByTestId("my-agent-suspend")).toBeInTheDocument();
    expect(screen.queryByTestId("my-agent-suspend-at-provider")).not.toBeInTheDocument();
  });

  const IDP_SERVER = { id: 6, name: "Tickets", slug: "tickets", governance: IDP };
  const EXTERNAL_SERVER = { id: 7, name: "Open", slug: "open", governance: { mode: "external" } };
  const STUDIO_SERVER = { id: 5, name: "Weather", slug: "weather", governance: STUDIO };

  describe.each([
    ["suspended", { agent_status: "suspended" }, /^Suspending does not stop/],
    ["revoked", { agent_status: "revoked" }, /^Revoking does not stop/],
    ["key off", { key_active: false, bindings: [OFF_KEY] }, /^Switching the key off does not stop/],
    ["App off", { app_active: false }, /^Switching the App off does not stop/],
  ])("%s", (_, state, stops) => {
    it.each([
      ["an identity provider's", [IDP_SERVER], "idp", ["Tickets"], ["by your identity provider, revoke"], ["outside AI Studio, or"]],
      ["an externally governed", [EXTERNAL_SERVER], "studio", ["Open"], ["outside AI Studio, or"], ["by your identity provider, revoke"]],
      ["a mix", [STUDIO_SERVER, IDP_SERVER, EXTERNAL_SERVER], "studio", ["Tickets", "Open"], ["by your identity provider, revoke", "outside AI Studio, or"], ["Weather"]],
    ])("names the servers it does not stop: %s", async (_name, servers, suspendIn, names, says, not) => {
      const data = agent(2, { ...state, suspend_in: suspendIn, access: access({ mcp_servers: servers }) });
      // Also to somebody who cannot manage the agent.
      answer({ data: { ...data, can_manage: false }, spend_tracked: true });
      const { unmount } = renderAt();
      const notice = await screen.findByTestId("my-agent-not-stopped");
      expect(within(notice).getByText(stops)).toBeInTheDocument();
      [...names, ...says].forEach((text) => expect(notice).toHaveTextContent(new RegExp(text)));
      not.forEach((text) => expect(notice).not.toHaveTextContent(text));
      // Whose gateways refuse its calls, once: not that all of them do.
      expect(screen.getAllByText(/AI Studio's gateways refuse its calls/)).toHaveLength(1);
      unmount();

      // Once: the notice where to suspend it would repeat it.
      answer({ data, spend_tracked: true });
      renderAt();
      expect(await screen.findByTestId("my-agent-not-stopped")).toBeInTheDocument();
      expect(screen.queryByTestId("my-agent-suspend-at-provider")).not.toBeInTheDocument();
    });

    it("says nothing of the kind when AI Studio governs every server", async () => {
      answer({ data: agent(2, { ...state, suspend_in: "studio", access: access({ mcp_servers: [STUDIO_SERVER] }) }), spend_tracked: true });
      renderAt();
      expect(await screen.findByTestId("my-agent-mcp-servers")).toBeInTheDocument();
      expect(screen.queryByTestId("my-agent-not-stopped")).not.toBeInTheDocument();
    });
  });

  it("says next to Suspend which servers it would not stop, to who can suspend it", async () => {
    const data = agent(2, { suspend_in: "studio", access: access({ mcp_servers: [STUDIO_SERVER, IDP_SERVER] }) });
    answer({ data, spend_tracked: true });
    const { unmount } = renderAt();
    expect(await screen.findByTestId("my-agent-suspend")).toBeInTheDocument();
    const notice = screen.getByTestId("my-agent-not-stopped");
    expect(notice).toHaveTextContent("Suspending does not stop");
    expect(notice).toHaveTextContent("Tickets");
    expect(notice).not.toHaveTextContent("Weather");
    expect(screen.queryByTestId("my-agent-suspend-unknown")).not.toBeInTheDocument();
    unmount();

    answer({ data: { ...data, can_manage: false }, spend_tracked: true });
    renderAt();
    expect(await screen.findByTestId("my-agent-mcp-servers")).toBeInTheDocument();
    expect(screen.queryByTestId("my-agent-not-stopped")).not.toBeInTheDocument();
  });

  it("shows the agent's own key, which has no binding id", async () => {
    answer({ data: agent(2, { bindings: [{ id: 0, kind: "key", value: "17", approval_status: "approved" }] }), spend_tracked: true });
    renderAt();
    const key = await screen.findByTestId("my-agent-binding-0");
    expect(within(key).getByText("API key")).toBeInTheDocument();
    expect(within(key).getByText("17")).toBeInTheDocument();
    expect(screen.queryByTestId("my-agent-no-bindings")).not.toBeInTheDocument();
  });

  it("does not suggest that a revoked agent comes back", async () => {
    answer({ data: agent(2, { agent_status: "revoked", access: access() }), spend_tracked: true });
    renderAt();
    const intro = await screen.findByTestId("my-agent-access-intro");
    expect(intro).toHaveTextContent("revoked for good");
    expect(intro).not.toHaveTextContent("when it is active");
  });

  it("answers an agent that is not mine as not found", async () => {
    answer({});
    renderAt("3");
    expect(await screen.findByTestId("my-agent-not-found")).toBeInTheDocument();
    fireEvent.click(screen.getByText("Back to agents"));
    expect(mockNavigate).toHaveBeenCalledWith("/portal/agents");
  });

  it("shows another error", async () => {
    pubClient.get.mockRejectedValue({ response: { status: 500, data: { errors: [{ detail: "reading the agent failed" }] } } });
    renderAt();
    expect(await screen.findByText("reading the agent failed")).toBeInTheDocument();
  });

  describe("suspend and resume (znqr.70)", () => {
    it("lets the owner suspend an active agent, then resume it", async () => {
      answer({ data: agent(2, { name: "release-bot" }), spend_tracked: true });
      pubClient.post.mockImplementation((url) =>
        Promise.resolve({
          data: {
            data: agent(2, { name: "release-bot", agent_status: url.endsWith("/suspend") ? "suspended" : "active" }),
            spend_tracked: true,
          },
        })
      );
      renderAt();
      fireEvent.click(await screen.findByTestId("my-agent-suspend"));
      expect(await screen.findByTestId("my-agent-resume")).toBeInTheDocument();
      expect(pubClient.post).toHaveBeenLastCalledWith("/common/agent-identities/2/suspend");
      expect(screen.queryByTestId("my-agent-suspend")).not.toBeInTheDocument();
      fireEvent.click(screen.getByTestId("my-agent-resume"));
      expect(await screen.findByTestId("my-agent-suspend")).toBeInTheDocument();
      expect(pubClient.post).toHaveBeenLastCalledWith("/common/agent-identities/2/resume");
    });

    it("names the keys that may still be on after a suspend, until the agent is resumed", async () => {
      answer({ data: agent(2, { can_manage: true }), spend_tracked: true });
      const warning = "The App's Tyk key …wxyz on Prod may still be on. AI Studio tries again with every sync.";
      pubClient.post.mockImplementation((url) =>
        Promise.resolve({
          data: url.endsWith("/suspend")
            ? { data: agent(2, { agent_status: "suspended", can_manage: true }), spend_tracked: true, warnings: [warning] }
            : { data: agent(2, { can_manage: true }), spend_tracked: true },
        })
      );
      renderAt();
      fireEvent.click(await screen.findByTestId("my-agent-suspend"));
      expect(await screen.findByTestId("my-agent-key-warning")).toHaveTextContent(warning);
      fireEvent.click(screen.getByTestId("my-agent-resume"));
      await screen.findByTestId("my-agent-suspend");
      expect(screen.queryByTestId("my-agent-key-warning")).not.toBeInTheDocument();
    });

    it("says an administrator suspended it and offers no Resume", async () => {
      answer({ data: agent(2, { agent_status: "suspended", suspended_by_admin: true }), spend_tracked: true });
      renderAt();
      expect(await screen.findByTestId("my-agent-admin-suspended-2")).toBeInTheDocument();
      expect(screen.getByText(/Only an administrator can resume it/)).toBeInTheDocument();
      expect(screen.queryByTestId("my-agent-resume")).not.toBeInTheDocument();
    });

    it("offers nothing on a read-only or revoked agent", async () => {
      answer({ data: projectAgent, spend_tracked: true });
      const { unmount } = renderAt();
      await screen.findByText("Apollo: triage bot");
      expect(screen.queryByTestId("my-agent-suspend")).not.toBeInTheDocument();
      expect(screen.queryByTestId("my-agent-resume")).not.toBeInTheDocument();
      unmount();

      answer({ data: agent(2, { name: "gone", agent_status: "revoked" }), spend_tracked: true });
      renderAt();
      await screen.findByText("gone");
      expect(screen.queryByTestId("my-agent-suspend")).not.toBeInTheDocument();
      expect(screen.queryByTestId("my-agent-resume")).not.toBeInTheDocument();
    });

    it("shows why a change was refused", async () => {
      answer({ data: agent(2, { name: "release-bot" }), spend_tracked: true });
      pubClient.post.mockRejectedValue({ response: { status: 409, data: { errors: [{ detail: "the agent awaits approval" }] } } });
      renderAt();
      fireEvent.click(await screen.findByTestId("my-agent-suspend"));
      expect(await screen.findByText("the agent awaits approval")).toBeInTheDocument();
    });

    it("says an agent awaiting an administrator awaits approval", async () => {
      answer({ data: agent(2, { name: "new-bot", awaiting_approval: true }), spend_tracked: true });
      renderAt();
      expect(await screen.findByTestId("my-agent-awaiting")).toHaveTextContent("awaits an administrator's approval");
      expect(screen.getByTestId("my-agent-awaiting-2")).toHaveTextContent("Awaiting approval");
    });

    // A user's agent is stored as active while it waits, a project's as
    // suspended. Neither is what the page says (znqr.576).
    it.each(["active", "suspended"])("shows neither a status nor its text while a %s agent awaits approval", async (agent_status) => {
      const servers = [{ id: 6, name: "Tickets", slug: "tickets", governance: { mode: "idp", issuers: ["https://idp.example"] } }];
      const bindings = [{ id: 0, kind: "key", value: "17", switched_off: true }];
      answer({ data: agent(2, { agent_status, bindings, awaiting_approval: true, access: access({ mcp_servers: servers }) }), spend_tracked: true });
      renderAt();
      expect(await screen.findByTestId("my-agent-access-intro")).toHaveTextContent("This is what it can reach once it is approved.");
      expect(screen.queryByText(agent_status)).not.toBeInTheDocument();
      expect(document.body).not.toHaveTextContent(/is suspended|can still be refused/);
      expect(screen.getAllByTestId("my-agent-not-stopped")).toHaveLength(1);
      expect(screen.getByTestId("my-agent-not-stopped")).toHaveTextContent(/^Waiting for approval does not stop/);
    });

    it.each(["active", "suspended"])("offers no Suspend or Resume while a %s agent awaits approval", async (agent_status) => {
      answer({ data: agent(2, { agent_status, awaiting_approval: true }), spend_tracked: true });
      renderAt();
      await screen.findByTestId("my-agent-awaiting");
      expect(screen.queryByTestId("my-agent-suspend")).not.toBeInTheDocument();
      expect(screen.queryByTestId("my-agent-resume")).not.toBeInTheDocument();
    });

    it("with its App off, says its calls are refused whatever its identities, and still offers Suspend", async () => {
      const bindings = [
        { id: 5, kind: "key", value: "17", approval_status: "approved" },
        { id: 6, kind: "token_client", issuer_id: 3, tenant_id: "contoso", value: "client-abc", approval_status: "approved" },
      ];
      answer({ data: agent(2, { app_active: false, bindings }), spend_tracked: true });
      renderAt();
      expect(await screen.findByText(/App is switched off, so AI Studio's gateways refuse its calls/)).toBeInTheDocument();
      expect(screen.getByTestId("my-agent-suspend")).toBeInTheDocument();
    });

    it("offers no Suspend for an agent to suspend at its identity provider", async () => {
      answer({ data: agent(2, { suspend_in: "idp" }), spend_tracked: true });
      renderAt();
      await screen.findByTestId("my-agent-suspend-at-provider");
      expect(screen.queryByTestId("my-agent-suspend")).not.toBeInTheDocument();
    });

    it("says nothing of approval for an approved agent", async () => {
      answer({ data: agent(2, { name: "old-bot", awaiting_approval: false }), spend_tracked: true });
      renderAt();
      await screen.findByText("old-bot");
      expect(screen.queryByTestId("my-agent-awaiting")).not.toBeInTheDocument();
      expect(screen.queryByTestId("my-agent-awaiting-2")).not.toBeInTheDocument();
    });
  });
});
