import React from "react";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { UnsavedChangesProvider } from "../../components/unsaved-changes";
import testTheme from "../utils/testTheme";
import AgentPolicyDetail from "./AgentPolicyDetail";
import AgentPolicyEditor from "./AgentPolicyEditor";
import apiClient from "../utils/apiClient";

jest.mock("../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: () => true, canAnywhere: () => true }) }));
let mockEnterprise = true;
jest.mock("../context/EditionContext", () => ({ useEdition: () => ({ isEnterprise: mockEnterprise }) }));

const answer = (data) => Promise.resolve({ data: { data } });
const refuse = (status, ...details) => Promise.reject({ response: { status, data: { errors: details.map((detail) => ({ detail })) } } });

let current;
let policies;
let preview;
let publish;
const agent = (more) => ({ agent_type: "claude_code", assigned: true, warnings: [], not_enforced: [], changes: [], files: [], ...more });

// The bodies of the requests to a path, as text.
const sent = (path) => apiClient.post.mock.calls.filter(([url]) => url === `/policy-packs/eng/${path}`).map(([, body]) => body);
const lastPolicy = () => JSON.parse(sent("preview").at(-1)).policy;
const json = () => screen.getByLabelText("Policy as JSON");
const openJSON = () => fireEvent.click(screen.getByRole("tab", { name: "JSON" }));
const openForm = () => fireEvent.click(screen.getByRole("tab", { name: "Form" }));
const section = (key) => within(screen.getByTestId(`section-${key}`));
const previewed = () => waitFor(() => expect(screen.getByRole("button", { name: "Publish" })).toBeEnabled(), { timeout: 3000 });

const renderEditor = async () => {
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/admin/agent-policies/eng/edit"]}>
        <UnsavedChangesProvider>
          <Routes>
            <Route path="/admin/agent-policies/:id" element={<AgentPolicyDetail />} />
            <Route path="/admin/agent-policies/:id/edit" element={<AgentPolicyEditor />} />
          </Routes>
        </UnsavedChangesProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );
  await screen.findByRole("tab", { name: "Form" });
};

beforeEach(() => {
  jest.clearAllMocks();
  mockEnterprise = true;
  current = "1";
  policies = { 1: { schema_version: 1, models: { enforcement: "default", default: "model-1" } } };
  preview = () => answer({ current_version: current, agents: [agent()] });
  publish = () => {
    current = "2";
    policies[2] = policies[1];
    return answer({ version: "2", agents: [] });
  };
  apiClient.get.mockImplementation((url) => {
    if (url === "/policy-packs/eng") return answer({ id: "eng", name: "Engineering", current_version: current });
    if (url === "/agent-types") return answer([{ id: "claude_code", name: "Claude Code" }, { id: "codex", name: "Codex" }]);
    const version = url.match(/versions\/(.+)$/)?.[1];
    if (version) return answer({ version, checksum: "sum", policy: policies[version] });
    return answer([]);
  });
  apiClient.post.mockImplementation((url) => (url.endsWith("/preview") ? preview() : publish()));
});

describe("AgentPolicyEditor form", () => {
  it("edits the text of the JSON view, and keeps what it cannot show", async () => {
    policies[1] = {
      schema_version: 1,
      later: { a: 1 },
      models: { enforcement: "lock", default: "model-1", later: true },
      permissions: { deny: ["read:a\nb"], ask: ["shell:rm *"] },
      sandbox: "strict",
    };
    await renderEditor();
    expect(screen.getAllByText("Only in the JSON view, and kept as it is: later")).toHaveLength(2);
    expect(section("permissions").getByText(/Deny: the form cannot show this value/)).toBeInTheDocument();
    expect(screen.getByText(/The form cannot show this section/)).toBeInTheDocument();
    fireEvent.change(section("models").getByLabelText("Default model"), { target: { value: "model-9" } });
    fireEvent.change(section("permissions").getByLabelText("Ask"), { target: { value: "shell:rm *\n\nwrite:~/x " } });
    openJSON();
    const expected = {
      schema_version: 1,
      later: { a: 1 },
      models: { enforcement: "lock", default: "model-9", later: true },
      permissions: { deny: ["read:a\nb"], ask: ["shell:rm *", "write:~/x"] },
      sandbox: "strict",
    };
    expect(JSON.parse(json().value)).toEqual(expected);
    await previewed();
    expect(lastPolicy()).toEqual(expected);
  });

  it("shows what is typed as JSON", async () => {
    await renderEditor();
    openJSON();
    fireEvent.change(json(), { target: { value: '{"schema_version":1,"models":{"default":"typed"}}' } });
    openForm();
    expect(section("models").getByLabelText("Default model")).toHaveValue("typed");
    openJSON();
    fireEvent.change(json(), { target: { value: "{" } });
    expect(await screen.findByText(/Not valid JSON/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Publish" })).toBeDisabled();
    openForm();
    expect(screen.getByText(/The form cannot show this policy/)).toBeInTheDocument();
  });

  it("adds, locks and removes sections", async () => {
    await renderEditor();
    const state = (key) => section(key).getByLabelText(/enforcement$/);
    expect(state("sandbox")).toHaveValue("none");
    fireEvent.change(state("sandbox"), { target: { value: "lock" } });
    fireEvent.click(section("sandbox").getByLabelText(/only reach the hosts listed/));
    openJSON();
    expect(JSON.parse(json().value).sandbox).toEqual({ enforcement: "lock", mode: "workspace_write", network: { allow: [] } });
    openForm();
    fireEvent.click(section("sandbox").getByLabelText(/only reach the hosts listed/));
    fireEvent.change(state("models"), { target: { value: "none" } });
    openJSON();
    expect(JSON.parse(json().value)).toEqual({ schema_version: 1, sandbox: { enforcement: "lock", mode: "workspace_write" } });
  });

  it("restores a section that is switched off and on again", async () => {
    await renderEditor();
    const state = section("models").getByLabelText(/enforcement$/);
    fireEvent.change(state, { target: { value: "none" } });
    fireEvent.change(state, { target: { value: "default" } });
    expect(section("models").getByLabelText("Default model")).toHaveValue("model-1");
  });

  it("edits MCP servers and hooks", async () => {
    policies[1] = { schema_version: 1, mcp: {}, hooks: { commands: [] } };
    await renderEditor();
    const required = within(section("mcp").getByRole("group", { name: "Servers set up for every user" }));
    fireEvent.click(required.getByRole("button", { name: "Add server" }));
    fireEvent.change(required.getByLabelText("Name"), { target: { value: "jira" } });
    fireEvent.change(required.getByLabelText("By"), { target: { value: "command" } });
    fireEvent.change(required.getByLabelText("Command"), { target: { value: "npx\n-y\njira" } });
    const denied = within(section("mcp").getByRole("group", { name: "Denied servers" }));
    fireEvent.click(denied.getByRole("button", { name: "Add server" }));
    fireEvent.click(denied.getByRole("button", { name: "Add server" }));
    fireEvent.change(denied.getAllByLabelText("Name")[1], { target: { value: "b" } });
    fireEvent.click(denied.getByRole("button", { name: "Remove Denied servers 1" }));
    fireEvent.click(section("hooks").getByRole("button", { name: "Add hook" }));
    fireEvent.change(section("hooks").getByLabelText("Event"), { target: { value: "stop" } });
    fireEvent.change(section("hooks").getByLabelText("Command"), { target: { value: "echo done" } });
    fireEvent.change(section("hooks").getByLabelText("Timeout (seconds)"), { target: { value: "5" } });
    openJSON();
    expect(JSON.parse(json().value)).toEqual({
      schema_version: 1,
      mcp: { required: [{ name: "jira", command: ["npx", "-y", "jira"] }], deny: [{ name: "b" }] },
      hooks: { commands: [{ event: "stop", command: "echo done", timeout_seconds: 5 }] },
    });
  });

  it("edits an allowed MCP server that has a name and a URL", async () => {
    policies[1] = { schema_version: 1, mcp: { allow: [{ name: "a", url: "https://a" }, { name: "b" }] } };
    await renderEditor();
    const allowed = within(section("mcp").getByRole("group", { name: "Allowed servers" }));
    expect(allowed.getByLabelText("URL")).toHaveValue("https://a");
    const names = () => allowed.getAllByLabelText(/^Only with this name/);
    expect(names()).toHaveLength(1);
    fireEvent.change(names()[0], { target: { value: "" } });
    fireEvent.change(allowed.getAllByLabelText("By")[1], { target: { value: "command" } });
    fireEvent.change(allowed.getByLabelText("Command"), { target: { value: "run" } });
    fireEvent.change(names()[1], { target: { value: "c" } });
    openJSON();
    expect(JSON.parse(json().value).mcp).toEqual({ allow: [{ url: "https://a" }, { command: ["run"], name: "c" }] });
  });

  it("edits tool rules, with an ID from the rule and log-only mode first", async () => {
    await renderEditor();
    fireEvent.change(section("tool_rules").getByLabelText(/enforcement$/), { target: { value: "lock" } });
    const rules = section("tool_rules");
    fireEvent.click(rules.getByRole("button", { name: "Add rule" }));
    expect(rules.getByText(/^Needed/)).toBeInTheDocument();
    fireEvent.change(rules.getByLabelText("Rule"), { target: { value: "shell:git push --force*" } });
    expect(rules.getByLabelText("ID")).toHaveValue("git-push-force");
    expect(rules.getByText("shell:git push *--force*")).toBeInTheDocument();
    fireEvent.change(rules.getByLabelText("Rule"), { target: { value: "shell:git push *--force*" } });
    expect(rules.queryByText(/This misses/)).not.toBeInTheDocument();
    expect(rules.queryByLabelText("Block when a check fails")).not.toBeInTheDocument();
    const saved = () => {
      openJSON();
      const { tool_rules } = JSON.parse(json().value);
      openForm();
      return tool_rules;
    };
    const rule = { id: "git-push-force", rule: "shell:git push *--force*", outcome: "deny", mode: "log_only" };
    expect(saved()).toEqual({ enforcement: "lock", rules: [rule] });

    fireEvent.change(section("tool_rules").getByLabelText("Mode"), { target: { value: "enforce" } });
    expect(section("tool_rules").queryByText(/large share/)).not.toBeInTheDocument();
    fireEvent.click(section("tool_rules").getByLabelText("Block when a check fails"));
    expect(section("tool_rules").getByText(/large share of ordinary commands, and most of them on Windows.*Run the rule in log only first/)).toBeInTheDocument();
    fireEvent.change(section("tool_rules").getByLabelText("ID"), { target: { value: "no-force" } });
    fireEvent.change(section("tool_rules").getByLabelText("Reason (optional)"), { target: { value: "No." } });
    fireEvent.change(section("tool_rules").getByLabelText("Rule"), { target: { value: "shell:git push * -f*" } });
    expect(saved().rules).toEqual([{ ...rule, id: "no-force", rule: "shell:git push * -f*", mode: "enforce", reason: "No.", on_unavailable: "deny" }]);

    // AI Studio refuses it for any other rule, so it goes.
    fireEvent.change(section("tool_rules").getByLabelText("Outcome"), { target: { value: "ask" } });
    expect(section("tool_rules").queryByLabelText("Block when a check fails")).not.toBeInTheDocument();
    expect(saved().rules[0]).not.toHaveProperty("on_unavailable");
  });

  it("fixes the ID of a published tool rule, and refuses it to others", async () => {
    const rule = { id: "rm", rule: "shell:rm *", outcome: "deny", mode: "enforce", on_unavailable: "allow" };
    policies[1] = { schema_version: 1, tool_rules: { rules: [rule] } };
    await renderEditor();
    const rules = section("tool_rules");
    expect(rules.getByLabelText("ID")).toBeDisabled();
    fireEvent.change(rules.getByLabelText("Rule"), { target: { value: "shell:rm -r *" } });
    expect(rules.getByLabelText("ID")).toHaveValue("rm");
    fireEvent.click(rules.getByRole("button", { name: "Add rule" }));
    const id = () => rules.getAllByLabelText("ID").at(-1);
    fireEvent.change(id(), { target: { value: "rm" } });
    expect(rules.getByText("Another rule has this ID.")).toBeInTheDocument();
    expect(id()).toBeEnabled();
    fireEvent.change(id(), { target: { value: "-rm" } });
    expect(rules.getByText(/^Letters, digits/)).toBeInTheDocument();
    // Without the published rule, its ID is free while someone types past it.
    fireEvent.click(rules.getByRole("button", { name: "Remove Tool rules 1" }));
    fireEvent.change(id(), { target: { value: "rm" } });
    expect(id()).toBeEnabled();
  });

  it("does not fix the ID of a new rule when the published one with that ID goes", async () => {
    policies[1] = { schema_version: 1, tool_rules: { rules: [{ id: "rm", rule: "shell:rm *", outcome: "deny", mode: "enforce" }] } };
    await renderEditor();
    const rules = section("tool_rules");
    fireEvent.click(rules.getByRole("button", { name: "Add rule" }));
    fireEvent.change(rules.getAllByLabelText("ID").at(-1), { target: { value: "rm" } });
    fireEvent.click(rules.getByRole("button", { name: "Remove Tool rules 1" }));
    expect(rules.getByLabelText("ID")).toHaveValue("rm");
    expect(rules.getByLabelText("ID")).toBeEnabled();
  });

  it("asks for a locked sandbox with tool rules", async () => {
    policies[1] = { schema_version: 1, tool_rules: { rules: [] }, sandbox: { mode: "workspace_write" } };
    await renderEditor();
    expect(section("tool_rules").getByText("For Codex, also lock the Sandbox section. Tool rules for Codex rely on it.")).toBeInTheDocument();
    fireEvent.change(section("sandbox").getByLabelText(/enforcement$/), { target: { value: "lock" } });
    expect(section("tool_rules").queryByText(/For Codex/)).not.toBeInTheDocument();
  });

  it("offers no tool rules in the Community Edition", async () => {
    mockEnterprise = false;
    await renderEditor();
    for (const name of ["Default (Enterprise)", "Locked (Enterprise)"]) {
      expect(section("tool_rules").getByRole("option", { name })).toBeDisabled();
    }
  });

  it("switches the lists of MCP servers between enforced and only recorded", async () => {
    policies[1] = { schema_version: 1, mcp: { deny: [{ name: "a" }] } };
    await renderEditor();
    const mode = () => section("mcp").getByLabelText("What the allowed and denied servers do");
    const mcp = () => {
      openJSON();
      const { value } = json();
      openForm();
      return JSON.parse(value).mcp;
    };
    expect(mode()).toHaveValue("enforce");
    expect(section("mcp").getByText(/would not have been allowed/)).toBeInTheDocument();
    fireEvent.change(mode(), { target: { value: "log_only" } });
    expect(mcp()).toEqual({ deny: [{ name: "a" }], mode: "log_only" });
    expect(mode()).toHaveValue("log_only");
    fireEvent.change(mode(), { target: { value: "enforce" } });
    expect(mcp()).toEqual({ deny: [{ name: "a" }] });
  });

  it("offers no locks in the Community Edition, and shows what AI Studio says", async () => {
    mockEnterprise = false;
    preview = () => refuse(402, "Locks need Enterprise.");
    policies[1].models.enforcement = "lock";
    await renderEditor();
    expect(section("sandbox").getByRole("option", { name: "Locked (Enterprise)" })).toBeDisabled();
    expect(await screen.findByText("Locks need Enterprise.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Publish" })).toBeDisabled();
  });
});

describe("AgentPolicyEditor sign-in modes", () => {
  const modes = ["Its built-in gateway login", "A helper command (tyk-ai token)", "Its built-in OAuth login"];
  const manage = () =>
    fireEvent.change(section("credential").getByLabelText("Sign-in to the gateway: enforcement"), { target: { value: "default" } });

  it("offers only the user's own key in the Community Edition", async () => {
    mockEnterprise = false;
    await renderEditor();
    manage();
    for (const name of modes) {
      expect(section("credential").getByRole("option", { name: `${name} (Enterprise)` })).toBeDisabled();
    }
    openJSON();
    expect(JSON.parse(json().value).credential).toEqual({ mode: "static", enforcement: "default" });
  });

  it("offers all of them in the Enterprise Edition", async () => {
    await renderEditor();
    manage();
    for (const name of modes) expect(section("credential").getByRole("option", { name })).toBeEnabled();
    openJSON();
    expect(JSON.parse(json().value).credential).toEqual({ mode: "gateway_login", enforcement: "default" });
  });
});

describe("AgentPolicyEditor preview", () => {
  it("shows each agent type with its files, differences and changes", async () => {
    const lost = { code: "not_enforced", field: "sandbox.mode", message: "It can still write." };
    preview = () =>
      answer({
        current_version: "1",
        note: "Generic gets nothing.",
        agents: [
          agent({
            warnings: [lost, { code: "requires", field: "gateway", message: "Needs a login." }],
            not_enforced: [lost],
            files: [{ name: "settings.json", content: '{"model": "x"}' }],
            changes: [
              { kind: "changed", file: "settings.json", path: ["env", "MODEL"], old: "a", new: false },
              { kind: "added", file: "settings.json", path: ["rules"], list: "last_wins", position: 3, new: "deny" },
            ],
          }),
          agent({ agent_type: "codex", assigned: false, refused: "no address" }),
        ],
      });
    await renderEditor();
    const claude = within(await screen.findByTestId("preview-claude_code", {}, { timeout: 3000 }));
    expect(claude.getAllByText(/It can still write/)).toHaveLength(1);
    expect(claude.getByText(/Needs a login/)).toBeInTheDocument();
    expect(claude.getByText('{"model": "x"}')).toBeInTheDocument();
    const changes = within(claude.getByRole("list", { name: "Changes" })).getAllByRole("listitem");
    expect(changes[0]).toHaveTextContent('Changed env › MODEL in settings.jsonBefore: "a"After: false');
    expect(changes[1]).toHaveTextContent('Added rules in settings.json, rule 3After: "deny"');
    expect(screen.getByText("Generic gets nothing.")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("tab", { name: "Codex" }));
    expect(screen.getByText("It gets no settings: no address")).toBeInTheDocument();
    expect(screen.getByText("The policy is not assigned to this agent type.")).toBeInTheDocument();
  });

  it("lists every problem, and drops an answer for an older text", async () => {
    let first;
    preview = () => new Promise((resolve) => { first = resolve; });
    await renderEditor();
    await waitFor(() => expect(first).toBeDefined(), { timeout: 3000 });
    preview = () => refuse(400, "models.default is too long", "gateway needs base_urls");
    fireEvent.change(section("models").getByLabelText("Default model"), { target: { value: "x" } });
    const problems = await screen.findByTestId("policy-problems", {}, { timeout: 3000 });
    expect(problems).toHaveTextContent("models.default is too long");
    expect(problems).toHaveTextContent("gateway needs base_urls");
    await act(async () => first({ data: { data: { agents: [agent()] } } }));
    expect(screen.getByTestId("policy-problems")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Publish" })).toBeDisabled();
  });
});

describe("AgentPolicyEditor publish", () => {
  const openDialog = async () => {
    await previewed();
    fireEvent.click(screen.getByRole("button", { name: "Publish" }));
    const dialog = within(await screen.findByRole("dialog", { name: "Publish policy" }));
    await waitFor(() => expect(dialog.getByRole("button", { name: "Publish" })).toBeEnabled());
    return dialog;
  };

  it("shows the changes, publishes the text as it is, and goes back to the policy", async () => {
    preview = () =>
      answer({
        current_version: current,
        agents: [
          agent({ changes: [{ kind: "removed", file: "settings.json", path: ["model"], old: "a" }] }),
          agent({ agent_type: "codex", assigned: false }),
        ],
      });
    await renderEditor();
    openJSON();
    const text = '{"schema_version":1,"models":{"default":"a","default":"b"}}';
    fireEvent.change(json(), { target: { value: text } });
    const dialog = await openDialog();
    expect(dialog.getByTestId("publish-claude_code")).toHaveTextContent("Removed model");
    expect(dialog.queryByTestId("publish-codex")).not.toBeInTheDocument();
    expect(dialog.queryByText(/after you opened the editor/)).not.toBeInTheDocument();
    fireEvent.click(dialog.getByRole("button", { name: "Publish" }));
    expect(await screen.findByText("Version 2 is now the current version.")).toBeInTheDocument();
    expect(sent("versions")).toEqual([`{"policy":${text},"confirmed_agent_types":[]}`]);
  });

  describe("to some teams first", () => {
    let groups;
    beforeEach(() => {
      groups = [{ id: "4", attributes: { name: "Platform" } }, { id: "5", attributes: { name: "Design" } }];
      const get = apiClient.get.getMockImplementation();
      apiClient.get.mockImplementation((url) => (url === "/groups" ? answer(groups) : get(url)));
    });

    it("starts a rollout for the chosen teams", async () => {
      publish = () => answer({ id: 8, version: "2", group_ids: [5], state: "active" });
      await renderEditor();
      const dialog = await openDialog();
      fireEvent.click(await dialog.findByLabelText("Some teams first"));
      const start = dialog.getByRole("button", { name: "Start rollout" });
      expect(start).toBeDisabled();
      expect(dialog.getByText(/Everyone else keeps version 1/)).toBeInTheDocument();
      fireEvent.mouseDown(dialog.getByLabelText("Teams"));
      fireEvent.click(await screen.findByRole("option", { name: "Design" }));
      fireEvent.click(start);
      expect(await screen.findByText("Version 2 now goes to Design first.")).toBeInTheDocument();
      expect(sent("versions")).toEqual([]);
      expect(sent("rollouts").map((body) => JSON.parse(body))).toEqual([{ policy: policies[1], group_ids: [5], confirmed_agent_types: [] }]);
    });

    it("says that teams make no difference for files on the machine", async () => {
      const codex = agent({ agent_type: "codex" });
      const opencode = agent({ agent_type: "opencode", warnings: [{ code: "exposes", field: "credential.mode", message: "The credential is not locked." }] });
      preview = () => answer({ current_version: "1", agents: [codex, opencode] });
      await renderEditor();
      const dialog = await openDialog();
      const shown = within(await dialog.findByTestId("publish-opencode"));
      expect(shown.queryByText(/Teams make no difference here/)).not.toBeInTheDocument();
      fireEvent.click(await dialog.findByLabelText("Some teams first"));
      expect(shown.getByText(/Teams make no difference here/)).toBeInTheDocument();
      expect(shown.getByRole("alert")).toHaveTextContent("The credential is not locked.");
      expect(within(dialog.getByTestId("publish-codex")).queryByText(/Teams make no difference here/)).not.toBeInTheDocument();
    });

    it("is not offered in the Community Edition, without teams or before the first version", async () => {
      const offered = async () => {
        const dialog = await openDialog();
        await act(() => new Promise((done) => setTimeout(done, 0)));
        return dialog.queryByLabelText("Some teams first") !== null;
      };
      mockEnterprise = false;
      await renderEditor();
      expect(await offered()).toBe(false);
      cleanup();
      mockEnterprise = true;
      groups = [];
      await renderEditor();
      expect(await offered()).toBe(false);
      cleanup();
      groups = [{ id: "4", attributes: { name: "Platform" } }];
      current = "";
      await renderEditor();
      expect(await offered()).toBe(false);
    });
  });

  it("does not publish over a version that it did not compare with", async () => {
    await renderEditor();
    const dialog = await openDialog();
    current = "5";
    fireEvent.click(dialog.getByRole("button", { name: "Publish" }));
    expect(await dialog.findByText(/Version 5 was published after you opened the editor/)).toBeInTheDocument();
    expect(sent("versions")).toEqual([]);
    publish = () => answer({ version: "6", agents: [] });
    policies[5] = policies[1];
    fireEvent.click(dialog.getByRole("button", { name: "Publish" }));
    expect(await screen.findByText("Version 6 is now the current version.")).toBeInTheDocument();
    expect(sent("versions")).toHaveLength(1);
  });

  it("says in the preview and before publishing what the policy cannot lock", async () => {
    const exposes = { code: "exposes", field: "credential.mode", message: "The credential is not locked." };
    const opencode = agent({ agent_type: "opencode", warnings: [exposes] });
    preview = () => answer({ current_version: "1", agents: [opencode] });
    await renderEditor();
    const shown = within(await screen.findByTestId("preview-opencode", undefined, { timeout: 3000 }));
    expect(shown.getByRole("alert")).toHaveTextContent("The credential is not locked.");
    expect(shown.getAllByText(/The credential is not locked/)).toHaveLength(1);
    const dialog = await openDialog();
    expect(within(await dialog.findByTestId("publish-opencode")).getByRole("alert")).toHaveTextContent("The credential is not locked.");
  });

  it("asks for a confirmation if an agent may not work with the policy", async () => {
    const blocked = { code: "may_fail", field: "permissions.deny", message: "It needs a sandbox on Windows." };
    const codex = agent({ agent_type: "codex", warnings: [blocked], may_fail: [blocked] });
    preview = () => answer({ current_version: "1", agents: [codex] });
    publish = () => Promise.reject({ response: { status: 409, data: { needs_confirmation: [codex] } } });
    await renderEditor();
    const shown = within(await screen.findByTestId("preview-codex", undefined, { timeout: 3000 }));
    expect(shown.getByRole("alert")).toHaveTextContent("This can stop agents from working:permissions.deny It needs a sandbox on Windows.");
    expect(shown.getAllByText(/It needs a sandbox/)).toHaveLength(1);
    const dialog = await openDialog();
    fireEvent.click(dialog.getByRole("button", { name: "Publish" }));
    const asked = await screen.findByTestId("confirm-codex");
    expect(asked).toHaveTextContent("This can stop agents from working:permissions.deny It needs a sandbox on Windows.");
    expect(asked).not.toHaveTextContent("not enforced");
    expect(screen.getByRole("button", { name: "Continue" })).toBeDisabled();
  });

  it("checks the version again after a confirmation, and sends the same policy", async () => {
    const needs = { response: { status: 409, data: { needs_confirmation: [{ agent_type: "codex", not_enforced: [] }] } } };
    publish = () => Promise.reject(needs);
    await renderEditor();
    const dialog = await openDialog();
    const confirm = async () => {
      fireEvent.click(await screen.findByLabelText("I accept this for Codex"));
      fireEvent.click(screen.getByRole("button", { name: "Continue" }));
      await waitFor(() => expect(screen.queryByLabelText("I accept this for Codex")).not.toBeInTheDocument());
    };
    fireEvent.click(dialog.getByRole("button", { name: "Publish" }));
    await screen.findByLabelText("I accept this for Codex");
    current = "5";
    policies[5] = policies[1];
    await confirm();
    expect(await dialog.findByText(/Version 5 was published/)).toBeInTheDocument();
    expect(sent("versions")).toHaveLength(1);
    // What was confirmed for the comparison with version 1 is asked again.
    fireEvent.click(dialog.getByRole("button", { name: "Publish" }));
    await screen.findByLabelText("I accept this for Codex");
    publish = () => answer({ version: "6", agents: [] });
    await confirm();
    expect(await screen.findByText("Version 6 is now the current version.")).toBeInTheDocument();
    const bodies = sent("versions").map((b) => JSON.parse(b));
    expect(bodies.map((b) => b.confirmed_agent_types)).toEqual([[], [], ["codex"]]);
    expect(new Set(bodies.map((b) => JSON.stringify(b.policy))).size).toBe(1);
  });

  it("stays open with the reason when it is refused", async () => {
    publish = () => refuse(400, "claude_code: no address");
    await renderEditor();
    const dialog = await openDialog();
    fireEvent.click(dialog.getByRole("button", { name: "Publish" }));
    expect(await dialog.findByText("claude_code: no address")).toBeInTheDocument();
    expect(dialog.getByRole("button", { name: "Publish" })).toBeEnabled();
  });
});

describe("AgentPolicyEditor leaving", () => {
  it("asks before it drops changes", async () => {
    await renderEditor();
    fireEvent.change(section("models").getByLabelText("Default model"), { target: { value: "x" } });
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(screen.getByTestId("section-models")).toBeInTheDocument();
  });

  it("does not ask without changes", async () => {
    await renderEditor();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(await screen.findByTestId("policy-assigned")).toBeInTheDocument();
  });
});
