import React from "react";
import { render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../admin/utils/testTheme";
import AgentChat from "./AgentChat";

// A managed agent that is missing or not shared with the user (404).

jest.mock("../../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), defaults: { baseURL: "" } },
}));
jest.mock("../components/chat/ChatInput", () => () => null);
jest.mock("../components/agents/AgentMessage", () => () => null);

const pubClient = require("../../admin/utils/pubClient").default;

const renderChat = (status, detail) => {
  pubClient.get.mockRejectedValue({ response: { status, data: { errors: [{ detail }] } } });
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/chat/agent/9"]}>
        <Routes>
          <Route path="/chat/agent/:agentId" element={<AgentChat />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );
};

describe("AgentChat", () => {
  beforeEach(() => {
    jest.spyOn(console, "error").mockImplementation(() => {});
  });
  afterEach(() => {
    console.error.mockRestore();
  });

  it("names a missing agent a managed agent", async () => {
    renderChat(404, "No agent found with the provided ID");
    expect(await screen.findByText("Managed agent not found")).toBeInTheDocument();
  });

  it("shows the server's text for any other error", async () => {
    renderChat(500, "database is away");
    expect(await screen.findByText("database is away")).toBeInTheDocument();
  });
});
