import React from "react";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import StepContextCost, { PAUSE_MS } from "./StepContextCost";
import SessionToolCalls from "../coding-agents/SessionToolCalls";
import { usePermissions } from "../../context/PermissionsContext";
import agentTracingService from "../../services/agentTracingService";
import { codingSessionService } from "../../services/codingSessionService";

jest.mock("../../services/agentTracingService");
jest.mock("../../services/codingSessionService", () => ({ codingSessionService: { toolCalls: jest.fn() } }));
jest.mock("../../context/PermissionsContext", () => ({ usePermissions: jest.fn() }));

const STEP = { span_id: "00000000000000aa", kind: "inferred_client_tool" };
const RESULT = {
  time: "2026-12-30T10:00:00Z", tool: "Bash", mcp_server: "", sub_agent: false, category_name: "Command output", call_id: 5, bytes: 2048,
  tokens: 1500, tokens_estimated: true, carried_calls: 3, carried_tokens: 4500, costs: [{ currency: "USD", first_cost: 0.25, carried_cost: 0.5 }],
};

const show = (ui) => render(<ThemeProvider theme={testTheme}>{ui}</ThemeProvider>);
const figure = (label) => within(screen.getByRole("row", { name: new RegExp(`^${label} `) })).getByRole("cell").textContent;

beforeEach(() => {
  jest.clearAllMocks();
  usePermissions.mockReturnValue({ can: (p) => p === "analytics:read", canAnywhere: () => true });
});

describe("StepContextCost", () => {
  it("shows the figures that the Tool calls tab has", async () => {
    codingSessionService.toolCalls.mockResolvedValue({ data: [RESULT], calls: 4, covered_calls: 4, meta: { total_count: 1 } });
    const { unmount } = show(<SessionToolCalls id="1" />);
    await screen.findByText("Bash");
    const names = screen.getAllByRole("columnheader").map((h) => h.textContent);
    const cells = within(screen.getByRole("row", { name: /Bash/ })).getAllByRole("cell").map((c) => c.textContent);
    unmount();

    agentTracingService.getSpanContextCost.mockResolvedValue({ data: [RESULT], raw_expired_on: null });
    show(<StepContextCost span={STEP} appId={7} />);
    await screen.findByRole("table", { name: "Context cost" });
    for (const label of ["Result", "Tokens", "First cost", "Sent again", "Cost of that"]) {
      expect(figure(label)).toBe(cells[names.indexOf(label)]);
    }
    expect(figure("Sent again")).toBe("3 calls");
    expect(screen.getByText(/~ marks numbers that are partly estimated/)).toBeInTheDocument();
    expect(agentTracingService.getSpanContextCost).toHaveBeenCalledWith(STEP.span_id, 7, expect.any(AbortSignal));
  });

  it("lists every place that the result was sent in", async () => {
    agentTracingService.getSpanContextCost.mockResolvedValue({ data: [RESULT, { ...RESULT, call_id: null }], raw_expired_on: null });
    show(<StepContextCost span={STEP} appId={7} />);
    expect(await screen.findAllByText(/First sent at/)).toHaveLength(2);
    expect(screen.getByText("Not known")).toBeInTheDocument();
  });

  it.each([
    ["no_tool_call_id", /no tool call ID/],
    ["no_coding_session", /No coding session was found/],
    ["ledger_off", /switched off/],
    ["not_covered", /edge gateway only/],
    ["expired", /deleted from 2026-12-20 on/],
    ["no_result", /None of the calls/],
    ["something new", /is not known/],
  ])("says why it is missing: %s", async (reason, text) => {
    agentTracingService.getSpanContextCost.mockResolvedValue({ data: [], missing_reason: reason, raw_expired_on: "2026-12-20" });
    show(<StepContextCost span={STEP} appId={7} />);
    expect(await screen.findByText(text)).toBeInTheDocument();
  });

  describe("moving through the steps", () => {
    beforeEach(() => jest.useFakeTimers());
    afterEach(() => jest.useRealTimers());
    const ui = (id) => (
      <ThemeProvider theme={testTheme}>
        <StepContextCost span={{ ...STEP, span_id: id }} appId={7} />
      </ThemeProvider>
    );
    const pass = (ms) => act(() => jest.advanceTimersByTime(ms));

    it("does not ask for a step that is only passed", () => {
      agentTracingService.getSpanContextCost.mockReturnValue(new Promise(() => {}));
      const { rerender } = render(ui("a"));
      pass(PAUSE_MS - 1);
      rerender(ui("b"));
      pass(PAUSE_MS - 1);
      expect(agentTracingService.getSpanContextCost).not.toHaveBeenCalled();
      pass(1);
      expect(agentTracingService.getSpanContextCost.mock.calls.map((c) => c[0])).toEqual(["b"]);
    });

    it("cancels the request of a step that is left, and of a drawer that closes", async () => {
      let fail;
      agentTracingService.getSpanContextCost.mockReturnValueOnce(new Promise((_, reject) => (fail = reject)));
      agentTracingService.getSpanContextCost.mockReturnValue(new Promise(() => {}));
      const { rerender, unmount } = render(ui("a"));
      pass(PAUSE_MS);
      const signals = () => agentTracingService.getSpanContextCost.mock.calls.map((c) => c[2].aborted);
      expect(signals()).toEqual([false]);
      rerender(ui("b"));
      expect(signals()).toEqual([true]);
      await act(async () => fail(new Error("canceled")));
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
      pass(PAUSE_MS);
      expect(signals()).toEqual([true, false]);
      unmount();
      expect(signals()).toEqual([true, true]);
    });
  });

  it("says that the server is busy and does not try again by itself", async () => {
    agentTracingService.getSpanContextCost.mockRejectedValue({ response: { status: 503, data: { errors: [{ detail: "Try again in a few seconds." }] } } });
    show(<StepContextCost span={STEP} appId={7} />);
    expect(await screen.findByText("Try again in a few seconds.")).toBeInTheDocument();
    await act(() => new Promise((done) => setTimeout(done, 3 * PAUSE_MS)));
    expect(agentTracingService.getSpanContextCost).toHaveBeenCalledTimes(1);
  });

  it("can try again", async () => {
    agentTracingService.getSpanContextCost.mockRejectedValueOnce({ response: { status: 503 } });
    agentTracingService.getSpanContextCost.mockResolvedValue({ data: [RESULT], raw_expired_on: null });
    show(<StepContextCost span={STEP} appId={7} />);
    await userEvent.click(await screen.findByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("table", { name: "Context cost" })).toBeInTheDocument();
  });

  it("asks for nothing without the permission, or for a model call", async () => {
    show(<StepContextCost span={{ ...STEP, kind: "llm_inference" }} appId={7} />);
    usePermissions.mockReturnValue({ can: () => false, canAnywhere: () => false });
    show(<StepContextCost span={STEP} appId={7} />);
    await act(() => new Promise((done) => setTimeout(done, 2 * PAUSE_MS)));
    expect(screen.queryByText("Context cost")).not.toBeInTheDocument();
    expect(agentTracingService.getSpanContextCost).not.toHaveBeenCalled();
  });
});
