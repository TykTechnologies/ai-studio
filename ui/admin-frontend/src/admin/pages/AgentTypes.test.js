import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../utils/testTheme";
import AgentTypes from "./AgentTypes";
import apiClient from "../utils/apiClient";

jest.mock("../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
let mockGranted = () => true;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p) }) }));

const types = [
  { id: "claude_code", name: "Claude Code", status: "builtin", min_version: "2.1.0", blocked_versions: ["2.1.3"], detection: {}, detection_fixed: true, request_count: 1234 },
  { id: "acme_bot", name: "acme-bot", status: "discovered", min_version: "", blocked_versions: null, detection: {}, request_count: 1 },
];

const renderPage = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <AgentTypes />
    </ThemeProvider>,
  );
const action = async (name, item) => {
  fireEvent.click(await screen.findByLabelText(`Actions for ${name}`));
  fireEvent.click(await screen.findByRole("menuitem", { name: item }));
};
const type = (label, value) => fireEvent.change(screen.getByLabelText(label), { target: { value } });

beforeEach(() => {
  jest.clearAllMocks();
  mockGranted = () => true;
  apiClient.get.mockResolvedValue({ data: { data: types, meta: { discovered: 1, discovered_limit: 200, discovered_full: false } } });
  [apiClient.post, apiClient.put, apiClient.delete].forEach((m) => m.mockResolvedValue({ data: {} }));
});

describe("AgentTypes", () => {
  it("lists the catalog with its version rules", async () => {
    renderPage();
    const table = await screen.findByRole("table", { name: "Agent types" });
    expect(await within(table).findByText("Claude Code")).toBeInTheDocument();
    expect(within(table).getByText("2.1.3")).toBeInTheDocument();
    expect(within(table).getByText("Discovered")).toBeInTheDocument();
    expect(screen.queryByText(/is full/)).not.toBeInTheDocument();
  });

  it("changes only the version rules of a built-in type", async () => {
    renderPage();
    await action("Claude Code", "Edit");
    expect(screen.queryByLabelText(/^Name/)).not.toBeInTheDocument();
    type("Minimum version", " 2.2.0 ");
    type("Blocked versions", "2.2.1, 2.2.2");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/agent-types/claude_code", { min_version: "2.2.0", blocked_versions: ["2.2.1", "2.2.2"] }),
    );
    await waitFor(() => expect(apiClient.get.mock.calls.filter(([path]) => !path.endsWith("/session-caps"))).toHaveLength(2));
    expect(apiClient.put).toHaveBeenCalledTimes(1);
  });

  it("sets the session spend cap of a type", async () => {
    const list = await apiClient.get();
    apiClient.get.mockImplementation(async (path) => (path === "/agent-types/claude_code/session-caps" ? { data: { data: { caps: [] } } } : list));
    renderPage();
    await action("Claude Code", "Edit");
    fireEvent.change(await screen.findByLabelText("Spend cap per coding session"), { target: { value: "4" } });
    apiClient.put.mockImplementation(async (path) => {
      if (path.endsWith("/session-caps")) throw new Error("refused");
      return { data: {} };
    });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("The session spend cap was not saved: refused")).toBeInTheDocument();
    apiClient.put.mockResolvedValue({ data: { data: { caps: [{ amount: 4 }] } } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(apiClient.put).toHaveBeenLastCalledWith("/agent-types/claude_code/session-caps", { caps: [{ amount: 4 }] });
  });

  it.each([
    ["ours", ""],
    ["", "ours"],
  ])("changes the pattern of a built-in type the gateway does not recognise itself from %j to %j", async (before, after) => {
    const grok = { id: "grok_build", name: "Ours", status: "builtin", min_version: "", blocked_versions: null, detection: { user_agent_pattern: before }, detection_fixed: false };
    apiClient.get.mockResolvedValue({ data: { data: [grok], meta: {} } });
    renderPage();
    await action("Ours", "Edit");
    expect(screen.queryByLabelText(/^Name/)).not.toBeInTheDocument();
    type("User-Agent product", after);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/agent-types/grok_build", {
        min_version: "",
        blocked_versions: [],
        detection: { user_agent_pattern: after },
      }),
    );
  });

  it("creates a custom type and shows what the API refuses", async () => {
    apiClient.post.mockRejectedValueOnce({ response: { data: { errors: [{ detail: "id must be lowercase" }] } } });
    renderPage();
    await screen.findByText("Claude Code");
    fireEvent.click(screen.getByRole("button", { name: "Add agent type" }));
    type(/^ID/, "acme_cli");
    type(/^Name/, "Acme CLI");
    type("User-Agent product", "acme-cli");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("id must be lowercase")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByLabelText(/^ID/)).not.toBeInTheDocument());
    expect(apiClient.post).toHaveBeenLastCalledWith("/agent-types", {
      id: "acme_cli",
      name: "Acme CLI",
      detection: { user_agent_pattern: "acme-cli" },
      min_version: "",
      blocked_versions: [],
    });
  });

  it("deletes a discovered type, and offers that for no built-in one", async () => {
    renderPage();
    await action("acme-bot", "Delete");
    fireEvent.click(await screen.findByRole("button", { name: "Delete agent type" }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/agent-types/acme_bot"));
    fireEvent.click(await screen.findByLabelText("Actions for Claude Code"));
    expect(await screen.findByRole("menuitem", { name: "Edit" })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Delete" })).not.toBeInTheDocument();
  });

  it("is read-only without write", async () => {
    mockGranted = (p) => p === "agent-types:read";
    renderPage();
    await screen.findByText("Claude Code");
    expect(screen.queryByRole("button", { name: "Add agent type" })).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Actions for acme-bot")).not.toBeInTheDocument();
  });

  it("has a disabled Delete for a built-in type without write", async () => {
    mockGranted = (p) => p !== "agent-types:write";
    renderPage();
    fireEvent.click(await screen.findByLabelText("Actions for Claude Code"));
    expect(await screen.findByRole("menuitem", { name: "Delete" })).toHaveAttribute("aria-disabled", "true");
  });

  it("says when the discovered list is full", async () => {
    apiClient.get.mockResolvedValue({ data: { data: types, meta: { discovered_limit: 200, discovered_full: true } } });
    renderPage();
    expect(await screen.findByText(/discovered agent types is full \(200\)/)).toBeInTheDocument();
  });
});
