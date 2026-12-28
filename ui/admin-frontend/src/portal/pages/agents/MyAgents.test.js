import React from "react";
import { render, screen, waitFor, fireEvent, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../../admin/utils/testTheme";
import MyAgents from "./MyAgents";
import { spendText, ownerText, lastSeenText } from "../../services/myAgentsService";
import { agent, page, usage } from "./fixtures";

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

const mine = agent(1, { name: "release-bot" });
const projects = agent(2, {
  name: "Apollo: triage bot",
  owner_type: "project",
  mine: false,
  project_id: 42,
  project_name: "Apollo",
  agent_status: "suspended",
  agent_type: "codex",
  can_manage: false,
  last_seen_at: null,
  usage: usage({ current_spend: 7, percentage: 35 }),
});

const routes = (agents = [mine, projects], over = {}) => {
  pubClient.get.mockImplementation((url) => {
    if (url === "/common/agent-identities") return Promise.resolve({ data: page(agents, over) });
    if (url === "/common/projects")
      return Promise.resolve({ data: { data: [{ project: { id: 42, attributes: { name: "Apollo" } } }] } });
    return Promise.reject({ response: { status: 404 } });
  });
};

const lastParams = () => {
  const calls = pubClient.get.mock.calls.filter(([url]) => url === "/common/agent-identities");
  return calls[calls.length - 1][1].params;
};

const renderPage = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <MyAgents />
      </MemoryRouter>
    </ThemeProvider>
  );

const choose = async (label, option) => {
  fireEvent.mouseDown(screen.getByLabelText(label));
  fireEvent.click(await screen.findByRole("option", { name: option }));
};

describe("MyAgents", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockEnterprise = true;
  });

  it("shows nothing about projects in the Community Edition", async () => {
    mockEnterprise = false;
    routes([]);
    renderPage();
    expect(await screen.findByTestId("my-agents-empty")).toHaveTextContent("You have no agents yet. Agents you own show here.");
    expect(screen.queryByLabelText("Project")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Owner")).not.toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(/project/i);
    expect(pubClient.get.mock.calls.some(([url]) => url === "/common/projects")).toBe(false);
    await choose("Status", "Suspended");
    await waitFor(() => expect(lastParams()).toEqual({ status: "suspended", page: 1, page_size: 25 }));
  });

  it("shows no budget in the Community Edition, which enforces none", async () => {
    mockEnterprise = false;
    routes([mine], { spend_tracked: false });
    renderPage();
    expect(await screen.findByTestId("my-agent-1")).toBeInTheDocument();
    expect(screen.getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["Agent", "Owner", "Agent type", "Status", "Last seen"]);
    expect(within(screen.getByTestId("my-agent-1")).getAllByRole("cell")).toHaveLength(5);
    expect(document.body).not.toHaveTextContent(/budget|spend this period|\$/i);
  });

  it("lists my agents and my projects' agents with owner, type, status, spend and last seen", async () => {
    routes();
    renderPage();
    const own = await screen.findByTestId("my-agent-1");
    expect(within(own).getByText("release-bot")).toBeInTheDocument();
    expect(within(own).getByText("You")).toBeInTheDocument();
    expect(within(own).getByText("claude_code")).toBeInTheDocument();
    expect(within(own).getByText("active")).toBeInTheDocument();
    expect(within(own).getByText("$3.00 of $20.00 (15%)")).toBeInTheDocument();
    expect(within(own).getByText(new Date("2026-12-20T10:00:00Z").toLocaleString())).toBeInTheDocument();
    expect(within(own).queryByText("Read-only")).not.toBeInTheDocument();

    const theirs = screen.getByTestId("my-agent-2");
    expect(within(theirs).getByText("Project Apollo")).toBeInTheDocument();
    expect(within(theirs).getByText("suspended")).toBeInTheDocument();
    expect(within(theirs).getByText("Read-only")).toBeInTheDocument();
    expect(within(theirs).getByText("$7.00 of $20.00 (35%)")).toBeInTheDocument();
    expect(within(theirs).getByText("Not in the last 90 days")).toBeInTheDocument();
    expect(lastParams()).toEqual({ page: 1, page_size: 25 });
  });

  it("registers an agent and loads the list again", async () => {
    routes();
    pubClient.post.mockResolvedValue({
      data: { data: agent(9, { name: "new-bot" }), key: { key_id: "k", secret: "s" }, awaiting_approval: true },
    });
    renderPage();
    await screen.findByTestId("my-agent-1");
    const loads = () => pubClient.get.mock.calls.filter(([url]) => url === "/common/agent-identities").length;
    const before = loads();
    fireEvent.click(screen.getByTestId("register-agent"));
    fireEvent.change(await screen.findByLabelText("Name", { exact: false }), { target: { value: "new-bot" } });
    fireEvent.click(screen.getByRole("button", { name: "Register" }));
    expect(await screen.findByTestId("register-agent-key")).toBeInTheDocument();
    await waitFor(() => expect(loads()).toBe(before + 1));
  });

  it("marks an agent awaiting admin approval in the list", async () => {
    routes([mine, agent(3, { name: "new-bot", awaiting_approval: true })]);
    renderPage();
    const row = await screen.findByTestId("my-agent-3");
    expect(within(row).getByText("Awaiting approval")).toBeInTheDocument();
    expect(within(row).queryByText("active")).not.toBeInTheDocument();
    expect(within(screen.getByTestId("my-agent-1")).getByText("active")).toBeInTheDocument();
    expect(within(screen.getByTestId("my-agent-1")).queryByText("Awaiting approval")).not.toBeInTheDocument();
  });

  it("opens an agent", async () => {
    routes();
    renderPage();
    fireEvent.click(await screen.findByText("release-bot"));
    expect(mockNavigate).toHaveBeenCalledWith("/portal/agents/1");
  });

  it("sends each filter to the server", async () => {
    routes();
    renderPage();
    await screen.findByTestId("my-agent-1");
    await choose("Owner", "My projects'");
    await waitFor(() => expect(lastParams()).toEqual({ scope: "project", page: 1, page_size: 25 }));
    await choose("Project", "Apollo");
    await waitFor(() => expect(lastParams()).toMatchObject({ project_id: "42" }));
    await choose("Status", "Suspended");
    await waitFor(() => expect(lastParams()).toMatchObject({ status: "suspended" }));
    const type = screen.getByLabelText("Agent type");
    fireEvent.change(type, { target: { value: " codex " } });
    fireEvent.keyDown(type, { key: "Enter" });
    await waitFor(() =>
      expect(lastParams()).toEqual({ scope: "project", project_id: "42", status: "suspended", agent_type: "codex", page: 1, page_size: 25 })
    );
  });

  it("filters by agents that await approval", async () => {
    routes();
    renderPage();
    await screen.findByTestId("my-agent-1");
    await choose("Status", "Awaiting approval");
    await waitFor(() => expect(lastParams()).toEqual({ status: "awaiting_approval", page: 1, page_size: 25 }));
  });

  it("says when there is no agent, and when none matches the filters", async () => {
    routes([]);
    renderPage();
    expect(await screen.findByTestId("my-agents-empty")).toHaveTextContent("You have no agents yet");
    await choose("Status", "Revoked");
    await waitFor(() => expect(screen.getByTestId("my-agents-empty")).toHaveTextContent("No agent matches these filters."));
  });

  it("pages on the server", async () => {
    routes([mine], { meta: { total: 30, page: 1, page_size: 25 } });
    renderPage();
    await screen.findByTestId("my-agent-1");
    fireEvent.click(screen.getByRole("button", { name: "Go to page 2" }));
    await waitFor(() => expect(lastParams()).toEqual({ page: 2, page_size: 25 }));
  });

  it("shows the API's error", async () => {
    pubClient.get.mockImplementation((url) =>
      url === "/common/agent-identities"
        ? Promise.reject({ response: { status: 500, data: { errors: [{ detail: "reading your agents failed" }] } } })
        : Promise.reject({ response: { status: 402 } })
    );
    renderPage();
    expect(await screen.findByText("reading your agents failed")).toBeInTheDocument();
    expect(screen.queryByTestId("my-agents-empty")).not.toBeInTheDocument();
  });

  it("drops the previous page's rows when a later load fails", async () => {
    routes([mine], { meta: { total: 30, page: 1, page_size: 25 } });
    renderPage();
    await screen.findByTestId("my-agent-1");
    pubClient.get.mockImplementation((url) =>
      url === "/common/agent-identities"
        ? Promise.reject({ response: { status: 500, data: { errors: [{ detail: "reading your agents failed" }] } } })
        : Promise.reject({ response: { status: 402 } })
    );
    fireEvent.click(screen.getByRole("button", { name: "Go to page 2" }));
    expect(await screen.findByText("reading your agents failed")).toBeInTheDocument();
    expect(screen.queryByTestId("my-agent-1")).not.toBeInTheDocument();
    expect(screen.queryByTestId("my-agents-empty")).not.toBeInTheDocument();
  });
});

describe("my agents formatting", () => {
  it("spend against the allocation", () => {
    expect(spendText(usage())).toBe("$3.00 of $20.00 (15%)");
    expect(spendText(usage({ monthly_budget: null, percentage: null }))).toBe("$3.00 (no limit)");
    expect(spendText(usage({ mixed_currency_spend: { EUR: 2, USD: 1 } }))).toMatch(/mixed currencies\) of /);
    expect(spendText(usage({ mixed_currency_spend: { EUR: 2, USD: 1 } }))).not.toMatch(/%/);
    expect(spendText(null)).toBe("—");
  });

  it("owner and last seen", () => {
    expect(ownerText(agent(1))).toBe("You");
    expect(ownerText(agent(1, { owner_type: "project", mine: false, project_id: 4, project_name: "Apollo" }))).toBe("Project Apollo");
    expect(ownerText(agent(1, { owner_type: "project", mine: false, project_id: null }))).toBe("Another project");
    expect(ownerText(agent(1, { mine: false }))).toBe("Another project member");
    expect(lastSeenText(agent(1, { last_seen_at: null }))).toBe("Not in the last 90 days");
    expect(lastSeenText(agent(1, { last_seen_at: "2026-12-20T10:00:00Z", usage: usage({ last_access_at: null }) }))).toBe(
      new Date("2026-12-20T10:00:00Z").toLocaleString()
    );
  });
});
