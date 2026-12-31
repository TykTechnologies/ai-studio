import React from "react";
import { render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import { expectNoRemovedNotice, mockRemoved } from "../../utils/retentionTestHelpers";
import ChatDetails from "./ChatDetails";

jest.mock("react-chartjs-2", () => ({ Line: () => null }));
jest.mock("../../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn() } }));

const day = (ago) => new Date(Date.now() - ago * 24 * 60 * 60 * 1000).toISOString().slice(0, 10);
const chat = { id: "3", attributes: { name: "Support", llm_id: 1, llm_settings_id: 1, filters: [], groups: [] } };

const renderPage = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/admin/chats/3"]}>
        <Routes>
          <Route path="/admin/chats/:id" element={<ChatDetails />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );

// The chart is of the last 30 days.
describe("ChatDetails: chat records removed by retention", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockImplementation((url) => {
      if (url === "/chats/3") return Promise.resolve({ data: { data: chat } });
      if (url === "/chats/3/extra-context") return Promise.resolve({ data: { data: [] } });
      if (url.startsWith("/analytics/")) return Promise.resolve({ data: { labels: [], data: [] } });
      return Promise.resolve({ data: { data: { id: "1", attributes: { name: "x", model_name: "m" } } } });
    });
  });

  it("says so when the chart reaches back to them", async () => {
    mockRemoved(apiClient, { llm_chat_records: `${day(29)}T00:00:00Z`, proxy_logs: null, compliance_events: null });
    renderPage();
    expect(await screen.findByText(new RegExp(`Chat records from before ${day(29)} \\(UTC\\) were removed by retention. The chart does not show them.`))).toBeInTheDocument();
  });

  it("says nothing when it doesn't, or only proxy logs were removed", async () => {
    mockRemoved(apiClient, { llm_chat_records: `${day(30)}T00:00:00Z`, proxy_logs: `${day(1)}T00:00:00Z`, compliance_events: null });
    renderPage();
    await screen.findByText("Support");
    await expectNoRemovedNotice(apiClient);
  });
});
