import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import theme from "../theme";
import { MemoryRouter } from "react-router-dom";
import apiClient from "../utils/apiClient";
import SignInClientsSettings, { packLabel } from "./SignInClientsSettings";

jest.mock("../utils/apiClient", () => ({ get: jest.fn(), put: jest.fn() }));

const client = (over = {}) => ({
  agent_type: "claude_code",
  slug: "claude-code",
  gateway_url: "https://studio.example/x/claude-code",
  client_id: "claude-code",
  client_name: "Claude Code",
  redirect_uris: ["http://127.0.0.1/callback"],
  scope: "llm",
  grant_types: ["refresh_token"],
  token_ttl_seconds: 3600,
  default_project_id: null,
  effective_policies: [],
  ...over,
});

const policy = (over) => ({ project_id: over.project_id, assignment: { agent_type: "claude_code", ...over } });

const respond = (clients) =>
  apiClient.get.mockImplementation((path) => {
    const data = {
      "/projects": [{ id: "3", attributes: { name: "Alpha" } }],
      "/groups": [{ id: "4", attributes: { name: "Platform" } }],
      "/sign-in-clients": clients,
    }[path];
    return Promise.resolve({ data: { data } });
  });

const renderPage = () =>
  render(
    <ThemeProvider theme={theme}>
      <MemoryRouter>
        <SignInClientsSettings />
      </MemoryRouter>
    </ThemeProvider>,
  );

describe("SignInClientsSettings", () => {
  afterEach(() => jest.resetAllMocks());

  test("lists each client with its gateway URL and policy packs", async () => {
    respond([
      client({
        default_project_id: 3,
        effective_policies: [
          policy({ id: 1, pack_id: "acme", pack_version: "2" }),
          policy({ id: 2, project_id: 3, pack_id: "alpha", pack_version: "1" }),
        ],
      }),
      client({ agent_type: "codex", slug: "codex", client_id: "codex", client_name: "Codex", gateway_url: "https://studio.example/x/codex" }),
    ]);
    renderPage();

    const cc = await screen.findByTestId("sign-in-client-claude-code");
    expect(within(cc).getByTestId("sign-in-client-gateway-url")).toHaveTextContent("https://studio.example/x/claude-code");
    expect(within(cc).getByText("acme@2")).toBeInTheDocument();
    expect(within(cc).getByText("All other projects")).toBeInTheDocument();
    expect(within(cc).getAllByText("Alpha").length).toBeGreaterThan(0);
    expect(within(screen.getByTestId("sign-in-client-codex")).getByTestId("sign-in-client-no-policy")).toBeInTheDocument();
  });

  test("says that the Grok Build client does not carry model traffic", async () => {
    respond([client(), client({ agent_type: "grok_build", slug: "grok-build", client_id: "grok-build", client_name: "Grok Build" })]);
    renderPage();

    const text = /does not send Grok Build's model traffic/;
    expect(within(await screen.findByTestId("sign-in-client-grok-build")).getByText(text)).toBeInTheDocument();
    expect(within(screen.getByTestId("sign-in-client-claude-code")).queryByText(text)).not.toBeInTheDocument();
  });

  test("says who uses the sign-in of an agent that has none of its own", async () => {
    respond([
      client(),
      client({ agent_type: "copilot", slug: "copilot", client_id: "copilot", client_name: "GitHub Copilot" }),
      client({ agent_type: "gemini_cli", slug: "gemini-cli", client_id: "gemini-cli", client_name: "Gemini CLI" }),
    ]);
    renderPage();

    const text = (name) => new RegExp(`tyk-ai command to sign a user in for ${name}`);
    expect(within(await screen.findByTestId("sign-in-client-copilot")).getByText(text("GitHub Copilot"))).toBeInTheDocument();
    expect(within(screen.getByTestId("sign-in-client-gemini-cli")).getByText(text("Gemini CLI"))).toBeInTheDocument();
    expect(within(screen.getByTestId("sign-in-client-claude-code")).queryByText(text(""))).not.toBeInTheDocument();
  });

  test("edits a client", async () => {
    respond([client()]);
    apiClient.put.mockResolvedValue({});
    renderPage();

    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    fireEvent.change(screen.getByTestId("sign-in-client-uris"), {
      target: { value: "http://127.0.0.1/callback\nhttp://localhost/callback\n" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/sign-in-clients/claude_code", {
        client_name: "Claude Code",
        redirect_uris: ["http://127.0.0.1/callback", "http://localhost/callback"],
        token_ttl_seconds: 3600,
        default_project_id: 0,
      }),
    );
  });

  test("links to the policy in force, where it is assigned", async () => {
    respond([client({ effective_policies: [policy({ id: 2, project_id: 3, pack_id: "alpha", pack_version: "1" })] })]);
    renderPage();
    expect(await screen.findByRole("link", { name: "alpha@1" })).toHaveAttribute("href", "/admin/agent-policies/alpha?tab=assignments");
    expect(screen.getByRole("link", { name: "Agent policies" })).toHaveAttribute("href", "/admin/agent-policies");
    expect(screen.queryByRole("button", { name: /Assign|Remove/ })).not.toBeInTheDocument();
  });

  test("marks an assignment without a published pack as invalid", async () => {
    respond([
      client({
        effective_policies: [
          policy({ id: 1, pack_id: "acme", pack_version: "5" }),
          policy({ id: 2, project_id: 3, pack_id: "gone", pack_version: "1", invalid: true }),
        ],
      }),
    ]);
    renderPage();
    const row = await screen.findByRole("row", { name: /gone@1/ });
    expect(within(row).getByText(/^Invalid:/)).toBeInTheDocument();
    expect(screen.getAllByText(/^Invalid:/)).toHaveLength(1);
  });

  test("shows the pack a project sets for every agent type", async () => {
    respond([
      client({
        effective_policies: [
          policy({ id: 1, pack_id: "acme", pack_version: "5" }),
          policy({ id: 2, agent_type: "", project_id: 3, pack_id: "alpha", pack_version: "1" }),
        ],
      }),
    ]);
    renderPage();
    const row = await screen.findByRole("row", { name: /alpha@1/ });
    expect(within(row).getByText("The project, for every agent type")).toBeInTheDocument();
  });

  test("shows the policies of teams", async () => {
    respond([
      client({
        effective_policies: [
          policy({ id: 1, group_id: 4, priority: 1, pack_id: "beta", pack_version: "3" }),
          policy({ id: 1, pack_id: "acme", pack_version: "5" }),
        ],
      }),
    ]);
    renderPage();
    const row = await screen.findByRole("row", { name: /beta@3/ });
    expect(await within(row).findByText("Members of Platform")).toBeInTheDocument();
    expect(within(row).getByText("The team, priority 1")).toBeInTheDocument();
    expect(screen.getByRole("row", { name: /acme@5/ })).toHaveTextContent("All other projects");
  });

  test("shows a load error", async () => {
    apiClient.get.mockRejectedValue({ response: { data: { errors: [{ detail: "Enterprise only" }] } } });
    renderPage();
    expect(await screen.findByText("Enterprise only")).toBeInTheDocument();
  });

  test("packLabel", () => {
    expect(packLabel({ pack_id: "a", pack_version: "1" })).toBe("a@1");
    expect(packLabel(null)).toBe("None");
  });
});
