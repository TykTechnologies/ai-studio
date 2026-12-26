import React from "react";
import { act, render, screen, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import { SessionDetailProvider } from "./SessionDetailContext";
import SpanDrawer from "./SpanDrawer";
import agentTracingService from "../../services/agentTracingService";
import { detail, ids, spans } from "./testFixture";

jest.mock("../../services/agentTracingService");

const renderDrawer = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <SessionDetailProvider detail={detail()} spans={spans} resources={[]} initialState={{ drawerSpanId: ids.llm1 }}>
        <SpanDrawer />
      </SessionDetailProvider>
    </ThemeProvider>,
  );

const rowValue = async (label) => {
  const cell = await screen.findByText(label);
  return within(cell.closest("tr")).getAllByRole("cell")[1];
};

// The Overview shows who the call was for and which agent made it, from the
// span read (GET /agent-tracing/spans/{id}), which carries on_behalf_of as
// the viewer may see it: the pseudonym without content access (znqr.109).
describe("SpanDrawer identity rows", () => {
  it("shows the span read's on_behalf_of and acting_agent", async () => {
    agentTracingService.getSpan.mockResolvedValue({
      span: { ...spans[0], on_behalf_of: "pseudo-7f3a", acting_agent: "agent-bot-7" },
      events: [],
      resources: [],
    });
    renderDrawer();
    expect(await rowValue("On behalf of")).toHaveTextContent("pseudo-7f3a");
    expect(await rowValue("Acting agent")).toHaveTextContent("agent-bot-7");
    expect(agentTracingService.getSpan).toHaveBeenCalledWith(ids.llm1, detail().session.app_id);
  });

  it.each([
    ["verified", ""],
    ["declared", "(declared, not verified)"],
    ["asserted", "(asserted by the agent)"],
    ["none", "(not verified)"],
    ["something new", "(not verified)"],
    [undefined, ""],
  ])("marks a subject whose verification is %s", async (verification, mark) => {
    const attributes = verification ? { "tyk.identity.subject.verification": verification } : {};
    agentTracingService.getSpan.mockResolvedValue({
      span: { ...spans[0], on_behalf_of: "alice", attributes },
      events: [],
      resources: [],
    });
    renderDrawer();
    const cell = await rowValue("On behalf of");
    expect(cell.textContent.trim()).toBe(`alice ${mark}`.trim());
  });

  it("leaves the rows out for a span without an identity", async () => {
    const read = Promise.resolve({ span: spans[0], events: [], resources: [] });
    agentTracingService.getSpan.mockReturnValue(read);
    renderDrawer();
    // Assert on the span read, not on the skeleton shown before it resolves.
    await act(async () => {
      await read;
    });
    expect(agentTracingService.getSpan).toHaveBeenCalledWith(ids.llm1, detail().session.app_id);
    expect(await screen.findByText("Kind")).toBeInTheDocument();
    expect(screen.queryByText("On behalf of")).not.toBeInTheDocument();
    expect(screen.queryByText("Acting agent")).not.toBeInTheDocument();
  });
});
