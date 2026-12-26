import React from "react";
import { fireEvent, render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../admin/utils/testTheme";
import AgentDashboard from "./AgentDashboard";
import AgentChat from "./AgentChat";

// TAS-141: Start opens the agent's chat and Back returns to the list; both
// live under /chat.

jest.mock("../../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), defaults: { baseURL: "" } },
}));
jest.mock("../components/chat/ChatInput", () => () => null);
jest.mock("../components/agents/AgentMessage", () => () => null);

const pubClient = require("../../admin/utils/pubClient").default;

it("Start opens /chat/agent/<id>, and Back returns to /chat/agents", async () => {
  jest.spyOn(console, "error").mockImplementation(() => {});
  pubClient.get.mockImplementation(async (url) => {
    if (url === "/common/agents") return { data: { data: [{ id: 9, name: "Helper", is_active: true }] } };
    if (url === "/common/me") return { data: { attributes: { name: "Probe" } } };
    // Not found: the chat page then shows only its Back button.
    throw { response: { status: 404, data: { errors: [{ detail: "none" }] } } };
  });
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/chat/agents"]}>
        <Routes>
          <Route path="/chat/agents" element={<AgentDashboard />} />
          <Route path="/chat/agent/:agentId" element={<AgentChat />} />
          <Route path="*" element={<div>wrong page</div>} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );
  fireEvent.click(await screen.findByRole("button", { name: "Start" }));
  expect(await screen.findByText("Managed agent not found")).toBeInTheDocument();
  expect(pubClient.get).toHaveBeenCalledWith("/common/agents/9");

  fireEvent.click(screen.getByTestId("ArrowBackIcon").closest("button"));
  expect(await screen.findByRole("button", { name: "Start" })).toBeInTheDocument();
  console.error.mockRestore();
});
