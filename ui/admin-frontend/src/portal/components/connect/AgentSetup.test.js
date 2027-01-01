import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../../admin/utils/testTheme";
import AgentSetup from "./AgentSetup";
import { config } from "../../../config";

jest.mock("../../../admin/utils/pubClient", () => ({ __esModule: true, default: {} }));

const claude = (over = {}) => ({
  agent_type: "claude_code",
  name: "Claude Code",
  providers: [{ id: 1, name: "Claude", base_url: "https://gw.example/llm/call/claude" }],
  provider_id: 1,
  policy: null,
  files: [{ path: "~/.claude/settings.json", content: '{"env":{}}' }],
  sign_in_command: "tyk-ai login --agent claude-code",
  setup_command: "tyk-ai setup claude-code --project ALPHA",
  notice: "This setup is not enforced. Mind claude -p.",
  warnings: [
    { code: "requires", field: "credential.mode", message: "Sign-in needs a Microgateway address." },
    { code: "unsupported", field: "headers.hints", message: "No such setting." },
  ],
  ...over,
});
const codex = (over = {}) => ({
  agent_type: "codex",
  name: "Codex",
  unavailable: "This project has no OpenAI provider.",
  providers: [],
  policy: null,
  files: [],
  notice: "Not enforced.",
  warnings: [],
  ...over,
});

const renderSetup = (load) =>
  render(
    <ThemeProvider theme={testTheme}>
      <AgentSetup load={load} keyName="your project key" />
    </ThemeProvider>
  );

describe("AgentSetup", () => {
  afterEach(() => {
    delete config.docsEnabled;
    delete config.docsURL;
  });

  it("shows the settings, the sign-in command and what is not enforced", async () => {
    renderSetup(jest.fn().mockResolvedValue([claude(), codex()]));
    expect(await screen.findByTestId("agent-setup-file")).toHaveTextContent('{"env":{}}');
    expect(screen.getByText("~/.claude/settings.json")).toBeInTheDocument();
    expect(screen.getByTestId("agent-setup-sign-in")).toHaveTextContent("tyk-ai login --agent claude-code");
    expect(screen.getByTestId("agent-setup-notice")).toHaveTextContent("claude -p");
    expect(screen.getByText("Sign-in needs a Microgateway address.")).toBeInTheDocument();
    expect(screen.getByText("About these settings (1)")).toBeInTheDocument();
    expect(screen.queryByText(/password manager/)).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Model provider")).not.toBeInTheDocument();
  });

  it("shows the setup command first, and where to get tyk-ai", async () => {
    Object.assign(config, { docsEnabled: true, docsURL: "https://docs.example/" });
    renderSetup(jest.fn().mockResolvedValue([claude()]));
    const command = await screen.findByTestId("agent-setup-command");
    expect(command).toHaveTextContent("tyk-ai setup claude-code --project ALPHA");
    expect(command.compareDocumentPosition(screen.getByTestId("agent-setup-file"))).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING
    );
    expect(screen.getByRole("link", { name: "Install tyk-ai" })).toHaveAttribute(
      "href",
      "https://docs.example/docs/tyk-ai-install"
    );
  });

  it("shows only the files if there is no command, and no link without docs", async () => {
    renderSetup(
      jest.fn().mockResolvedValue([claude({ setup_command: undefined, sign_in_command: undefined, key_env: "KEY" })])
    );
    expect(await screen.findByText("1. Add these settings")).toBeInTheDocument();
    expect(screen.getByText("2. Set your key")).toBeInTheDocument();
    expect(screen.queryByTestId("agent-setup-needs")).not.toBeInTheDocument();
    expect(screen.queryByTestId("agent-setup-command")).not.toBeInTheDocument();
  });

  it("says how to start an agent that needs a script", async () => {
    renderSetup(
      jest.fn().mockResolvedValue([
        claude({
          setup_command: undefined,
          start_command: "sh ~/.gemini/tyk-gemini.sh",
          files: [
            { path: "~/.gemini/tyk-gemini.sh", content: "exec gemini" },
            { path: "~/.gemini/settings.json", content: "{}" },
          ],
        }),
      ])
    );
    expect(await screen.findByText("3. Start Claude Code")).toBeInTheDocument();
    expect(screen.getByTestId("agent-setup-start")).toHaveTextContent("sh ~/.gemini/tyk-gemini.sh");
    expect(screen.getByText(/If the file exists, replace it\./)).toHaveTextContent("tyk-gemini.sh");
    expect(screen.getByText(/add these settings to it/)).toHaveTextContent("settings.json");
  });

  it("says that no policy is assigned", async () => {
    renderSetup(jest.fn().mockResolvedValue([claude(), codex()]));
    expect(await screen.findByTestId("agent-setup-policy")).toHaveTextContent(
      "has not assigned a policy for Claude Code here. These are the defaults."
    );
    expect(screen.getByTestId("agent-setup-needs")).toHaveTextContent("needs the command tyk-ai");
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("tab", { name: "Codex" }));
    expect(screen.queryByTestId("agent-setup-policy")).not.toBeInTheDocument();
  });

  it("says why an agent cannot be set up", async () => {
    renderSetup(jest.fn().mockResolvedValue([claude(), codex()]));
    fireEvent.click(await screen.findByRole("tab", { name: "Codex" }));
    expect(screen.getByText("This project has no OpenAI provider.")).toBeInTheDocument();
    expect(screen.queryByTestId("agent-setup-file")).not.toBeInTheDocument();
  });

  it("asks for the provider when several fit, and loads its settings", async () => {
    const providers = [
      { id: 1, name: "Claude", base_url: "a" },
      { id: 2, name: "Bedrock", base_url: "b" },
    ];
    const load = jest.fn((id) =>
      Promise.resolve([
        id ? claude({ providers, provider_id: id }) : claude({ providers, provider_id: undefined, files: [], warnings: [] }),
        codex(),
      ])
    );
    renderSetup(load);
    fireEvent.mouseDown(await screen.findByLabelText("Model provider"));
    fireEvent.click(within(screen.getByRole("listbox")).getByText("Bedrock"));
    await waitFor(() => expect(load).toHaveBeenLastCalledWith(2));
    expect(await screen.findByTestId("agent-setup-file")).toBeInTheDocument();
  });

  it("keeps the choice after an error, and other agents as they are", async () => {
    const providers = [
      { id: 1, name: "Claude", base_url: "a" },
      { id: 2, name: "Bedrock", base_url: "b" },
    ];
    const load = jest
      .fn()
      .mockResolvedValueOnce([claude({ providers, provider_id: undefined, files: [], warnings: [] }), codex()])
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValueOnce([claude({ providers, provider_id: 2 }), codex({ unavailable: "Changed." })]);
    renderSetup(load);
    // The notice is there before a provider is chosen.
    expect(await screen.findByTestId("agent-setup-notice")).toHaveTextContent("claude -p");
    const pick = async (name) => {
      fireEvent.mouseDown(await screen.findByLabelText("Model provider"));
      fireEvent.click(within(screen.getByRole("listbox")).getByText(name));
    };
    await pick("Bedrock");
    expect(await screen.findByText("Could not load the setup")).toBeInTheDocument();
    await pick("Bedrock");
    expect(await screen.findByTestId("agent-setup-file")).toBeInTheDocument();
    expect(screen.queryByText("Could not load the setup")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("tab", { name: "Codex" }));
    expect(screen.getByText("This project has no OpenAI provider.")).toBeInTheDocument();
    expect(screen.getByTestId("agent-setup-notice")).toHaveTextContent("Not enforced.");
    fireEvent.click(screen.getByRole("tab", { name: "Claude Code" }));
    expect(screen.getByTestId("agent-setup-file")).toBeInTheDocument();
    expect(load).toHaveBeenCalledTimes(3);
  });

  it("shows the policy, what is locked, and the key to set", async () => {
    renderSetup(
      jest.fn().mockResolvedValue([
        claude({
          policy: { pack_id: "eng", pack_version: "3", locked: ["credential", "models"] },
          sign_in_command: undefined,
          key_env: "ANTHROPIC_AUTH_TOKEN",
        }),
      ])
    );
    expect(await screen.findByTestId("agent-setup-policy")).toHaveTextContent(
      "policy eng, version 3. Do not change: sign-in, models."
    );
    expect(screen.getByText("ANTHROPIC_AUTH_TOKEN")).toBeInTheDocument();
    expect(screen.getByText(/set to your project key.*never in a repository/)).toBeInTheDocument();
    expect(screen.queryByTestId("agent-setup-sign-in")).not.toBeInTheDocument();
  });

  it("shows why the setup could not be loaded", async () => {
    renderSetup(jest.fn().mockRejectedValue({ response: { data: { errors: [{ detail: "Not for you" }] } } }));
    expect(await screen.findByText("Not for you")).toBeInTheDocument();
  });
});
