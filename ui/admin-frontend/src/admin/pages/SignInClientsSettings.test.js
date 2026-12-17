import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import theme from "../theme";
import apiClient from "../utils/apiClient";
import SignInClientsSettings, { packLabel } from "./SignInClientsSettings";

jest.mock("../utils/apiClient", () => ({ get: jest.fn(), put: jest.fn(), delete: jest.fn() }));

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
  policies: [],
  ...over,
});

const respond = (clients) =>
  apiClient.get.mockImplementation((path) =>
    path === "/projects"
      ? Promise.resolve({ data: { data: [{ id: "3", attributes: { name: "Alpha" } }] } })
      : Promise.resolve({ data: { data: clients } }),
  );

const renderPage = () =>
  render(
    <ThemeProvider theme={theme}>
      <SignInClientsSettings />
    </ThemeProvider>,
  );

describe("SignInClientsSettings", () => {
  afterEach(() => jest.resetAllMocks());

  test("lists each client with its gateway URL and policy packs", async () => {
    respond([
      client({
        default_project_id: 3,
        policies: [
          { id: 1, agent_type: "claude_code", pack_id: "acme", pack_version: "2" },
          { id: 2, agent_type: "claude_code", project_id: 3, pack_id: "alpha", pack_version: "1" },
        ],
      }),
      client({ agent_type: "codex", slug: "codex", client_id: "codex", client_name: "Codex", gateway_url: "https://studio.example/x/codex" }),
    ]);
    renderPage();

    const cc = await screen.findByTestId("sign-in-client-claude-code");
    expect(within(cc).getByTestId("sign-in-client-gateway-url")).toHaveTextContent("https://studio.example/x/claude-code");
    expect(within(cc).getByText("acme@2")).toBeInTheDocument();
    expect(within(cc).getByText("All projects")).toBeInTheDocument();
    expect(within(cc).getAllByText("Alpha").length).toBeGreaterThan(0);
    expect(within(screen.getByTestId("sign-in-client-codex")).getByTestId("sign-in-client-no-policy")).toBeInTheDocument();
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

  test("assigns and removes a policy pack", async () => {
    respond([client({ policies: [{ id: 2, agent_type: "claude_code", project_id: 3, pack_id: "alpha", pack_version: "1" }] })]);
    apiClient.put.mockResolvedValue({});
    apiClient.delete.mockResolvedValue({});
    renderPage();

    fireEvent.click(await screen.findByRole("button", { name: "Assign policy pack" }));
    fireEvent.change(screen.getByLabelText("Pack ID"), { target: { value: "acme" } });
    fireEvent.change(screen.getByLabelText("Pack version"), { target: { value: "5" } });
    fireEvent.click(screen.getByRole("button", { name: "Assign" }));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/sign-in-clients/claude_code/policies", { pack_id: "acme", pack_version: "5" }),
    );

    fireEvent.click(await screen.findByRole("button", { name: "Remove" }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/sign-in-clients/claude_code/policies?project_id=3"));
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
