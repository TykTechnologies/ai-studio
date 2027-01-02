import React from "react";
import { cleanup, render, screen, fireEvent, waitFor, act } from "@testing-library/react";
import { MemoryRouter, Routes, Route, useLocation } from "react-router-dom";
import ComplianceOverview from "./ComplianceOverview";
import apiClient from "../utils/apiClient";
import { PermissionDeniedError, EnterpriseFeatureError } from "../utils/apiErrors";
import { expectNoRemovedNotice, mockRemoved } from "../utils/retentionTestHelpers";

jest.mock("../utils/apiClient");

// The tabs and cards have their own tests; here they are stubs, and the
// Filter Events tab reports the linked event it was given.
jest.mock("../components/compliance/FilterEventsTab", () => ({ eventId, onCloseEvent, startDate }) => (
  <div data-testid="filter-events-tab">
    <span data-testid="filter-events-start">{startDate}</span>
    <span data-testid="linked-event-id">{eventId || "none"}</span>
    <button onClick={onCloseEvent}>close link</button>
  </div>
));
// The panels show the marker of the data they were given.
jest.mock("../components/compliance/SummaryCards", () => ({ summary }) => (
  <div data-testid="summary-cards">{summary?.marker}</div>
));
jest.mock("../components/compliance/HighRiskAppsTable", () => ({ apps }) => (
  <div data-testid="high-risk-table">{Array.isArray(apps) && apps.map((a) => a.marker).join(",")}</div>
));
jest.mock("../components/compliance/PolicyViolationsTab", () => ({ data, startDate }) => (
  <div data-testid="policy-tab">
    {data?.marker}
    <span data-testid="policy-start">{startDate}</span>
  </div>
));
jest.mock("../components/compliance/BudgetComplianceTab", () => ({ data }) => (
  <div data-testid="budget-tab">{data?.marker}</div>
));
jest.mock("../components/compliance/ErrorsTab", () => ({ data }) => <div data-testid="errors-tab">{data?.marker}</div>);
jest.mock("../components/compliance/AppRiskModal", () => ({ startDate }) => (
  <span data-testid="app-risk-start">{startDate}</span>
));
// The picker's end date is today, and a range can have 366 days.
const mockStart = new Date(Date.now() - 60 * 24 * 60 * 60 * 1000).toISOString().slice(0, 10);
// The date picker sets a new start date, or both dates, and applies them.
jest.mock("../components/common/DateRangePicker", () => ({ onStartDateChange, onEndDateChange, onUpdate }) => (
  <div>
    <button onClick={() => onStartDateChange(mockStart)}>set start</button>
    {[
      ["2023-01-01", "2024-01-01"],
      ["2023-01-01", "2024-01-02"],
      ["2024-03-11", "2024-03-10"],
      ["2025-11-20", "2025-11-22"],
      ["2025-11-20", "2025-12-05"],
    ].map(([start, end]) => (
      <button
        key={start + end}
        onClick={() => {
          onStartDateChange(start);
          onEndDateChange(end);
        }}
      >
        {`set ${start}..${end}`}
      </button>
    ))}
    <button onClick={onUpdate}>update range</button>
  </div>
));

const Location = () => {
  const location = useLocation();
  return <span data-testid="location">{location.pathname + location.search}</span>;
};

const renderAt = (url) =>
  render(
    <MemoryRouter initialEntries={[url]}>
      <Routes>
        <Route
          path="/admin/compliance"
          element={
            <>
              <ComplianceOverview />
              <Location />
            </>
          }
        />
      </Routes>
    </MemoryRouter>
  );

describe("ComplianceOverview links to one event (?event=)", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockImplementation((url) =>
      Promise.resolve({ data: url === "/compliance/available" ? { available: true } : {} })
    );
  });

  test("?event=<id> opens the Filter Events tab with that event", async () => {
    renderAt("/admin/compliance?event=4242");
    expect(await screen.findByTestId("filter-events-tab")).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Filter Events" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByTestId("linked-event-id")).toHaveTextContent("4242");
  });

  test("closing the linked event drops ?event= and keeps the tab", async () => {
    renderAt("/admin/compliance?event=4242&tab=x");
    fireEvent.click(await screen.findByText("close link"));
    await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent("/admin/compliance?tab=x"));
    expect(screen.getByTestId("linked-event-id")).toHaveTextContent("none");
    expect(screen.getByRole("tab", { name: "Filter Events" })).toHaveAttribute("aria-selected", "true");
  });

  test("a malformed id is ignored", async () => {
    renderAt("/admin/compliance?event=1%20OR%201");
    expect(await screen.findByTestId("policy-tab")).toBeInTheDocument();
    expect(screen.queryByTestId("filter-events-tab")).not.toBeInTheDocument();
  });

  test("without ?event= the page opens on its first tab", async () => {
    renderAt("/admin/compliance");
    expect(await screen.findByTestId("policy-tab")).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Policy Violations" })).toHaveAttribute("aria-selected", "true");
  });
});

// deferred is a promise the test settles by hand.
const deferred = () => {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
};

const PANEL_URLS = [
  "/compliance/summary",
  "/compliance/high-risk-apps",
  "/compliance/policy-violations",
  "/compliance/budget-alerts",
  "/compliance/errors",
];

// callsTo lists the params of each request to url.
const callsTo = (url) => apiClient.get.mock.calls.filter(([u]) => u === url).map(([, opts]) => opts?.params);

// pending holds one deferred per panel request, in order, by url.
let pending;

const respondWithDeferreds = () => {
  pending = {};
  apiClient.get.mockImplementation((url) => {
    if (url === "/compliance/available") return Promise.resolve({ data: { available: true } });
    const d = deferred();
    (pending[url] = pending[url] || []).push(d);
    return d.promise;
  });
};

const respondWithMarkers = () => {
  apiClient.get.mockImplementation((url, opts) => {
    if (url === "/compliance/available") return Promise.resolve({ data: { available: true } });
    const marker = `${url.split("/").pop()}@${opts?.params?.start_date}`;
    if (url === "/compliance/high-risk-apps") return Promise.resolve({ data: [{ marker }] });
    return Promise.resolve({ data: { marker } });
  });
};

describe("ComplianceOverview loads each panel on its own", () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  test("the summary and high risk table render as their own requests return", async () => {
    respondWithDeferreds();
    renderAt("/admin/compliance");
    await waitFor(() => expect(pending["/compliance/high-risk-apps"]).toHaveLength(1));
    expect(pending["/compliance/summary"]).toHaveLength(1);
    expect(screen.getByLabelText("Loading the compliance summary")).toBeInTheDocument();
    expect(screen.getByLabelText("Loading high risk applications")).toBeInTheDocument();

    await act(async () => pending["/compliance/high-risk-apps"][0].resolve({ data: [{ marker: "risky" }] }));
    expect(screen.getByTestId("high-risk-table")).toHaveTextContent("risky");
    expect(screen.queryByTestId("summary-cards")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Loading the compliance summary")).toBeInTheDocument();

    await act(async () => pending["/compliance/summary"][0].resolve({ data: { marker: "sum" } }));
    expect(screen.getByTestId("summary-cards")).toHaveTextContent("sum");
  });

  test("budget and errors data load only when their tab is first opened", async () => {
    respondWithMarkers();
    renderAt("/admin/compliance");
    expect(await screen.findByTestId("policy-tab")).toHaveTextContent("policy-violations@");
    expect(callsTo("/compliance/budget-alerts")).toHaveLength(0);
    expect(callsTo("/compliance/errors")).toHaveLength(0);

    fireEvent.click(screen.getByRole("tab", { name: "Budget Compliance" }));
    expect(await screen.findByTestId("budget-tab")).toHaveTextContent("budget-alerts@");
    expect(callsTo("/compliance/errors")).toHaveLength(0);

    fireEvent.click(screen.getByRole("tab", { name: "Errors" }));
    expect(await screen.findByTestId("errors-tab")).toHaveTextContent("errors@");

    // Reopening a loaded tab does not fetch it again.
    fireEvent.click(screen.getByRole("tab", { name: "Budget Compliance" }));
    fireEvent.click(screen.getByRole("tab", { name: "Policy Violations" }));
    expect(await screen.findByTestId("policy-tab")).toBeInTheDocument();
    for (const url of PANEL_URLS) {
      expect(callsTo(url)).toHaveLength(1);
    }
  });

  test("a page opened on Filter Events fetches no tab data", async () => {
    respondWithMarkers();
    renderAt("/admin/compliance?event=7");
    expect(await screen.findByTestId("filter-events-tab")).toBeInTheDocument();
    await screen.findByTestId("summary-cards");
    expect(callsTo("/compliance/policy-violations")).toHaveLength(0);
    expect(callsTo("/compliance/budget-alerts")).toHaveLength(0);
    expect(callsTo("/compliance/errors")).toHaveLength(0);
  });

  test("a failed request shows an error in its own panel only", async () => {
    apiClient.get.mockImplementation((url) => {
      if (url === "/compliance/available") return Promise.resolve({ data: { available: true } });
      if (url === "/compliance/high-risk-apps") return Promise.reject(new Error("boom"));
      if (url === "/compliance/policy-violations") return Promise.reject(new PermissionDeniedError());
      return Promise.resolve({ data: { marker: "ok" } });
    });
    renderAt("/admin/compliance");
    expect(await screen.findByText("Failed to load high risk applications")).toBeInTheDocument();
    expect(await screen.findByText("Your role does not include access to the compliance overview")).toBeInTheDocument();
    expect(screen.getByTestId("summary-cards")).toHaveTextContent("ok");
    expect(screen.queryByTestId("high-risk-table")).not.toBeInTheDocument();

    // Other tabs still load, and a failed tab is fetched again when reopened.
    fireEvent.click(screen.getByRole("tab", { name: "Budget Compliance" }));
    expect(await screen.findByTestId("budget-tab")).toHaveTextContent("ok");
    fireEvent.click(screen.getByRole("tab", { name: "Policy Violations" }));
    await waitFor(() => expect(callsTo("/compliance/policy-violations")).toHaveLength(2));
  });

  test("an enterprise-required answer shows the Enterprise Feature notice", async () => {
    apiClient.get.mockImplementation((url) => {
      if (url === "/compliance/available") return Promise.resolve({ data: { available: true } });
      if (url === "/compliance/summary") return Promise.reject(new EnterpriseFeatureError());
      return Promise.resolve({ data: {} });
    });
    renderAt("/admin/compliance");
    expect(await screen.findByText("Enterprise Feature")).toBeInTheDocument();
  });

  test("a failed availability check shows an error, not the Enterprise Feature notice", async () => {
    apiClient.get.mockImplementation(() => Promise.reject(new Error("network down")));
    renderAt("/admin/compliance");
    expect(await screen.findByText("Failed to check enterprise availability")).toBeInTheDocument();
    expect(screen.queryByText("Enterprise Feature")).not.toBeInTheDocument();
    expect(apiClient.get).toHaveBeenCalledTimes(1);
  });

  test("updating the date range refreshes the page panels and the open tab; other tabs on opening", async () => {
    respondWithMarkers();
    renderAt("/admin/compliance");
    fireEvent.click(await screen.findByRole("tab", { name: "Budget Compliance" }));
    expect(await screen.findByTestId("budget-tab")).toBeInTheDocument();
    const firstStart = callsTo("/compliance/summary")[0].start_date;

    fireEvent.click(screen.getByText("set start"));
    // Changing a date alone fetches nothing; Update applies it.
    expect(callsTo("/compliance/summary")).toHaveLength(1);
    fireEvent.click(screen.getByText("update range"));

    expect(await screen.findByTestId("budget-tab")).toHaveTextContent(`budget-alerts@${mockStart}`);
    expect(screen.getByTestId("summary-cards")).toHaveTextContent(`summary@${mockStart}`);
    expect(screen.getByTestId("high-risk-table")).toHaveTextContent(`high-risk-apps@${mockStart}`);
    expect(callsTo("/compliance/high-risk-apps")[1]).toEqual(expect.objectContaining({ start_date: mockStart, limit: 10 }));
    // The Policy tab is closed: it keeps its old data until opened.
    expect(callsTo("/compliance/policy-violations")).toEqual([expect.objectContaining({ start_date: firstStart })]);
    expect(callsTo("/compliance/errors")).toHaveLength(0);

    fireEvent.click(screen.getByRole("tab", { name: "Policy Violations" }));
    expect(await screen.findByTestId("policy-tab")).toHaveTextContent(`policy-violations@${mockStart}`);
    expect(callsTo("/compliance/policy-violations")).toHaveLength(2);
  });

  test("drill-downs, Filter Events and export use the applied range, not the picker's draft", async () => {
    respondWithMarkers();
    // jsdom has no createObjectURL and cannot follow the download link.
    const createObjectURL = window.URL.createObjectURL;
    window.URL.createObjectURL = jest.fn(() => "blob:x");
    const click = jest.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    renderAt("/admin/compliance");
    await screen.findByTestId("policy-tab");
    const applied = callsTo("/compliance/summary")[0].start_date;
    const exportStarts = () => callsTo("/compliance/export").map((p) => p.start_date);

    // A picker change without Update changes nothing.
    fireEvent.click(screen.getByText("set start"));
    expect(screen.getByTestId("policy-start")).toHaveTextContent(applied);
    expect(screen.getByTestId("app-risk-start")).toHaveTextContent(applied);
    fireEvent.click(screen.getByText("Export CSV"));
    await waitFor(() => expect(exportStarts()).toEqual([applied]));
    fireEvent.click(screen.getByRole("tab", { name: "Filter Events" }));
    expect(screen.getByTestId("filter-events-start")).toHaveTextContent(applied);

    // Update applies it everywhere.
    fireEvent.click(screen.getByText("update range"));
    await waitFor(() => expect(screen.getByTestId("filter-events-start")).toHaveTextContent(mockStart));
    expect(screen.getByTestId("app-risk-start")).toHaveTextContent(mockStart);
    fireEvent.click(screen.getByText("Export CSV"));
    await waitFor(() => expect(exportStarts()).toEqual([applied, mockStart]));
    fireEvent.click(screen.getByRole("tab", { name: "Policy Violations" }));
    await waitFor(() => expect(screen.getByTestId("policy-start")).toHaveTextContent(mockStart));
    expect(click).toHaveBeenCalledTimes(2);

    click.mockRestore();
    window.URL.createObjectURL = createObjectURL;
  });

  test("a slow response from before a date change does not replace the newer one", async () => {
    respondWithDeferreds();
    renderAt("/admin/compliance");
    await waitFor(() => expect(pending["/compliance/summary"]).toHaveLength(1));
    fireEvent.click(screen.getByText("set start"));
    fireEvent.click(screen.getByText("update range"));
    await waitFor(() => expect(pending["/compliance/summary"]).toHaveLength(2));

    await act(async () => pending["/compliance/summary"][1].resolve({ data: { marker: "new" } }));
    await act(async () => pending["/compliance/summary"][0].resolve({ data: { marker: "old" } }));
    expect(screen.getByTestId("summary-cards")).toHaveTextContent("new");
  });
});

// The API answers 400 for a range over 366 days (end day included) or one
// that runs backwards (TestComplianceDateRangeBounds); the page says so and
// keeps the range it shows.
describe("ComplianceOverview checks the date range before applying it", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockImplementation((url) =>
      Promise.resolve({ data: url === "/compliance/available" ? { available: true } : {} })
    );
  });

  const summaryRanges = () =>
    apiClient.get.mock.calls
      .filter(([url]) => url === "/compliance/summary")
      .map(([, opts]) => `${opts.params.start_date}..${opts.params.end_date}`);

  test("366 days, end day included, is applied", async () => {
    renderAt("/admin/compliance");
    await screen.findByTestId("summary-cards");
    fireEvent.click(screen.getByText("set 2023-01-01..2024-01-01"));
    fireEvent.click(screen.getByText("update range"));
    await waitFor(() => expect(summaryRanges()).toContain("2023-01-01..2024-01-01"));
    expect(screen.queryByText(/must not/)).not.toBeInTheDocument();
  });

  test.each([
    ["2023-01-01..2024-01-02", "The date range must not exceed 366 days"],
    ["2024-03-11..2024-03-10", "The start date must not be after the end date"],
  ])("%s is not applied: %s", async (dates, message) => {
    renderAt("/admin/compliance");
    await screen.findByTestId("summary-cards");
    const before = summaryRanges();
    fireEvent.click(screen.getByText(`set ${dates}`));
    fireEvent.click(screen.getByText("update range"));
    expect(await screen.findByText(message)).toBeInTheDocument();
    expect(summaryRanges()).toEqual(before);

    // A valid range afterwards clears the message and applies.
    fireEvent.click(screen.getByText("set 2023-01-01..2024-01-01"));
    fireEvent.click(screen.getByText("update range"));
    await waitFor(() => expect(summaryRanges()).toContain("2023-01-01..2024-01-01"));
    expect(screen.queryByText(message)).not.toBeInTheDocument();
  });
});

// The page shows figures from all three data sets, and trends against the period
// before, of the same length: 366 days here, so from 2021-12-31 on.
describe("ComplianceOverview says when records were removed by retention", () => {
  const none = { llm_chat_records: null, proxy_logs: null, compliance_events: null };
  const open = async (removed, start, end) => {
    jest.clearAllMocks();
    apiClient.get.mockImplementation((url) =>
      Promise.resolve({ data: url === "/compliance/available" ? { available: true } : {} })
    );
    mockRemoved(apiClient, { ...none, ...removed });
    renderAt("/admin/compliance");
    await screen.findByTestId("summary-cards");
    if (!start) return; // the last 7 days
    fireEvent.click(screen.getByText(`set ${start}..${end}`));
    fireEvent.click(screen.getByText("update range"));
    await screen.findByText(start, { selector: "[data-testid=policy-start]" });
  };
  const year = ["2023-01-01", "2024-01-01"];

  test.each([
    ["llm_chat_records", "Chat records"],
    ["proxy_logs", "Proxy logs"],
    ["compliance_events", "Compliance events"],
  ])("only %s, also when they are only in the period before", async (dataset, name) => {
    await open({ [dataset]: "2022-01-01T00:00:00Z" }, ...year);
    const notice = await screen.findByText(/removed by retention/);
    expect(notice).toHaveTextContent(
      `${name} from before 2022-01-01 (UTC) were removed by retention. This page covers 2023-01-01 to 2024-01-01, its trends compare with the days from 2021-12-31 on, and budgets count from the start of their budget period, so figures and trends can be incomplete.`
    );
  });

  test("one notice for several data sets", async () => {
    await open({ llm_chat_records: "2023-05-01T00:00:00Z", proxy_logs: "2023-06-01T00:00:00Z" }, ...year);
    const notice = await screen.findByText(/removed by retention/);
    expect(notice).toHaveTextContent("Chat records from before 2023-05-01 (UTC) were removed by retention. Proxy logs from before 2023-06-01 (UTC)");
    expect(notice).not.toHaveTextContent("Compliance events");
  });

  test("nothing when none were, or only earlier ones", async () => {
    const before = "2021-12-31T00:00:00Z";
    await open({ llm_chat_records: before, proxy_logs: before, compliance_events: before }, ...year);
    await expectNoRemovedNotice(apiClient);
  });

  // A budget on these days counts from 23 October at the earliest, 31 days before
  // the end; the period before begins on 17 November.
  test("chat records go by the budget period, the others don't", async () => {
    const days = ["2025-11-20", "2025-11-22"];
    await open({ llm_chat_records: "2025-11-10T00:00:00Z" }, ...days);
    expect(await screen.findByText(/removed by retention/)).toHaveTextContent("Chat records from before 2025-11-10 (UTC)");
    cleanup();
    await open({ proxy_logs: "2025-11-10T00:00:00Z", compliance_events: "2025-11-10T00:00:00Z" }, ...days);
    await expectNoRemovedNotice(apiClient);
  });

  test("a past range: nothing for chat records removed exactly 31 days before its end, the notice for one day later", async () => {
    const days = ["2025-11-20", "2025-11-22"]; // it ends at midnight after the 22nd
    await open({ llm_chat_records: "2025-10-23T00:00:00Z" }, ...days);
    await expectNoRemovedNotice(apiClient);
    cleanup();
    await open({ llm_chat_records: "2025-10-24T00:00:00Z" }, ...days);
    expect(await screen.findByText(/removed by retention/)).toBeInTheDocument();
  });

  // With the clock at noon, 31 days back is noon of 17 February.
  describe("up to now", () => {
    beforeEach(() => {
      jest.useFakeTimers("modern");
      jest.setSystemTime(new Date("2026-03-20T12:00:00Z"));
    });
    afterEach(() => {
      jest.useRealTimers();
    });

    test.each([
      ["2026-02-12", "36 days ago, the shortest retention period"],
      ["2026-02-17", "31 days ago, where the longest budget period can begin"],
    ])("the default view shows nothing for chat records from before %s: %s", async (day) => {
      await open({ llm_chat_records: `${day}T00:00:00Z` });
      await expectNoRemovedNotice(apiClient);
    });

    test("the default view shows the notice for chat records from before one day later, 30 days ago", async () => {
      await open({ llm_chat_records: "2026-02-18T00:00:00Z" });
      expect(await screen.findByText(/removed by retention/)).toHaveTextContent("Chat records from before 2026-02-18 (UTC)");
    });

    // Its end alone would put the start of the budget period after these.
    test("a range that ends in the future counts from now", async () => {
      jest.setSystemTime(new Date("2025-11-22T12:00:00Z"));
      await open({ llm_chat_records: "2025-10-23T00:00:00Z" }, "2025-11-20", "2025-12-05");
      expect(await screen.findByText(/removed by retention/)).toBeInTheDocument();
    });
  });
});
