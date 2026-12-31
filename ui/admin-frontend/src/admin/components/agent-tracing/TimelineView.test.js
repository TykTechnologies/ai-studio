import React from "react";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import { SessionDetailProvider, useSessionDetail } from "./SessionDetailContext";
import TimelineView from "./TimelineView";
import { buildLanes, buildTimelineRows, currentTurn, findGaps, openingView, packRows, panView, timelineRowOf, turnRules, turnWindows, viewForTurn, viewShowing, visibleTimelineRows, zoomView } from "./timelineModel";

const T0 = Date.parse("2026-10-20T10:00:00Z");
const at = (s) => new Date(T0 + s * 1000).toISOString();
const A = "0123456789abcdef0123456789abcdef";
const B = "fedcba9876543210fedcba9876543210";

// Root agent "planner" with a declared sub-agent "researcher" and an
// inferred sub-agent; the client ran a tool between the two root steps.
const llm1 = { span_id: "0000000000000001", trace_id: A, agent_id: "root", kind: "llm_inference", name: "plan", status: "ok", start_time: at(0), end_time: at(1) };
const tool = { span_id: "0000000000000002", trace_id: A, agent_id: "root", kind: "inferred_client_tool", name: "read_file", status: "ok", inferred: true, start_time: at(1), end_time: at(5) };
const llm2 = {
  span_id: "0000000000000003", trace_id: B, agent_id: "root", kind: "llm_inference", name: "answer", status: "error", start_time: at(5), end_time: at(6),
  links: [{ type: "caused_by", trace_id: A, span_id: llm1.span_id, confidence: "exact", rule: "tool_call_id" }],
};
const deny = { span_id: "0000000000000004", trace_id: B, agent_id: "root", parent_span_id: llm2.span_id, kind: "gateway_event", name: "guardrail", status: "ok", start_time: at(5.5), end_time: at(5.5), gateway_event: { type: "guardrail", outcome: "denied" } };
const sub1 = { span_id: "0000000000000005", trace_id: A, agent_id: "research", kind: "llm_inference", name: "search plan", status: "ok", start_time: at(0.5), end_time: at(2) };
const sub2 = { span_id: "0000000000000006", trace_id: A, agent_id: "research", kind: "tool_call", name: "search", status: "ok", start_time: at(1), end_time: at(1.5) };
const guess = { span_id: "0000000000000007", trace_id: A, agent_id: "guess", kind: "llm_inference", name: "helper", status: "ok", start_time: at(2), end_time: at(3) };
const spans = [llm1, tool, llm2, deny, sub1, sub2, guess];
const agents = [
  { id: "root", name: "planner", declared: true, first_seen: at(0) },
  { id: "research", name: "researcher", declared: true, parent_agent_id: "root", first_seen: at(0.5) },
  { id: "guess", name: "Agent 3", declared: false, parent_agent_id: "research", first_seen: at(2) },
];
const detail = {
  session: { id: "0192a4c8-7f00-7000-8000-000000000001", app_id: 7, started_at: at(0), last_activity_at: at(6) },
  agents,
  traces: [{ trace_id: A, turn_index: 0 }, { trace_id: B, turn_index: 1 }],
  viewer: {},
};

let ctx;
const Probe = () => {
  ctx = useSessionDetail();
  return null;
};
const renderTimeline = (list = spans, d = detail) =>
  render(
    <ThemeProvider theme={testTheme}>
      <SessionDetailProvider detail={d} spans={list} resources={[]}>
        <TimelineView height={600} />
        <Probe />
      </SessionDetailProvider>
    </ThemeProvider>,
  );

const bar = (id) => screen.getAllByTestId("timeline-bar").find((b) => b.getAttribute("data-span-id") === id);
const viewOf = () => {
  const v = screen.getByTestId("timeline-view");
  return { from: Number(v.getAttribute("data-view-from")), to: Number(v.getAttribute("data-view-to")) };
};

describe("bringing the selected step into view", () => {
  // 60 one-second turns, 10 s apart: the timeline opens zoomed to the first.
  const many = Array.from({ length: 60 }, (_, i) => ({
    ...llm1,
    span_id: (i + 1).toString(16).padStart(16, "0"),
    trace_id: i.toString(16).padStart(32, "0"),
    start_time: at(i * 10),
    end_time: at(i * 10 + 1),
  }));
  const d = { ...detail, session: { ...detail.session, last_activity_at: at(591) } };

  it("pans to a step outside the view, and leaves the view alone afterwards", () => {
    renderTimeline(many, d);
    expect(screen.getAllByTestId("timeline-bar")).toHaveLength(1);
    act(() => ctx.dispatch({ type: "select", id: many[40].span_id }));
    expect(bar(many[40].span_id)).toHaveAttribute("aria-pressed", "true");
    fireEvent.click(screen.getByRole("button", { name: "Next turn" }));
    expect(bar(many[41].span_id)).toBeInTheDocument();
    expect(bar(many[40].span_id)).toBeUndefined();
  });

  const page = (list) => (
    <ThemeProvider theme={testTheme}>
      <SessionDetailProvider detail={d} spans={list} resources={[]}>
        <TimelineView height={600} />
        <Probe />
      </SessionDetailProvider>
    </ThemeProvider>
  );

  it("leaves the reader where they went while more spans load", () => {
    const { rerender } = render(page(many.slice(0, 50)));
    act(() => ctx.dispatch({ type: "select", id: many[40].span_id }));
    const onStep = viewOf();
    // More spans alone do not move the view off the step.
    rerender(page(many.slice(0, 55)));
    expect(viewOf()).toEqual(onStep);
    fireEvent.click(screen.getByRole("button", { name: "Next turn" }));
    const moved = viewOf();
    expect(moved).not.toEqual(onStep);
    rerender(page(many));
    expect(viewOf()).toEqual(moved);
  });

  it("opens a new time range as usual instead of returning to the step", () => {
    renderTimeline(many, d);
    act(() => ctx.dispatch({ type: "select", id: many[40].span_id }));
    const range = { from: T0 + 300_000, to: T0 + 591_000 };
    act(() => ctx.dispatch({ type: "range", range }));
    expect(viewOf()).toEqual(openingView(many.slice(30), range, turnWindows(many.slice(30))));
    expect(bar(many[40].span_id)).toBeUndefined();
  });

  it("follows a step whose span loads after it was selected", () => {
    const { rerender } = render(page(many.slice(0, 30)));
    act(() => ctx.dispatch({ type: "select", id: many[40].span_id }));
    expect(bar(many[40].span_id)).toBeUndefined();
    rerender(page(many));
    expect(bar(many[40].span_id)).toHaveAttribute("aria-pressed", "true");
  });

  it("scrolls the rows to a step below the fold", () => {
    const one = many.map((s) => ({ ...s, trace_id: A }));
    renderTimeline(one, d);
    expect(bar(one[59].span_id)).toBeUndefined();
    act(() => ctx.dispatch({ type: "select", id: one[59].span_id }));
    expect(bar(one[59].span_id)).toHaveAttribute("aria-pressed", "true");
  });

  it("keeps a view that shows the step, and opens its turn from an overview", () => {
    const windows = turnWindows(many);
    const bounds = { from: T0, to: T0 + 591_000 };
    const view = { from: T0 + 95_000, to: T0 + 115_000 };
    expect(viewShowing(view, many[10], windows, bounds)).toBe(view);
    expect(viewShowing(bounds, many[10], windows, bounds)).toEqual(viewForTurn(windows[10], bounds));
  });

  it("finds the row of a bar and of a tick on it", () => {
    const rows = buildTimelineRows(spans, agents);
    const row = rows.findIndex((r) => r.type === "row" && r.spans[0].span_id === llm2.span_id);
    expect(timelineRowOf(rows, llm2.span_id)).toBe(row);
    expect(timelineRowOf(rows, deny.span_id)).toBe(row);
    expect(timelineRowOf(rows, "ffffffffffffffff")).toBe(-1);
  });
});

describe("timeline model", () => {
  it("assigns lanes: root first, sub-agents indented under their parent, inferred labelled", () => {
    const lanes = buildLanes(spans, agents);
    expect(lanes.map((l) => [l.name, l.depth, l.inferred, l.spans.length])).toEqual([
      ["planner", 0, false, 4],
      ["researcher", 1, false, 2],
      ["Agent 3", 2, true, 1],
    ]);
  });

  it("stacks overlapping spans and turns gateway events into ticks", () => {
    const { rows, ticks } = packRows([sub1, sub2, llm1, deny, llm2]);
    // sub2 starts as llm1 ends, so it shares llm1's row; sub1 overlaps both.
    expect(rows.map((r) => r.map((s) => s.span_id))).toEqual([[llm1.span_id, sub2.span_id, llm2.span_id], [sub1.span_id]]);
    expect(ticks.get(llm2.span_id).map((t) => t.span_id)).toEqual([deny.span_id]);
  });

  it("finds client-time gaps between causally linked spans and the turn rules", () => {
    expect(findGaps(spans)).toEqual([{ key: `${llm1.span_id}-${llm2.span_id}`, from: T0 + 1000, to: T0 + 5000, label: "client time 4.0 s" }]);
    expect(turnRules(spans, detail.traces)).toEqual([{ traceId: B, at: T0 + 5000, turn: 1 }]);
  });

  it("pans within the session without changing the zoom", () => {
    const bounds = { from: 0, to: 1000 };
    expect(panView({ from: 100, to: 300 }, 50, bounds)).toEqual({ from: 150, to: 350 });
    expect(panView({ from: 100, to: 300 }, -500, bounds)).toEqual({ from: 0, to: 200 });
    expect(panView({ from: 100, to: 300 }, 5000, bounds)).toEqual({ from: 800, to: 1000 });
  });

  it("finds turn windows, the current turn, and opens a large session on its first turn", () => {
    const windows = turnWindows(spans);
    expect(windows.map((w) => [w.traceId, w.from - T0, w.to - T0])).toEqual([[A, 0, 5000], [B, 5000, 6000]]);
    expect(currentTurn(windows, { from: T0 + 5200, to: T0 + 5800 })).toBe(1);
    const bounds = { from: T0, to: T0 + 6000 };
    expect(openingView(spans, bounds, windows)).toEqual(bounds);
    const big = Array.from({ length: 300 }, (_, i) => ({ span_id: String(i), trace_id: `t${i}`, kind: "llm_inference", start_time: at(i * 10), end_time: at(i * 10 + 1) }));
    const opened = openingView(big, { from: T0, to: T0 + 3001000 }, turnWindows(big));
    expect(opened.from).toBe(T0);
    expect(opened.to).toBeLessThan(T0 + 2000);
  });

  it("keeps only rows with a span in view, and their lane headers", () => {
    const rows = buildTimelineRows(spans, agents);
    const shown = visibleTimelineRows(rows, { from: T0 + 5200, to: T0 + 5800 });
    expect(shown.map((r) => (r.type === "lane" ? `lane:${r.lane.name}` : r.spans[0].name))).toEqual(["lane:planner", "answer"]);
  });

  it("zooms around an anchor within the session", () => {
    const bounds = { from: 0, to: 1000 };
    expect(zoomView(bounds, 0.5, 500, bounds)).toEqual({ from: 250, to: 750 });
    expect(zoomView({ from: 0, to: 100 }, 0.5, 0, bounds)).toEqual({ from: 0, to: 50 });
    expect(zoomView({ from: 400, to: 600 }, 20, 500, bounds)).toEqual(bounds);
  });
});

describe("TimelineView", () => {
  it.each([
    ["no agent", []],
    ["two root agents", [...agents, { id: "root2", name: "other", declared: true, first_seen: at(1) }]],
  ])("does not mark the Session lane, which no client named: %s", (_, list) => {
    renderTimeline(spans, { ...detail, agents: list });
    expect(screen.getAllByTestId("timeline-lane")[0].textContent).toBe("Session");
  });

  // A trace is App and session ID: another caller of the App can add calls to it.
  it.each([
    ["only its own calls", {}, "claude_code(verified)"],
    ["a call without an agent", { agent_id: undefined }, "claude_code(declared, not verified)"],
    ["a call of an unknown agent", { agent_id: "gone" }, "claude_code(declared, not verified)"],
    ["a verified call without an agent", { agent_id: undefined, verified: true }, "claude_code(verified)"],
  ])("marks the first lane by every call in it: %s", (_, { verified, ...over }, want) => {
    const attributes = { "tyk.identity.agent_type.id": "claude_code", "tyk.identity.agent_type.source": "token" };
    const own = { ...llm1, attributes };
    const other = { ...llm2, ...over, attributes: verified || !("agent_id" in over) ? attributes : {} };
    renderTimeline([own, other], { ...detail, agents: [{ ...agents[0], name: "claude_code" }] });
    expect(screen.getAllByTestId("timeline-lane")[0].textContent).toBe(want);
  });

  it("renders lanes, bars by kind, inferred hatching, error colour, gateway ticks, the gap label and turn rules", () => {
    renderTimeline();
    expect(screen.getAllByTestId("timeline-lane").map((l) => l.textContent)).toEqual([
      "planner(declared, not verified)",
      "↳ researcher(declared, not verified)",
      "↳ Agent 3 (inferred)",
    ]);
    expect(bar(tool.span_id)).toHaveStyle({ backgroundImage: expect.stringContaining("repeating-linear-gradient") });
    expect(bar(llm2.span_id)).toHaveStyle({ backgroundColor: testTheme.palette.error.main });
    expect(within(bar(llm2.span_id)).getByTestId("gateway-tick")).toBeInTheDocument();
    expect(screen.getByTestId("gap")).toHaveTextContent("client time 4.0 s");
    expect(screen.getAllByTestId("turn-rule")).toHaveLength(1);
  });

  it("sets the shared time range from a drag", () => {
    renderTimeline();
    const grid = screen.getByRole("group", { name: "Timeline" });
    grid.getBoundingClientRect = () => ({ left: 0, top: 0, width: 960, height: 600, right: 960, bottom: 600 });
    // Track starts after the 180 px label column and is 780 px wide.
    fireEvent.mouseDown(grid, { button: 0, clientX: 180 + 78 });
    fireEvent.mouseMove(grid, { clientX: 180 + 390 });
    fireEvent.mouseUp(grid, { clientX: 180 + 390 });
    expect(ctx.range.from).toBeCloseTo(T0 + 600, -1);
    expect(ctx.range.to).toBeCloseTo(T0 + 3000, -1);
  });

  it("zooms to a span on double-click and back with Fit; Ctrl-scroll zooms", () => {
    renderTimeline();
    expect(viewOf()).toEqual({ from: T0, to: T0 + 6000 });
    fireEvent.doubleClick(bar(sub2.span_id));
    const zoomed = viewOf();
    // The span (1.0-1.5 s) with a 10% margin either side.
    expect(zoomed).toEqual({ from: T0 + 950, to: T0 + 1550 });
    fireEvent.click(screen.getByRole("button", { name: "Fit" }));
    expect(viewOf()).toEqual({ from: T0, to: T0 + 6000 });
    const grid = screen.getByRole("group", { name: "Timeline" });
    grid.getBoundingClientRect = () => ({ left: 0, top: 0, width: 960, height: 600, right: 960, bottom: 600 });
    fireEvent.wheel(grid, { deltaY: -100, ctrlKey: true, clientX: 180 + 390 });
    const v = viewOf();
    expect(v.to - v.from).toBeLessThan(6000);
  });

  it("selects and opens a span on click", () => {
    renderTimeline();
    fireEvent.click(bar(llm1.span_id));
    expect(ctx.drawerSpanId).toBe(llm1.span_id);
    expect(bar(llm1.span_id)).toHaveAttribute("aria-pressed", "true");
  });

  it("keeps the DOM bounded for 5,000 spans, shrinking rows when zoomed out", () => {
    const many = Array.from({ length: 5000 }, (_, i) => ({
      span_id: String(i).padStart(16, "0"), trace_id: A, kind: "tool_call", name: `t${i}`, status: "ok",
      // Every span overlaps the next, so each needs its own row.
      start_time: at(i * 0.01), end_time: at(i * 0.01 + 100),
    }));
    renderTimeline(many, { ...detail, agents: [] });
    expect(screen.getAllByTestId("timeline-bar").length).toBeLessThan(800);
    // Rows keep a readable height and the list scrolls instead of squashing them.
    expect(screen.getAllByRole("group", { name: / spans$/ })[0]).toHaveStyle({ height: "22px" });
  });

  it("labels each row with the span's kind and model or tool, with a legend", () => {
    renderTimeline();
    const labels = screen.getAllByTestId("timeline-label").map((l) => l.textContent);
    expect(labels.slice(0, 3)).toEqual(["LLM · plan", "Client tool · read_file", "LLM · answer"]);
    expect(screen.getByTestId("timeline-legend")).toHaveTextContent("LLM call");
    fireEvent.click(screen.getAllByTestId("timeline-label")[1]);
    expect(ctx.drawerSpanId).toBe(tool.span_id);
  });

  it("pans a zoomed view with Shift-scroll and the scrollbar, never past the session", () => {
    renderTimeline();
    fireEvent.click(screen.getByRole("button", { name: "Zoom in" }));
    expect(viewOf()).toEqual({ from: T0 + 1500, to: T0 + 4500 });
    const grid = screen.getByRole("group", { name: "Timeline" });
    // 780 px of track shows 3 s, so 260 px is 1 s.
    fireEvent.wheel(grid, { deltaY: 260, shiftKey: true });
    expect(viewOf()).toEqual({ from: T0 + 2500, to: T0 + 5500 });
    fireEvent.wheel(grid, { deltaY: 2600, shiftKey: true });
    expect(viewOf()).toEqual({ from: T0 + 3000, to: T0 + 6000 });
    const bar = screen.getByTestId("timeline-scroll");
    bar.scrollLeft = 0;
    fireEvent.scroll(bar);
    expect(viewOf()).toEqual({ from: T0, to: T0 + 3000 });
  });

  it("opens a large session on turn 1 and steps through turns, listing only that turn's rows", () => {
    const turns = 150;
    const many = [];
    const traces = [];
    for (let i = 0; i < turns; i++) {
      const trace = String(i).padStart(32, "0");
      traces.push({ trace_id: trace, turn_index: i });
      many.push({ span_id: `${String(i).padStart(14, "0")}01`, trace_id: trace, kind: "llm_inference", name: `ask ${i}`, status: "ok", start_time: at(i * 60), end_time: at(i * 60 + 1) });
      many.push({ span_id: `${String(i).padStart(14, "0")}02`, trace_id: trace, kind: "tool_call", name: `tool ${i}`, status: "ok", start_time: at(i * 60 + 1.1), end_time: at(i * 60 + 1.5) });
    }
    renderTimeline(many, { ...detail, agents: [], traces });
    expect(screen.getByTestId("turn-position")).toHaveTextContent("Turn 1 of 150");
    expect(screen.getAllByTestId("timeline-label").map((l) => l.textContent)).toEqual(["LLM · ask 0", "Tool · tool 0"]);
    fireEvent.click(screen.getByRole("button", { name: "Next turn" }));
    expect(screen.getByTestId("turn-position")).toHaveTextContent("Turn 2 of 150");
    expect(screen.getAllByTestId("timeline-label").map((l) => l.textContent)).toEqual(["LLM · ask 1", "Tool · tool 1"]);
    fireEvent.click(screen.getByRole("button", { name: "Previous turn" }));
    expect(screen.getByTestId("turn-position")).toHaveTextContent("Turn 1 of 150");
    fireEvent.click(screen.getByRole("button", { name: "Fit" }));
    expect(screen.getByTestId("turn-position")).toHaveTextContent("150 turns");
    expect(screen.queryAllByTestId("turn-rule")).toHaveLength(0);
    // Across 150 turns the view shows one segment per turn instead of span rows.
    expect(screen.queryAllByTestId("timeline-label")).toHaveLength(0);
    const segments = screen.getAllByTestId("turn-segment");
    expect(segments).toHaveLength(150);
    fireEvent.click(segments[41]);
    expect(screen.getByTestId("turn-position")).toHaveTextContent("Turn 42 of 150");
    expect(screen.getAllByTestId("timeline-label").map((l) => l.textContent)).toEqual(["LLM · ask 41", "Tool · tool 41"]);
  });

  it("uses a selected range as its axis, so Fit shows the range", () => {
    renderTimeline();
    act(() => ctx.dispatch({ type: "range", range: { from: T0 + 5000, to: T0 + 6000 } }));
    expect(viewOf()).toEqual({ from: T0 + 5000, to: T0 + 6000 });
    expect(screen.getByRole("button", { name: "Fit" })).toBeDisabled();
    expect(ctx.viewport).toEqual({ from: T0 + 5000, to: T0 + 6000 });
  });
});
