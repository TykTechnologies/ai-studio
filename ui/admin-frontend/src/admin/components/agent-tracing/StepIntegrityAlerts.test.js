import React from "react";
import { act, render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import agentTracingService from "../../services/agentTracingService";
import StepIntegrityAlerts from "./StepIntegrityAlerts";

jest.mock("../../services/agentTracingService");
let mockGranted = () => true;
jest.mock("../../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p) }) }));

const alert = { id: 7, kind: "tool_definition", display_server: "docs", display_name: "search", status: "open", flags: ["tag_characters"], previous_version_id: 2 };
const show = async (span = { span_id: "aa", kind: "llm_inference" }) => {
  const view = (s) => (
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <StepIntegrityAlerts span={s} appId={3} />
      </MemoryRouter>
    </ThemeProvider>
  );
  let shown;
  await act(async () => {
    shown = render(view(span));
  });
  return { ...shown, next: (s) => act(async () => shown.rerender(view(s))) };
};
const answer = (data, total_count = data.length) => agentTracingService.spanIntegrityAlerts.mockResolvedValue({ data, total_count });

beforeEach(() => {
  mockGranted = () => true;
  agentTracingService.spanIntegrityAlerts.mockReset();
});

it("links to the alerts that have the call recorded, and says nothing of other calls", async () => {
  answer([alert, { ...alert, id: 8, kind: "instruction_file", display_server: "", display_name: "CLAUDE.md", status: "approved", flags: [], previous_version_id: null }], 120);
  await show();
  expect(agentTracingService.spanIntegrityAlerts).toHaveBeenCalledWith("aa", 3);
  expect(screen.getByText("Tool or instruction file with an alert")).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "search" })).toHaveAttribute("href", "/admin/integrity-alerts/7");
  expect(screen.getByText("server docs · Changed since it was approved · Letters that are never shown")).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "CLAUDE.md" })).toHaveAttribute("href", "/admin/integrity-alerts/8");
  expect(screen.getByText("Approved")).toBeInTheDocument();
  expect(screen.getByText(/Only the latest 2 of 120 are listed\. .*Other calls can have had the same version/)).toBeInTheDocument();
});

it("shows nothing for a call without an alert, and not those of the step before", async () => {
  answer([alert]);
  const { container, next } = await show();
  expect(container).not.toBeEmptyDOMElement();
  answer([]);
  await next({ span_id: "bb", kind: "llm_inference" });
  expect(container).toBeEmptyDOMElement();
});

it("asks nothing for other steps or without the permission", async () => {
  expect((await show({ span_id: "aa", kind: "tool_call" })).container).toBeEmptyDOMElement();
  mockGranted = (p) => p !== "agent-integrity:read";
  expect((await show()).container).toBeEmptyDOMElement();
  expect(agentTracingService.spanIntegrityAlerts).not.toHaveBeenCalled();
});

it("says when the alerts could not be looked up", async () => {
  agentTracingService.spanIntegrityAlerts.mockRejectedValue(new Error("x"));
  await show();
  expect(screen.getByText(/Could not look up alerts/)).toBeInTheDocument();
});
