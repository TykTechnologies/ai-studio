import React from "react";
import { act, render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import RouterTargetPerformance from "./RouterTargetPerformance";
import ModelPerformancePanel, { TOP_ROWS } from "./ModelPerformancePanel";
import { NO_REQUESTS_TEXT } from "./performanceFormat";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn() },
}));

const wrap = (ui) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>{ui}</MemoryRouter>
    </ThemeProvider>,
  );

const v = (value, n) => ({ value, n });
const windowOf = (over = {}) => ({
  from: "2026-12-01T00:00:00Z",
  to: "2026-12-15T00:00:00Z",
  percentile: 95,
  retention_days: 35,
  timings_recorded_from: "2026-11-01T00:00:00Z",
  min_samples: 200,
  ...over,
});
// deferred is a request the test answers when it chooses.
const deferred = () => {
  let resolve;
  const promise = new Promise((res) => {
    resolve = res;
  });
  return { promise, resolve };
};
// heldRequests makes every GET wait for the test to answer it.
const heldRequests = () => {
  const calls = [];
  apiClient.get.mockImplementation(() => {
    const d = deferred();
    calls.push(d);
    return d.promise;
  });
  return calls;
};
const httpError = (status) => Object.assign(new Error(`HTTP ${status}`), { response: { status } });

beforeEach(() => {
  apiClient.get.mockReset();
  window.localStorage.clear();
});

describe("RouterTargetPerformance", () => {
  const target = (over = {}) => ({
    llm: { id: 7, name: "OpenAI prod", vendor: "openai" },
    model: "gpt-4o",
    pool: "default",
    weight: 70,
    active: true,
    attempts: 700,
    provider_errors: 14,
    share: 0.7,
    error_rate: 0.02,
    provider_ttft: v(640, 600),
    end_to_end: v(2345, 900),
    requests: 900,
    ...over,
  });
  const respond = (targets) =>
    apiClient.get.mockResolvedValue({ data: { data: { window: windowOf(), router_id: 3, targets } } });

  it("shows one row per target with weight, share of traffic, error rate and the target's latency", async () => {
    respond([
      target(),
      target({
        llm: { id: 8, name: "Azure backup", vendor: "azure" },
        weight: 30,
        attempts: 300,
        provider_errors: 30,
        share: 0.3,
        error_rate: 0.1,
        provider_ttft: v(null, 120),
        end_to_end: v(3100, 250),
        requests: 250,
      }),
    ]);
    wrap(<RouterTargetPerformance routerId="3" />);
    const rows = await screen.findAllByTestId("router-target-row");
    expect(rows).toHaveLength(2);
    const first = within(rows[0]);
    expect(first.getByRole("link", { name: "OpenAI prod" })).toHaveAttribute("href", "/admin/llms/7#performance");
    expect(first.getByTestId("target-weight")).toHaveTextContent("70");
    expect(first.getByTestId("target-share")).toHaveTextContent("70.0%");
    expect(first.getByTestId("target-provider-ttft")).toHaveTextContent("640 ms");
    expect(first.getByTestId("target-end-to-end")).toHaveTextContent("2.35 s");
    expect(first.getByTestId("target-error-rate")).toHaveTextContent("2.0%");
    expect(first.getByTestId("target-requests")).toHaveTextContent("900");
    // The sample-size rule per cell: below the minimum, never a value.
    const second = within(rows[1]);
    expect(second.getByTestId("target-provider-ttft")).toHaveTextContent("Not enough data");
    expect(second.getByTestId("target-end-to-end")).toHaveTextContent("3.10 s");
    expect(second.getByTestId("target-share")).toHaveTextContent("30.0%");
    expect(screen.getByText(/Provider TTFT \(p95\)/)).toBeInTheDocument();
    expect(apiClient.get).toHaveBeenCalledWith(
      "/model-routers/3/performance",
      expect.objectContaining({ params: expect.objectContaining({ percentile: 95 }) }),
    );
  });

  it("marks idle and unlisted targets without zero-looking values", async () => {
    respond([
      target(),
      target({
        llm: { id: 9, name: "Idle", vendor: "openai" },
        attempts: 0,
        provider_errors: 0,
        share: 0,
        error_rate: null,
        provider_ttft: v(null, 0),
        end_to_end: v(null, 0),
        requests: 0,
      }),
      target({ llm: { id: 10, name: "Removed", vendor: "openai" }, pool: "", weight: 0, active: false }),
    ]);
    wrap(<RouterTargetPerformance routerId="3" />);
    const rows = await screen.findAllByTestId("router-target-row");
    const idle = within(rows[1]);
    expect(idle.getByTestId("target-provider-ttft")).toHaveTextContent("–");
    expect(idle.getByTestId("target-error-rate")).toHaveTextContent("–");
    const removed = within(rows[2]);
    expect(removed.getByText("Not in a pool")).toBeInTheDocument();
    expect(removed.getByTestId("target-weight")).toHaveTextContent("–");
    expect(removed.queryByText("Inactive")).not.toBeInTheDocument();
  });

  it("follows the percentile selector", async () => {
    respond([target()]);
    wrap(<RouterTargetPerformance routerId="3" />);
    await screen.findAllByTestId("router-target-row");
    fireEvent.click(screen.getByRole("button", { name: "p50" }));
    await waitFor(() =>
      expect(apiClient.get).toHaveBeenLastCalledWith(
        "/model-routers/3/performance",
        expect.objectContaining({ params: expect.objectContaining({ percentile: 50 }) }),
      ),
    );
    expect(await screen.findByText(/Provider TTFT \(p50\)/)).toBeInTheDocument();
  });

  it("never shows an answer to a superseded selection", async () => {
    const calls = heldRequests();
    const answer = (name) => ({
      data: { data: { window: windowOf(), router_id: 3, targets: [target({ llm: { id: 1, name, vendor: "openai" } })] } },
    });
    wrap(<RouterTargetPerformance routerId="3" />);
    await waitFor(() => expect(calls).toHaveLength(1));
    await act(async () => calls[0].resolve(answer("First answer")));
    expect(await screen.findByText("First answer")).toBeInTheDocument();
    // While the new selection loads, the old rows are not shown as its.
    fireEvent.click(screen.getByRole("button", { name: "p50" }));
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(screen.queryByText("First answer")).not.toBeInTheDocument();
    // The older request answers after the newer one: its rows never show.
    fireEvent.click(screen.getByRole("button", { name: "p90" }));
    await waitFor(() => expect(calls).toHaveLength(3));
    await act(async () => calls[2].resolve(answer("Newest answer")));
    expect(await screen.findByText("Newest answer")).toBeInTheDocument();
    await act(async () => calls[1].resolve(answer("Late answer")));
    expect(screen.queryByText("Late answer")).not.toBeInTheDocument();
    expect(screen.getByText("Newest answer")).toBeInTheDocument();
  });

  it("says there were no requests when the router sent no traffic", async () => {
    respond([target({ attempts: 0, share: null, error_rate: null })]);
    wrap(<RouterTargetPerformance routerId="3" />);
    expect(await screen.findByText(NO_REQUESTS_TEXT)).toBeInTheDocument();
    expect(screen.queryByTestId("router-targets-table")).not.toBeInTheDocument();
  });

  it("is left out in CE (402)", async () => {
    apiClient.get.mockRejectedValue(httpError(402));
    const { container } = wrap(<RouterTargetPerformance routerId="3" />);
    await waitFor(() => expect(container).toBeEmptyDOMElement());
  });

  it("explains a refusal for users who cannot read model providers (403)", async () => {
    apiClient.get.mockRejectedValue(httpError(403));
    wrap(<RouterTargetPerformance routerId="3" />);
    expect(await screen.findByTestId("router-performance-error")).toHaveTextContent(
      "needs read access to model providers",
    );
  });
});

describe("ModelPerformancePanel", () => {
  const llmRow = (id, requests, over = {}) => ({
    llm: { id, name: `Provider ${id}`, vendor: "openai" },
    requests,
    streaming_requests: requests,
    attempts: requests,
    provider_errors: 0,
    error_rate: 0,
    metrics: {
      ttft: v(500, requests),
      first_answer: v(500, requests),
      provider_ttft: v(400 + id, requests),
      output_speed: v(50 + id, requests),
      end_to_end: v(1000 + id, requests),
      gateway_overhead: v(10, requests),
    },
    ...over,
  });
  const respond = (llms) => apiClient.get.mockResolvedValue({ data: { data: { window: windowOf(), llms } } });
  const names = () =>
    screen.getAllByTestId("model-performance-row").map((r) => within(r).getAllByRole("link")[0].textContent);
  const panel = (props = {}) => (
    <ModelPerformancePanel startDate="2026-12-01" endDate="2026-12-14" llmId="" onClearLlm={jest.fn()} {...props} />
  );

  it("lists providers by requests, top 10 with Show all", async () => {
    // The API sends most requests first; the panel sorts anyway.
    respond(Array.from({ length: 12 }, (_, i) => llmRow(i + 1, (i + 1) * 100)));
    wrap(panel());
    await screen.findAllByTestId("model-performance-row");
    expect(names()).toHaveLength(TOP_ROWS);
    expect(names()[0]).toBe("Provider 12");
    expect(names()[9]).toBe("Provider 3");
    fireEvent.click(screen.getByTestId("model-performance-show-all"));
    expect(names()).toHaveLength(12);
    expect(screen.getByTestId("model-performance-show-all")).toHaveTextContent(`Show top ${TOP_ROWS}`);
  });

  it("sorts by a metric at the percentile, providers without enough data last", async () => {
    respond([
      llmRow(1, 300),
      llmRow(2, 200, { metrics: { ...llmRow(2, 200).metrics, provider_ttft: v(null, 20) } }),
      llmRow(3, 100),
    ]);
    wrap(panel());
    await screen.findAllByTestId("model-performance-row");
    fireEvent.click(screen.getByTestId("sort-providerTtft"));
    expect(names()).toEqual(["Provider 3", "Provider 1", "Provider 2"]);
    fireEvent.click(screen.getByTestId("sort-providerTtft"));
    expect(names()).toEqual(["Provider 1", "Provider 3", "Provider 2"]);
    const row2 = within(screen.getAllByTestId("model-performance-row")[2]);
    expect(row2.getByTestId("row-provider-ttft")).toHaveTextContent("Not enough data");
    fireEvent.click(screen.getByTestId("sort-errorRate"));
    fireEvent.click(screen.getByTestId("sort-outputSpeed"));
    expect(names()).toEqual(["Provider 3", "Provider 2", "Provider 1"]);
    fireEvent.click(screen.getByTestId("sort-endToEnd"));
    expect(names()).toEqual(["Provider 3", "Provider 2", "Provider 1"]);
  });

  it("links each row to the provider's Performance section", async () => {
    respond([llmRow(4, 100)]);
    wrap(panel());
    const row = (await screen.findAllByTestId("model-performance-row"))[0];
    expect(within(row).getByRole("link", { name: "Provider 4" })).toHaveAttribute("href", "/admin/llms/4#performance");
    expect(within(row).getByTestId("row-provider-ttft")).toHaveTextContent("404 ms");
    expect(within(row).getByTestId("row-output-speed")).toHaveTextContent("54 tokens/sec");
    expect(within(row).getByTestId("row-error-rate")).toHaveTextContent("0.0%");
  });

  it("follows the Dashboard's date range", async () => {
    respond([llmRow(1, 100)]);
    const { rerender } = wrap(panel());
    await screen.findAllByTestId("model-performance-row");
    expect(apiClient.get).toHaveBeenLastCalledWith(
      "/performance/llms",
      expect.objectContaining({ params: expect.objectContaining({ start_date: "2026-12-01", end_date: "2026-12-14" }) }),
    );
    rerender(
      <ThemeProvider theme={testTheme}>
        <MemoryRouter>{panel({ startDate: "2026-12-10", endDate: "2026-12-12" })}</MemoryRouter>
      </ThemeProvider>,
    );
    await waitFor(() =>
      expect(apiClient.get).toHaveBeenLastCalledWith(
        "/performance/llms",
        expect.objectContaining({ params: expect.objectContaining({ start_date: "2026-12-10", end_date: "2026-12-12" }) }),
      ),
    );
  });

  it("follows the llm_id deep link, and clearing it shows every provider", async () => {
    respond([llmRow(1, 300), llmRow(2, 200)]);
    const onClearLlm = jest.fn();
    const { rerender } = wrap(panel({ llmId: "2", onClearLlm }));
    await screen.findAllByTestId("model-performance-row");
    expect(names()).toEqual(["Provider 2"]);
    const chip = screen.getByTestId("model-performance-llm-scope");
    expect(chip).toHaveTextContent("LLM #2 only");
    fireEvent.click(within(chip).getByTestId("CancelIcon"));
    expect(onClearLlm).toHaveBeenCalled();
    // The Dashboard clears the link: every provider again, no chip.
    rerender(
      <ThemeProvider theme={testTheme}>
        <MemoryRouter>{panel({ llmId: "", onClearLlm })}</MemoryRouter>
      </ThemeProvider>,
    );
    expect(names()).toEqual(["Provider 1", "Provider 2"]);
    expect(screen.queryByTestId("model-performance-llm-scope")).not.toBeInTheDocument();
  });

  it("never shows an answer to a superseded selection", async () => {
    const calls = heldRequests();
    const answer = (id) => ({ data: { data: { window: windowOf(), llms: [llmRow(id, 100)] } } });
    wrap(panel());
    await waitFor(() => expect(calls).toHaveLength(1));
    await act(async () => calls[0].resolve(answer(1)));
    expect(await screen.findByText("Provider 1")).toBeInTheDocument();
    // While the new selection loads, the old rows are not shown as its.
    fireEvent.click(screen.getByRole("button", { name: "p50" }));
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(screen.queryByText("Provider 1")).not.toBeInTheDocument();
    // The older request answers after the newer one: its rows never show.
    fireEvent.click(screen.getByRole("button", { name: "p90" }));
    await waitFor(() => expect(calls).toHaveLength(3));
    await act(async () => calls[2].resolve(answer(3)));
    expect(await screen.findByText("Provider 3")).toBeInTheDocument();
    await act(async () => calls[1].resolve(answer(2)));
    expect(screen.queryByText("Provider 2")).not.toBeInTheDocument();
    expect(screen.getByText("Provider 3")).toBeInTheDocument();
  });

  it("shows the empty state without traffic, and nothing to users who cannot read model providers", async () => {
    respond([]);
    const { unmount } = wrap(panel());
    expect(await screen.findByText(NO_REQUESTS_TEXT)).toBeInTheDocument();
    unmount();
    apiClient.get.mockReset();
    apiClient.get.mockRejectedValue(httpError(403));
    const { container } = wrap(panel());
    await waitFor(() => expect(container).toBeEmptyDOMElement());
  });
});
