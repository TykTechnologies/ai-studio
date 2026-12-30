import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import testTheme from "../utils/testTheme";
import AgentPolicyDetail from "./AgentPolicyDetail";
import PolicyStatus from "./PolicyStatus";
import apiClient from "../utils/apiClient";

jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
let mockGranted = () => true;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p), canAnywhere: (p) => mockGranted(p) }) }));
let mockEnterprise = true;
jest.mock("../context/EditionContext", () => ({ useEdition: () => ({ isEnterprise: mockEnterprise }) }));

const ref = (version) => ({ pack_id: "eng", version });
const seen = "2026-12-01T10:00:00Z";
const clients = [
  { id: "a", user_id: 1, user_name: "Ada", user_email: "ada@example.com", agent_type: "claude_code", project_id: 7, state: "behind", assigned: ref("2"), assigned_to: { agent_type: "claude_code", group_id: 4 }, served: ref("1"), served_at: seen, last_seen_at: seen },
  { id: "b", user_id: 2, user_name: "Bo", user_email: "bo@example.com", agent_type: "codex", state: "unknown", note: "Has not asked.", assigned: ref("2"), assigned_to: { agent_type: "codex" }, last_seen_at: seen },
  { id: "d", user_id: 4, user_name: "Di", user_email: "di@example.com", agent_type: "codex", state: "pending", note: "Codex does not report back.", assigned: ref("2"), served: ref("1"), served_at: seen, last_seen_at: seen },
  { id: "c", user_id: 3, user_name: "Cy", user_email: "cy@example.com", agent_type: "codex", state: "none", served_at: seen, last_seen_at: seen },
];
let answer;

const Url = () => <output data-testid="url">{useLocation().search}</output>;
const renderAt = (search = "") =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[`/admin/policy-status${search}`]}>
        <PolicyStatus />
        <Url />
      </MemoryRouter>
    </ThemeProvider>,
  );
const requests = () => apiClient.get.mock.calls.filter(([url]) => url === "/policy-clients").map(([, { params }]) => params);
const row = (name) => screen.findByRole("row", { name: new RegExp(`^${name}`) });

beforeEach(() => {
  jest.clearAllMocks();
  mockGranted = () => true;
  mockEnterprise = true;
  answer = () => Promise.resolve({ data: { data: clients }, headers: { "x-total-pages": "3" } });
  apiClient.get.mockImplementation((url) => {
    if (url === "/policy-clients") return answer();
    if (url === "/agent-types") return Promise.resolve({ data: { data: [{ id: "claude_code", name: "Claude Code" }] } });
    if (url === "/groups") return Promise.resolve({ data: { data: [{ id: "4", attributes: { name: "Platform" } }] } });
    return Promise.resolve({ data: { data: [{ id: "7", attributes: { name: "Checkout" } }] } });
  });
});

describe("PolicyStatus", () => {
  it("shows the assigned and the served version of each sign-in", async () => {
    renderAt();
    const ada = await row("Ada");
    expect(await within(ada).findByText("Claude Code")).toBeInTheDocument();
    expect(await within(ada).findByText("Checkout")).toBeInTheDocument();
    expect(within(ada).getByText("Version 2")).toBeInTheDocument();
    expect(within(ada).getByText("Version 1")).toBeInTheDocument();
    expect(within(ada).getByText("Behind")).toBeInTheDocument();
    expect(await within(ada).findByText("Through team Platform")).toBeInTheDocument();
    const bo = await row("Bo");
    expect(within(bo).getByText("Studio-wide")).toBeInTheDocument();
    expect(within(bo).getByText("Never")).toBeInTheDocument();
    expect(within(bo).getByText("Has not asked.")).toBeInTheDocument();
    expect(within(bo).queryByText(/is not known/)).not.toBeInTheDocument();
    const di = await row("Di");
    expect(within(di).getByText("Codex does not report back.")).toBeInTheDocument();
    expect(within(di).getByText(/can be expected to ask/)).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "State" })).toHaveTextContent("All");
    const cy = await row("Cy");
    expect(within(cy).getAllByText("None")).toHaveLength(2);
    expect(within(cy).queryByText("Never")).not.toBeInTheDocument();
  });

  it("shows the tool rules of each sign-in and when it last sent decisions", async () => {
    answer = () =>
      Promise.resolve({
        data: { data: [{ ...clients[0], rules_version: null, last_upload_at: null }, { ...clients[1], rules_version: "", last_upload_at: null }, { ...clients[2], rules_version: "9", last_upload_at: seen }] },
        headers: {},
      });
    renderAt();
    const ada = await row("Ada");
    expect(within(ada).getByText("Never fetched")).toBeInTheDocument();
    expect(within(ada).getByText("No decisions sent")).toBeInTheDocument();
    expect(within(await row("Bo")).getByText("No rules")).toBeInTheDocument();
    const di = await row("Di");
    expect(within(di).getByText("Version 9")).toBeInTheDocument();
    expect(within(di).getByText(`Last decisions sent ${new Date(seen).toLocaleString()}`)).toBeInTheDocument();
  });

  it("filters by the policy and the state in the URL", async () => {
    renderAt("?policy=eng&state=behind&page=2");
    await screen.findByText("Ada");
    expect(requests()).toEqual([{ page: 2, page_size: 25, state: "behind", pack_id: "eng" }]);

    fireEvent.mouseDown(screen.getByRole("combobox", { name: "State" }));
    fireEvent.click(await screen.findByRole("option", { name: "Current" }));
    await waitFor(() => expect(requests()).toHaveLength(2));
    expect(requests()[1]).toEqual({ page: 1, page_size: 25, state: "current", pack_id: "eng" });

    fireEvent.click(screen.getByTestId("CancelIcon"));
    await waitFor(() => expect(requests()).toHaveLength(3));
    expect(requests()[2]).toEqual({ page: 1, page_size: 25, state: "current" });
    expect(screen.getByTestId("url")).not.toHaveTextContent("policy");
  });

  it("ignores values in the URL that it does not know", async () => {
    renderAt("?state=toString&page=x&size=7");
    await screen.findByText("Ada");
    expect(requests()).toEqual([{ page: 1, page_size: 25 }]);
  });

  it("asks for nothing without the permission to read users", async () => {
    mockGranted = (p) => p === "policy-packs:read";
    renderAt();
    expect(await screen.findByTestId("permission-denied-panel")).toHaveTextContent("Users: read");
    expect(requests()).toEqual([]);
  });

  it("shows the upgrade panel in the Community Edition and asks for nothing", async () => {
    mockEnterprise = false;
    renderAt();
    expect(await screen.findByText("Learn More About Enterprise")).toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalled();
  });

  it("reads the projects once, whatever the filters", async () => {
    renderAt();
    expect(await screen.findByText("Checkout")).toBeInTheDocument();
    fireEvent.mouseDown(screen.getByRole("combobox", { name: "State" }));
    fireEvent.click(await screen.findByRole("option", { name: "Behind" }));
    await waitFor(() => expect(requests()).toHaveLength(2));
    expect(await screen.findByText("Checkout")).toBeInTheDocument();
    expect(apiClient.get.mock.calls.filter(([url]) => url.startsWith("/projects"))).toHaveLength(1);
  });

  it("shows an error, not an empty list, and loads again", async () => {
    const good = answer;
    answer = () => Promise.reject({ response: { status: 500, data: { errors: [{ detail: "It could not be read" }] } } });
    renderAt();
    expect(await screen.findByText("It could not be read")).toBeInTheDocument();
    expect(screen.queryByText("No sign-ins yet")).not.toBeInTheDocument();
    answer = good;
    fireEvent.click(screen.getByRole("button", { name: "Reload" }));
    expect(await screen.findByText("Ada")).toBeInTheDocument();
  });
});

describe("the link on a policy", () => {
  const renderPolicy = async () => {
    apiClient.get.mockImplementation((url) =>
      Promise.resolve({ data: { data: url === "/policy-packs/eng" ? { id: "eng", name: "Engineering", current_version: "" } : [] } }),
    );
    render(
      <ThemeProvider theme={testTheme}>
        <MemoryRouter initialEntries={["/admin/agent-policies/eng"]}>
          <Routes>
            <Route path="/admin/agent-policies/:id" element={<AgentPolicyDetail />} />
          </Routes>
        </MemoryRouter>
      </ThemeProvider>,
    );
    await screen.findByTestId("policy-assigned");
  };
  const link = () => screen.queryByRole("link", { name: "Policy status" });

  it("opens the status of its clients", async () => {
    await renderPolicy();
    expect(link()).toHaveAttribute("href", "/admin/policy-status?policy=eng");
  });

  it("is not there without the permission to read users", async () => {
    mockGranted = (p) => p === "policy-packs:read";
    await renderPolicy();
    expect(link()).not.toBeInTheDocument();
  });

  it("is not there in the Community Edition", async () => {
    mockEnterprise = false;
    await renderPolicy();
    expect(link()).not.toBeInTheDocument();
  });
});
