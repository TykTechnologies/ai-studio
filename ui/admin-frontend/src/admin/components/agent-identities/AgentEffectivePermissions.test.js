import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import AgentEffectivePermissions from "./AgentEffectivePermissions";

// Effective permissions (TAS-84 znqr.25): pick a user, see what the agent
// may reach for them.

jest.mock("../../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
const apiClient = require("../../utils/apiClient").default;

const preview = (data) => Promise.resolve({ data: { data: data } });

beforeEach(() => {
  jest.clearAllMocks();
  apiClient.get.mockImplementation((url, opts) => {
    if (url === "/users") {
      return Promise.resolve({
        data: {
          data: [
            { id: 5, attributes: { name: "Alice" } },
            { id: 6, attributes: { email: "bob@example.com" } },
            { id: 7, attributes: { name: "Root" } },
          ],
        },
      });
    }
    if (url === "/apps/9/effective-permissions" && opts?.params?.user_id === "5") {
      return preview({
        unrestricted: false,
        linked: true,
        permissions: [
          { kind: "llm", id: 1, name: "Fast", entitled: true, effective: true },
          { kind: "llm", id: 2, name: "Big", entitled: false, effective: false, reason: "user_not_entitled" },
          { kind: "mcp_server", id: 3, name: "Jira", entitled: true, effective: true },
        ],
      });
    }
    if (url === "/apps/9/effective-permissions" && opts?.params?.user_id === "6") {
      return preview({
        unrestricted: true,
        linked: false,
        permissions: [{ kind: "llm", id: 1, name: "Fast", entitled: true, effective: false, reason: "subject_not_provisioned" }],
      });
    }
    if (url === "/apps/9/effective-permissions" && opts?.params?.user_id === "7") {
      return preview({
        unrestricted: true,
        admin: true,
        linked: true,
        permissions: [{ kind: "llm", id: 1, name: "Fast", entitled: true, effective: true }],
      });
    }
    return Promise.reject(new Error(url));
  });
});

const panel = (app) => (
  <ThemeProvider theme={testTheme}>
    <AgentEffectivePermissions app={app} />
  </ThemeProvider>
);
const renderPanel = () => render(panel({ id: "9" }));

const pick = async (name) => {
  const input = within(screen.getByTestId("effective-permissions-user")).getByRole("combobox");
  fireEvent.mouseDown(input);
  fireEvent.click(await screen.findByText(name));
};

describe("AgentEffectivePermissions", () => {
  it("shows nothing until a user is picked", async () => {
    renderPanel();
    await waitFor(() => expect(apiClient.get).toHaveBeenCalledWith("/users", expect.anything()));
    expect(screen.queryByTestId("effective-permissions-table")).not.toBeInTheDocument();
  });

  it("lists what the agent may reach for the user, and what is refused", async () => {
    renderPanel();
    await pick("Alice");
    const table = await screen.findByTestId("effective-permissions-table");
    expect(apiClient.get).toHaveBeenCalledWith("/apps/9/effective-permissions", { params: { user_id: "5" } });
    expect(within(screen.getByTestId("effective-llm-1")).getByText("Allowed")).toBeInTheDocument();
    expect(within(screen.getByTestId("effective-llm-2")).getByText("Refused: the user is not entitled")).toBeInTheDocument();
    expect(within(table).getByText("MCP server")).toBeInTheDocument();
    expect(screen.getByText(/MCP servers are shown for information/)).toBeInTheDocument();
    expect(screen.queryByTestId("effective-permissions-unlinked")).not.toBeInTheDocument();
  });

  it("says when there is no group filtering and when the user has no token identity", async () => {
    renderPanel();
    await pick("bob@example.com");
    expect(await screen.findByText(/Group-based access is not enabled/)).toBeInTheDocument();
    expect(screen.getByTestId("effective-permissions-unlinked")).toBeInTheDocument();
    const row = within(screen.getByTestId("effective-llm-1"));
    expect(row.getByText("Refused: the user has no linked token identity")).toBeInTheDocument();
    expect(row.queryByText("Allowed")).not.toBeInTheDocument();
    expect(screen.queryByTestId("effective-permissions-off")).not.toBeInTheDocument();
  });

  it("says when the App is granted nothing", async () => {
    const gets = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, opts) =>
      url === "/users" ? gets(url, opts) : preview({ unrestricted: true, linked: true, permissions: [] })
    );
    renderPanel();
    await pick("Alice");
    expect(await screen.findByText("This agent's App is granted nothing.")).toBeInTheDocument();
  });

  it.each([
    ["suspended", "This agent is suspended."],
    ["revoked", "This agent is revoked."],
    ["app_off", "This agent's App is switched off."],
    ["key_off", "This agent's key is switched off."],
    ["owner_disabled", "This agent's owner is disabled."],
  ])("reads again when the App changes and shows everything refused: %s", async (off, text) => {
    const { rerender } = renderPanel();
    await pick("Alice");
    expect(within(await screen.findByTestId("effective-llm-1")).getByText("Allowed")).toBeInTheDocument();
    const gets = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, opts) =>
      url === "/users"
        ? gets(url, opts)
        : preview({
            unrestricted: false,
            linked: true,
            agent_off: off,
            permissions: [{ kind: "llm", id: 1, name: "Fast", entitled: true, effective: false, reason: "agent_suspended" }],
          })
    );
    rerender(panel({ id: "9" }));
    expect(await screen.findByText(`${text} Microgateways refuse all its calls (agent_suspended).`)).toBeInTheDocument();
    expect(within(screen.getByTestId("effective-llm-1")).getByText("Refused: the agent is switched off")).toBeInTheDocument();
    expect(screen.queryByText("Allowed")).not.toBeInTheDocument();
  });

  it("says an admin is unrestricted", async () => {
    renderPanel();
    await pick("Root");
    expect(await screen.findByTestId("effective-permissions-unrestricted")).toHaveTextContent(/^Unrestricted \(admin\)/);
    expect(screen.queryByText(/Group-based access is not enabled/)).not.toBeInTheDocument();
    expect(within(screen.getByTestId("effective-llm-1")).getByText("Allowed")).toBeInTheDocument();
  });

  it("does not keep the last user's permissions when the next read fails", async () => {
    renderPanel();
    await pick("Alice");
    await screen.findByTestId("effective-permissions-table");
    const answer = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, opts) =>
      opts?.params?.user_id === "6" ? Promise.reject({ response: { status: 500, data: { errors: [{ detail: "database is down" }] } } }) : answer(url, opts),
    );
    await pick("bob@example.com");
    expect(await screen.findByText("database is down")).toBeInTheDocument();
    expect(screen.queryByTestId("effective-permissions-table")).not.toBeInTheDocument();
    await pick("Root");
    expect(await screen.findByTestId("effective-permissions-table")).toBeInTheDocument();
    expect(screen.queryByText("database is down")).not.toBeInTheDocument();
  });

  it("shows the API's error", async () => {
    apiClient.get.mockImplementation((url) =>
      url === "/users"
        ? Promise.resolve({ data: { data: [{ id: 5, attributes: { name: "Alice" } }] } })
        : Promise.reject({ response: { data: { errors: [{ detail: "reading a user's entitlements needs users:read" }] } } })
    );
    renderPanel();
    await pick("Alice");
    expect(await screen.findByText("reading a user's entitlements needs users:read")).toBeInTheDocument();
  });
});
