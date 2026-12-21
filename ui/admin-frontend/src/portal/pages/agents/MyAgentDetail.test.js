import React from "react";
import { render, screen, fireEvent, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../../admin/utils/testTheme";
import MyAgentDetail from "./MyAgentDetail";
import { agent, usage } from "./fixtures";

jest.mock("../../../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn() },
}));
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
    { id: 5, kind: "key", value: "17", approval_status: "" },
    { id: 6, kind: "token_client", issuer_id: 3, tenant_id: "contoso", value: "client-abc", approval_status: "approved" },
  ],
});

describe("MyAgentDetail", () => {
  beforeEach(() => jest.clearAllMocks());

  it("shows owner, project, type, assurance, spend, last seen and the bound identities", async () => {
    answer({ data: projectAgent, spend_tracked: true });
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

    const key = screen.getByTestId("my-agent-binding-5");
    expect(within(key).getByText("API key")).toBeInTheDocument();
    expect(within(key).getByText("17")).toBeInTheDocument();
    const client = screen.getByTestId("my-agent-binding-6");
    expect(within(client).getByText("Token client")).toBeInTheDocument();
    expect(within(client).getByText("client-abc")).toBeInTheDocument();
    expect(within(client).getByText("contoso")).toBeInTheDocument();
    expect(within(client).getByText("approved")).toBeInTheDocument();
  });

  it("shows my own agent as mine, without spend in the Community Edition", async () => {
    answer({ data: agent(2, { name: "release-bot", bindings: undefined }), spend_tracked: false });
    renderAt();
    expect(await screen.findByText("release-bot")).toBeInTheDocument();
    expect(screen.queryByText("Read-only")).not.toBeInTheDocument();
    expect(screen.getByTestId("my-agent-owner")).toHaveTextContent("You");
    expect(screen.getByTestId("my-agent-project")).toHaveTextContent("None");
    expect(screen.getByTestId("my-agent-spend")).toHaveTextContent("— of $20.00");
    expect(screen.getByTestId("my-agent-no-bindings")).toBeInTheDocument();
  });

  it("leaves out the project of another member's agent when it is not one of mine", async () => {
    answer({ data: agent(2, { name: "colleague-bot", mine: false, can_manage: false, project_id: null }), spend_tracked: true });
    renderAt();
    expect(await screen.findByText("colleague-bot")).toBeInTheDocument();
    expect(screen.getByTestId("my-agent-owner")).toHaveTextContent("Another project member");
    expect(screen.queryByTestId("my-agent-project")).not.toBeInTheDocument();
    expect(screen.queryByText("None", { selector: "[data-testid=my-agent-project]" })).not.toBeInTheDocument();
  });

  it("says when the key is off", async () => {
    answer({ data: agent(2, { key_active: false }), spend_tracked: true });
    renderAt();
    expect(await screen.findByText(/key is switched off/)).toBeInTheDocument();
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
});
