import React from "react";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes, useLocation, useNavigationType } from "react-router-dom";
import testTheme from "../utils/testTheme";
import SpendAnomalies from "./SpendAnomalies";
import AnomalyLinkRedirect from "../components/spend-anomalies/AnomalyLinkRedirect";
import AnomalyDrawer from "../components/spend-anomalies/AnomalyDrawer";
import { spendAnomalyService } from "../services/spendAnomalyService";
import useSystemFeatures from "../hooks/useSystemFeatures";
import apiClient from "../utils/apiClient";

jest.mock("../services/spendAnomalyService", () => ({
  spendAnomalyService: {
    list: jest.fn(),
    get: jest.fn(),
    act: jest.fn(),
    getSettings: jest.fn(),
    putSettings: jest.fn(),
    listMutes: jest.fn(),
    createMute: jest.fn(),
    updateMute: jest.fn(),
    cancelMute: jest.fn(),
  },
}));
jest.mock("../hooks/useSystemFeatures", () => ({ __esModule: true, default: jest.fn() }));
jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn(), post: jest.fn() } }));
let mockEnterprise = true;
jest.mock("../context/EditionContext", () => ({ useIsEnterprise: () => mockEnterprise }));
let mockGranted = () => true;
jest.mock("../context/PermissionsContext", () => ({
  usePermissions: () => ({
    can: (p) => mockGranted(p),
    canAnywhere: (p) => mockGranted(p),
    canAny: () => true,
    canAll: () => true,
  }),
}));
// jsdom has no canvas: the chart's table alternative carries the values.
jest.mock("../components/common/MemoizedChart", () => ({ MemoizedLineChart: () => <div data-testid="chart" /> }));

const attrs = (overrides = {}) => ({
  scope_type: "app",
  scope_id: 3,
  scope_name: "Support bot",
  currency: "USD",
  metric: "cost",
  type: "hourly",
  granularity: "hour",
  window_start: "2026-12-01T10:00:00Z",
  window_end: "2026-12-01T11:00:00Z",
  status: "open",
  resolve_reason: "",
  severity: "high",
  confidence: "normal",
  expected: 1,
  band_upper: 2,
  actual: 5,
  projected: null,
  deviation_pct: 400,
  new_activity: false,
  excess: 3,
  driver: "volume",
  contributors: [{ dimension: "model", value: "gpt-4o", expected: 1, actual: 4.5 }],
  related_scopes: [],
  budget: { has_budget: true, limit: 100, pct_used: 80 },
  action_reason: "",
  ...overrides,
});

const row = (id, overrides) => ({ id, type: "spend-anomalies", attributes: attrs(overrides) });

const detail = (overrides) => ({
  ...row("7", overrides),
  series: [
    { hour: "2026-12-01T09:00:00Z", actual: 1, expected: 1, band_upper: 2 },
    { hour: "2026-12-01T10:00:00Z", actual: 5, expected: 1, band_upper: 2 },
  ],
  links: {
    analytics: "/admin/dash?app_id=3&end_date=2026-12-01&start_date=2026-12-01",
    request_logs: "/admin/apps/3?logs_from=2026-12-01T10%3A00%3A00Z&logs_to=2026-12-01T11%3A00%3A00Z",
  },
});

const settings = (overrides = {}) => ({
  id: "1",
  attributes: {
    enabled: true,
    sensitivity: "medium",
    floor_overrides: {},
    floors_in_effect: { USD: { hourly: 5, daily: 50, source: "scaled" } },
    warming_up: false,
    ...overrides,
  },
});

const Location = () => {
  const loc = useLocation();
  const navigation = useNavigationType();
  return (
    <div data-testid="location" data-navigation={navigation}>
      {loc.search}
    </div>
  );
};

const renderPage = (url = "/admin/spend-anomalies") =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[url]}>
        <Routes>
          <Route path="/admin/spend-anomalies/:id" element={<AnomalyLinkRedirect />} />
          <Route
            path="/admin/spend-anomalies"
            element={
              <>
                <SpendAnomalies />
                <Location />
              </>
            }
          />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );

const search = () => new URLSearchParams(screen.getByTestId("location").textContent);

const features = (overrides = {}) => ({
  features: { feature_spend_anomalies: true, feature_groups: true, feature_webhooks: true, ...overrides },
  loading: false,
});

beforeEach(() => {
  jest.clearAllMocks();
  mockEnterprise = true;
  mockGranted = () => true;
  useSystemFeatures.mockReturnValue(features());
  spendAnomalyService.list.mockResolvedValue({ data: [row("7"), row("8", { scope_name: "Batch job", status: "acknowledged" })], meta: { total_count: 2 } });
  spendAnomalyService.get.mockResolvedValue(detail());
  spendAnomalyService.getSettings.mockResolvedValue(settings());
  spendAnomalyService.listMutes.mockResolvedValue({ data: [], meta: { total_count: 0 } });
  apiClient.get.mockResolvedValue({ data: { data: [{ id: 3, attributes: { name: "Support bot" } }] } });
});

describe("states", () => {
  it("says detection is not enabled while the flag is off, and calls no API", () => {
    useSystemFeatures.mockReturnValue(features({ feature_spend_anomalies: false }));
    renderPage();
    expect(screen.getByText(/Spend anomaly detection is not enabled/)).toBeInTheDocument();
    expect(spendAnomalyService.list).not.toHaveBeenCalled();
    expect(spendAnomalyService.getSettings).not.toHaveBeenCalled();
  });

  it("shows the empty state, and a different one under filters", async () => {
    spendAnomalyService.list.mockResolvedValue({ data: [], meta: { total_count: 0 } });
    renderPage();
    expect(await screen.findByText("No spend anomalies")).toBeInTheDocument();

    renderPage("/admin/spend-anomalies?status=open");
    expect(await screen.findByText("No anomalies match these filters")).toBeInTheDocument();
  });

  it("says when the baselines are still warming up", async () => {
    spendAnomalyService.getSettings.mockResolvedValue(settings({ warming_up: true }));
    renderPage();
    expect(await screen.findByText(/Warming up/)).toBeInTheDocument();
  });

  it("says when detection is switched off in the settings", async () => {
    spendAnomalyService.getSettings.mockResolvedValue(settings({ enabled: false }));
    renderPage();
    expect(await screen.findByText(/Detection is switched off in the settings/)).toBeInTheDocument();
  });

  it("Community Edition: no Team scope filter and no webhook link (AC8)", async () => {
    mockEnterprise = false;
    useSystemFeatures.mockReturnValue(features({ feature_groups: false, feature_webhooks: false }));
    renderPage("/admin/spend-anomalies?scope_type=team&scope_id=4");
    await waitFor(() => expect(spendAnomalyService.list).toHaveBeenCalled());
    expect(spendAnomalyService.list.mock.calls[0][0]).not.toHaveProperty("scope_type");
    expect(screen.queryByRole("link", { name: "webhook" })).not.toBeInTheDocument();

    await userEvent.click(screen.getByLabelText("Scope"));
    const options = within(screen.getByRole("listbox")).getAllByRole("option").map((o) => o.textContent);
    expect(options).toEqual(["All", "App", "LLM", "Organization"]);
  });

  it("Enterprise: Team filter and the webhook link", async () => {
    renderPage();
    expect(await screen.findByRole("link", { name: "webhook" })).toHaveAttribute("href", "/admin/webhooks");
    await userEvent.click(screen.getByLabelText("Scope"));
    expect(within(screen.getByRole("listbox")).getByRole("option", { name: "Team" })).toBeInTheDocument();
  });
});

describe("list and URL filters", () => {
  it("reads the filters from the URL into the list request", async () => {
    renderPage("/admin/spend-anomalies?status=open&severity=critical&scope_type=app&scope_id=3&from=2026-12-01&to=2026-12-02&sort=-excess&page=2");
    await waitFor(() => expect(spendAnomalyService.list).toHaveBeenCalled());
    expect(spendAnomalyService.list).toHaveBeenLastCalledWith({
      status: "open",
      severity: "critical",
      scope_type: "app",
      scope_id: 3,
      from: "2026-12-01T00:00:00Z",
      to: "2026-12-03T00:00:00Z",
      sort: "-excess",
      page: 2,
      page_size: 25,
    });
    expect(screen.getByText("App #3")).toBeInTheDocument();
  });

  it("writes a changed filter to the URL and goes back to the first page", async () => {
    renderPage("/admin/spend-anomalies?page=3");
    await screen.findByText("App: Batch job");
    await userEvent.click(screen.getByLabelText("Status"));
    await userEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Open" }));
    await waitFor(() => expect(search().get("status")).toBe("open"));
    expect(search().get("page")).toBeNull();
    expect(spendAnomalyService.list).toHaveBeenLastCalledWith(expect.objectContaining({ status: "open", page: 1 }));

    await userEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    await waitFor(() => expect(search().get("status")).toBeNull());
  });

  it("filters by project and agent type, by name", async () => {
    apiClient.get.mockImplementation(async (path) => ({
      data: { data: path === "/projects" ? [{ id: "8", attributes: { name: "Apollo" } }] : [{ id: "codex", name: "Codex" }] },
    }));
    renderPage();
    await userEvent.click(await screen.findByLabelText("Project"));
    await userEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Apollo" }));
    await waitFor(() => expect(search().get("project_id")).toBe("8"));
    await userEvent.click(screen.getByLabelText("Agent type"));
    await userEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Codex" }));
    await waitFor(() =>
      expect(spendAnomalyService.list).toHaveBeenLastCalledWith(expect.objectContaining({ project_id: 8, agent_type_id: "codex" })),
    );
    await userEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    await waitFor(() => expect(search().toString()).toBe(""));
  });

  it("clears only the filters, in the same history entry", async () => {
    renderPage(
      "/admin/spend-anomalies?status=open&severity=high&type=daily&scope_type=app&scope_id=3&project_id=8&agent_type_id=codex&from=2026-12-01&to=2026-12-02&sort=-excess&page=2&anomaly=7",
    );
    // The open drawer hides the page behind it from assistive technology.
    await userEvent.click(await screen.findByRole("button", { name: "Clear filters", hidden: true }));
    await waitFor(() => expect(search().toString()).toBe("sort=-excess&anomaly=7"));
    expect(screen.getByTestId("location")).toHaveAttribute("data-navigation", "REPLACE");
  });

  it("asks for no names it may not read, and shows the ids of a link", async () => {
    mockGranted = (p) => !/^(projects|agent-types):/.test(p);
    renderPage("/admin/spend-anomalies?project_id=8&agent_type_id=codex");
    expect(await screen.findByText("Project 8")).toBeInTheDocument();
    expect(screen.getByText("Agent type codex")).toBeInTheDocument();
    expect(screen.queryByLabelText("Project")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Agent type")).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalled();
    expect(spendAnomalyService.list).toHaveBeenLastCalledWith(expect.objectContaining({ project_id: 8, agent_type_id: "codex" }));
  });

  it("Community Edition: does not list projects", async () => {
    mockEnterprise = false;
    renderPage();
    expect(await screen.findByLabelText("Agent type")).toBeInTheDocument();
    expect(screen.queryByLabelText("Project")).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith("/projects", expect.anything());
  });

  it("drops a slower response for earlier filters (.122)", async () => {
    let finishFirst;
    spendAnomalyService.list.mockImplementationOnce(
      () => new Promise((resolve) => { finishFirst = () => resolve({ data: [row("9", { scope_name: "Stale row" })], meta: { total_count: 1 } }); }),
    );
    renderPage();
    await waitFor(() => expect(spendAnomalyService.list).toHaveBeenCalledTimes(1));
    await userEvent.click(screen.getByLabelText("Status"));
    await userEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Open" }));
    await screen.findByText("App: Batch job");
    await act(async () => finishFirst());
    expect(screen.queryByText(/Stale row/)).not.toBeInTheDocument();
    expect(screen.getByText("App: Batch job")).toBeInTheDocument();
  });

  it("opens the drawer from the keyboard and keeps it in the URL", async () => {
    renderPage();
    const first = await screen.findByRole("row", { name: /Support bot/ });
    first.focus();
    await userEvent.keyboard("{Enter}");
    await waitFor(() => expect(search().get("anomaly")).toBe("7"));
    const drawer = await screen.findByRole("dialog", { name: "App: Support bot" });
    expect(within(drawer).getByText("Top contributors")).toBeInTheDocument();
    await userEvent.click(within(drawer).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(search().get("anomaly")).toBeNull());
  });
});

describe("drawer", () => {
  const openDrawer = async (overrides) => {
    spendAnomalyService.get.mockResolvedValue(detail(overrides));
    renderPage("/admin/spend-anomalies?anomaly=7");
    return screen.findByRole("dialog", { name: /Support bot|Anomaly 7/ });
  };

  it("shows the chart with its table, contributors, driver, budget and links (AC1)", async () => {
    const drawer = await openDrawer();
    await within(drawer).findByText("Top contributors");
    expect(within(drawer).getByTestId("chart")).toBeInTheDocument();
    expect(within(drawer).getByText(/gpt-4o/)).toBeInTheDocument();
    expect(within(drawer).getByText(/More requests/)).toBeInTheDocument();
    expect(within(drawer).getByText(/80% of the \$100.00 budget/)).toBeInTheDocument();
    expect(within(drawer).getByRole("link", { name: "Edit the budget" })).toHaveAttribute("href", "/admin/apps/edit/3");
    expect(within(drawer).getByRole("link", { name: "Open analytics for this window" })).toHaveAttribute(
      "href",
      "/admin/dash?app_id=3&end_date=2026-12-01&start_date=2026-12-01",
    );
    expect(within(drawer).getByRole("link", { name: "Open request logs for this window" })).toHaveAttribute(
      "href",
      "/admin/apps/3?logs_from=2026-12-01T10%3A00%3A00Z&logs_to=2026-12-01T11%3A00%3A00Z",
    );
  });

  it("starts below the top nav so its title and Close are not hidden (TAS-66 QA)", async () => {
    const drawer = await openDrawer();
    expect(screen.getByTestId("spend-anomaly-drawer")).toBe(drawer);
    expect(drawer).toHaveStyle({
      top: "var(--studio-header-height)",
      height: "calc(100% - var(--studio-header-height))",
    });
    expect(await within(drawer).findByRole("heading", { name: "App: Support bot" })).toBeVisible();
    expect(within(drawer).getByRole("button", { name: "Close" })).toBeVisible();
  });

  it("says nothing about hidden contributors when contributors_redacted is false", async () => {
    const drawer = await openDrawer({ contributors_redacted: false });
    await within(drawer).findByText("Top contributors");
    expect(within(drawer).getByText(/gpt-4o/)).toBeInTheDocument();
    expect(within(drawer).queryByText(/Some contributors are hidden/)).not.toBeInTheDocument();
  });

  it("notes hidden contributors when contributors_redacted is true, beside the ones left", async () => {
    const drawer = await openDrawer({ scope_type: "llm", contributors_redacted: true });
    await within(drawer).findByText("Top contributors");
    expect(
      within(drawer).getByText("Some contributors are hidden because they belong to Workspaces you can't see."),
    ).toBeInTheDocument();
    expect(within(drawer).getByText(/gpt-4o/)).toBeInTheDocument();
  });

  it("all contributors hidden: the note alone, not the mass-event text", async () => {
    const drawer = await openDrawer({ scope_type: "llm", contributors: [], contributors_redacted: true });
    await within(drawer).findByText("Top contributors");
    expect(within(drawer).getByText(/Some contributors are hidden/)).toBeInTheDocument();
    expect(within(drawer).queryByText(/Contributors not computed/)).not.toBeInTheDocument();
  });

  it("drops a slower response for the anomaly shown before (.122)", async () => {
    let finishFirst;
    spendAnomalyService.get.mockImplementation((id) =>
      id === "7"
        ? new Promise((resolve) => { finishFirst = () => resolve(detail({ scope_name: "Stale anomaly" })); })
        : Promise.resolve({ ...detail({ scope_name: "Batch job" }), id }),
    );
    const drawer = (id) => (
      <ThemeProvider theme={testTheme}>
        <MemoryRouter>
          <AnomalyDrawer id={id} onClose={() => {}} />
        </MemoryRouter>
      </ThemeProvider>
    );
    const { rerender } = render(drawer("7"));
    await waitFor(() => expect(spendAnomalyService.get).toHaveBeenCalledWith("7"));
    rerender(drawer("8"));
    await screen.findByRole("dialog", { name: "App: Batch job" });
    await act(async () => finishFirst());
    expect(screen.queryByText(/Stale anomaly/)).not.toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "App: Batch job" })).toBeInTheDocument();
  });

  it("Community Edition: the budget link says enforcement is Enterprise", async () => {
    mockEnterprise = false;
    useSystemFeatures.mockReturnValue(features({ feature_groups: false }));
    const drawer = await openDrawer();
    expect(await within(drawer).findByRole("link", { name: "Open the budget settings" })).toBeInTheDocument();
    expect(within(drawer).getByText(/budget enforcement is an Enterprise feature/)).toBeInTheDocument();
  });

  it("lists the parent scopes the anomaly explains", async () => {
    const drawer = await openDrawer({ related_scopes: [{ type: "llm", id: 2, name: "OpenAI" }, { type: "org", id: 0, name: "" }] });
    expect(await within(drawer).findByRole("link", { name: "LLM: OpenAI" })).toHaveAttribute("href", "/admin/llms/2");
    expect(within(drawer).getByText("Organization")).toBeInTheDocument();
  });

  it.each([
    ["Acknowledge", "acknowledge", "Acknowledge", "acknowledged"],
    ["Resolve", "resolve", "Resolve", "resolved"],
    ["Mark expected", "expected", "Mark expected", "expected"],
  ])("%s asks for a reason and acts", async (button, action, confirm, status) => {
    spendAnomalyService.act.mockResolvedValue(row("7", { status, action_reason: "load test" }));
    const drawer = await openDrawer();
    await userEvent.click(await within(drawer).findByRole("button", { name: button }));
    const dialog = await screen.findByRole("dialog", { name: /this anomaly/ });
    await userEvent.type(within(dialog).getByLabelText("Reason (optional)"), " load test ");
    await userEvent.click(within(dialog).getByRole("button", { name: confirm }));
    await waitFor(() => expect(spendAnomalyService.act).toHaveBeenCalledWith("7", action, "load test"));
    expect(await within(drawer).findByText("Last note: load test")).toBeInTheDocument();
    // The list is reloaded to show the new status.
    await waitFor(() => expect(spendAnomalyService.list).toHaveBeenCalledTimes(2));
  });

  it("explains a 409 and reloads the anomaly behind the dialog, keeping the message", async () => {
    spendAnomalyService.act.mockRejectedValue({ response: { status: 409 } });
    const drawer = await openDrawer();
    await userEvent.click(await within(drawer).findByRole("button", { name: "Resolve" }));
    // A reload that takes a while, as over a network: the dialog and its
    // message stay up while it runs and after the resolved status arrives.
    let finishReload;
    spendAnomalyService.get.mockImplementation(
      () => new Promise((resolve) => { finishReload = () => resolve(detail({ status: "resolved", resolve_reason: "back_in_band" })); }),
    );
    const dialog = await screen.findByRole("dialog", { name: /Resolve this anomaly/ });
    await userEvent.click(within(dialog).getByRole("button", { name: "Resolve" }));
    expect(await within(dialog).findByText(/status changed and no longer allows this action/)).toBeInTheDocument();
    expect(spendAnomalyService.get).toHaveBeenCalledTimes(2);
    await act(async () => finishReload());
    expect(await within(drawer).findByText(/Back within the expected range/)).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: /Resolve this anomaly/ })).toBeInTheDocument();
    expect(screen.getByText(/status changed and no longer allows this action/)).toBeInTheDocument();
  });

  it("shows a daily anomaly's window as its UTC day", async () => {
    const drawer = await openDrawer({ type: "daily", granularity: "day", window_start: "2026-12-01T00:00:00Z", window_end: "2026-12-02T00:00:00Z" });
    expect(await within(drawer).findByText("2026-12-01 (UTC day)")).toBeInTheDocument();
  });

  it("offers no actions on a closed anomaly", async () => {
    const drawer = await openDrawer({ status: "resolved", resolve_reason: "back_in_band" });
    expect(await within(drawer).findByText(/Back within the expected range/)).toBeInTheDocument();
    expect(within(drawer).queryByRole("button", { name: "Resolve" })).not.toBeInTheDocument();
  });

  it("hides actions without spend-anomalies:write and Suspend without apps:publish", async () => {
    mockGranted = (p) => p === "spend-anomalies:read";
    const drawer = await openDrawer();
    await within(drawer).findByText("Top contributors");
    expect(within(drawer).queryByRole("button", { name: "Acknowledge" })).not.toBeInTheDocument();
    expect(within(drawer).queryByRole("button", { name: "Suspend App" })).not.toBeInTheDocument();
  });

  it("suspends the App after a confirmation", async () => {
    apiClient.post.mockResolvedValue({ data: {} });
    const drawer = await openDrawer();
    await userEvent.click(await within(drawer).findByRole("button", { name: "Suspend App" }));
    const confirm = await screen.findByRole("dialog", { name: "Suspend Support bot?" });
    await userEvent.click(within(confirm).getByRole("button", { name: "Suspend App" }));
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/apps/3/deactivate"));
    expect(await within(drawer).findByText(/The App is suspended/)).toBeInTheDocument();
  });

  it("opens the drawer from an event or notification link (/admin/spend-anomalies/:id)", async () => {
    renderPage("/admin/spend-anomalies/7");
    expect(await screen.findByRole("dialog", { name: "App: Support bot" })).toBeInTheDocument();
    expect(search().get("anomaly")).toBe("7");
    expect(spendAnomalyService.get).toHaveBeenCalledWith("7");
  });

  it("says when the anomaly does not exist", async () => {
    spendAnomalyService.get.mockRejectedValue({ response: { status: 404 } });
    renderPage("/admin/spend-anomalies?anomaly=99");
    expect(await screen.findByText("Anomaly not found.")).toBeInTheDocument();
  });
});

describe("mutes tab", () => {
  const mute = (id, overrides = {}) => ({
    id,
    attributes: {
      scope_type: "app",
      scope_id: 3,
      scope_name: "Support bot",
      starts_at: "2099-01-01T10:00:00Z",
      ends_at: "2099-01-02T10:00:00Z",
      reason: "load test",
      status: "scheduled",
      ...overrides,
    },
  });

  const openTab = async () => {
    renderPage("/admin/spend-anomalies?tab=mutes");
    await waitFor(() => expect(spendAnomalyService.listMutes).toHaveBeenCalled());
  };

  it("lists upcoming and active mutes", async () => {
    spendAnomalyService.listMutes.mockImplementation(({ status }) =>
      Promise.resolve({ data: status === "active" ? [mute("1", { status: "active" })] : [mute("2")], meta: {} }),
    );
    await openTab();
    expect(spendAnomalyService.listMutes).toHaveBeenCalledWith({ status: "active", all: true });
    expect(spendAnomalyService.listMutes).toHaveBeenCalledWith({ status: "scheduled", all: true });
    expect(await screen.findByText("Active")).toBeInTheDocument();
    expect(screen.getByText("Scheduled")).toBeInTheDocument();
  });

  it("drops a slower response for the view shown before (.122)", async () => {
    const finish = [];
    spendAnomalyService.listMutes.mockImplementation(({ status }) =>
      status
        ? new Promise((resolve) => finish.push(() => resolve({ data: [mute(status === "active" ? "1" : "2", { reason: "stale view" })], meta: {} })))
        : Promise.resolve({ data: [mute("9", { reason: "all view" })], meta: { total_count: 1 } }),
    );
    await openTab();
    await userEvent.click(screen.getByRole("button", { name: "All mutes" }));
    expect(await screen.findByText("all view")).toBeInTheDocument();
    await act(async () => finish.forEach((f) => f()));
    expect(screen.queryByText("stale view")).not.toBeInTheDocument();
    expect(screen.getByText("all view")).toBeInTheDocument();
  });

  it("validates and creates a mute", async () => {
    spendAnomalyService.createMute.mockResolvedValue(mute("3"));
    await openTab();
    await userEvent.click(await screen.findByRole("button", { name: "Mute a scope" }));
    const dialog = await screen.findByRole("dialog", { name: "Mute a scope" });
    await userEvent.click(within(dialog).getByRole("button", { name: "Mute" }));
    expect(within(dialog).getByText("Choose what to mute.")).toBeInTheDocument();
    expect(within(dialog).getByText("Enter when the mute ends.")).toBeInTheDocument();
    expect(within(dialog).getByText("A reason is required.")).toBeInTheDocument();
    expect(spendAnomalyService.createMute).not.toHaveBeenCalled();

    await userEvent.click(within(dialog).getByLabelText("App name"));
    await userEvent.click(await screen.findByRole("option", { name: "Support bot" }));
    await userEvent.type(within(dialog).getByLabelText("Ends"), "2099-01-02T10:00");
    await userEvent.type(within(dialog).getByLabelText(/Reason/), "launch");
    await userEvent.click(within(dialog).getByRole("button", { name: "Mute" }));
    await waitFor(() =>
      expect(spendAnomalyService.createMute).toHaveBeenCalledWith({
        scope_type: "app",
        scope_id: 3,
        ends_at: new Date("2099-01-02T10:00").toISOString(),
        reason: "launch",
      }),
    );
  });

  it("rejects an end before the start", async () => {
    await openTab();
    await userEvent.click(await screen.findByRole("button", { name: "Mute a scope" }));
    const dialog = await screen.findByRole("dialog", { name: "Mute a scope" });
    await userEvent.click(within(dialog).getByLabelText("Start later"));
    await userEvent.type(within(dialog).getByLabelText("Starts"), "2099-01-02T10:00");
    await userEvent.type(within(dialog).getByLabelText("Ends"), "2099-01-01T10:00");
    await userEvent.click(within(dialog).getByRole("button", { name: "Mute" }));
    expect(within(dialog).getByText("The end must be after the start.")).toBeInTheDocument();
  });

  it("edits and cancels a scheduled mute", async () => {
    spendAnomalyService.listMutes.mockImplementation(({ status }) =>
      Promise.resolve({ data: status === "scheduled" ? [mute("2")] : [], meta: {} }),
    );
    spendAnomalyService.updateMute.mockResolvedValue(mute("2"));
    spendAnomalyService.cancelMute.mockResolvedValue(undefined);
    await openTab();
    await userEvent.click(await screen.findByRole("button", { name: "Edit the mute of App: Support bot" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit mute" });
    const reason = within(dialog).getByLabelText(/Reason/);
    await userEvent.clear(reason);
    await userEvent.type(reason, "moved launch");
    await userEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(spendAnomalyService.updateMute).toHaveBeenCalledWith("2", {
        starts_at: new Date("2099-01-01T10:00:00Z").toISOString(),
        ends_at: new Date("2099-01-02T10:00:00Z").toISOString(),
        reason: "moved launch",
      }),
    );

    await userEvent.click(await screen.findByRole("button", { name: "Cancel the mute of App: Support bot" }));
    const confirm = await screen.findByRole("dialog", { name: "Cancel this mute?" });
    await userEvent.click(within(confirm).getByRole("button", { name: "Cancel the mute" }));
    await waitFor(() => expect(spendAnomalyService.cancelMute).toHaveBeenCalledWith("2"));
  });

  it("a running mute keeps its start", async () => {
    spendAnomalyService.listMutes.mockImplementation(({ status }) =>
      Promise.resolve({ data: status === "active" ? [mute("1", { status: "active", starts_at: "2020-01-01T00:00:00Z" })] : [], meta: {} }),
    );
    spendAnomalyService.updateMute.mockResolvedValue(mute("1"));
    await openTab();
    await userEvent.click(await screen.findByRole("button", { name: "Edit the mute of App: Support bot" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit mute" });
    expect(within(dialog).queryByLabelText("Starts")).not.toBeInTheDocument();
    await userEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(spendAnomalyService.updateMute).toHaveBeenCalled());
    expect(spendAnomalyService.updateMute.mock.calls[0][1]).not.toHaveProperty("starts_at");
  });

  it("shows the API's error", async () => {
    spendAnomalyService.createMute.mockRejectedValue({ response: { data: { errors: [{ detail: "invalid spend anomaly mute: starts_at is in the past" }] } } });
    await openTab();
    await userEvent.click(await screen.findByRole("button", { name: "Mute a scope" }));
    const dialog = await screen.findByRole("dialog", { name: "Mute a scope" });
    await userEvent.click(within(dialog).getByLabelText("Scope"));
    await userEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Organization" }));
    await userEvent.type(within(dialog).getByLabelText("Ends"), "2099-01-02T10:00");
    await userEvent.type(within(dialog).getByLabelText(/Reason/), "freeze");
    await userEvent.click(within(dialog).getByRole("button", { name: "Mute" }));
    expect(await within(dialog).findByText(/starts_at is in the past/)).toBeInTheDocument();
    expect(spendAnomalyService.createMute).toHaveBeenCalledWith(expect.objectContaining({ scope_type: "org", scope_id: 0 }));
  });
});

describe("settings tab", () => {
  it("shows the floors in effect and saves an override", async () => {
    spendAnomalyService.putSettings.mockResolvedValue(settings({ floor_overrides: { USD: { hourly: 25, daily: null } } }));
    renderPage("/admin/spend-anomalies?tab=settings");
    expect(await screen.findByText("$5.00")).toBeInTheDocument();
    expect(screen.getByText("$50.00")).toBeInTheDocument();

    await userEvent.type(screen.getByLabelText("USD hourly override"), "25");
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() =>
      expect(spendAnomalyService.putSettings).toHaveBeenCalledWith({
        enabled: true,
        sensitivity: "medium",
        floor_overrides: { USD: { hourly: 25, daily: null } },
      }),
    );
    expect(await screen.findByText("Settings saved.")).toBeInTheDocument();
  });

  it.each([
    ["hourly", { hourly: 2.5 }, { hourly: 2.5, daily: 17.89 }, "$2.50 (override)", "$17.89"],
    ["daily", { daily: 40 }, { hourly: 1.79, daily: 40 }, "$40.00 (override)", "$1.79"],
  ])("marks only the %s floor in effect as an override (.132)", async (_, overrides, inEffect, overridden, scaled) => {
    spendAnomalyService.getSettings.mockResolvedValue(
      settings({ floor_overrides: { USD: overrides }, floors_in_effect: { USD: { ...inEffect, source: "override" } } }),
    );
    renderPage("/admin/spend-anomalies?tab=settings");
    expect(await screen.findByText(overridden)).toBeInTheDocument();
    expect(screen.getByText(scaled)).toBeInTheDocument();
    expect(screen.queryByText(`${scaled} (override)`)).not.toBeInTheDocument();
  });

  it("clears an override, switches detection off and changes the sensitivity", async () => {
    spendAnomalyService.getSettings.mockResolvedValue(settings({ floor_overrides: { USD: { hourly: 25, daily: null } } }));
    spendAnomalyService.putSettings.mockResolvedValue(settings());
    renderPage("/admin/spend-anomalies?tab=settings");
    const hourly = await screen.findByLabelText("USD hourly override");
    expect(hourly).toHaveValue("25");
    await userEvent.clear(hourly);
    await userEvent.click(screen.getByLabelText("Detect spend anomalies"));
    await userEvent.click(screen.getByLabelText("Sensitivity"));
    await userEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "High" }));
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() =>
      expect(spendAnomalyService.putSettings).toHaveBeenCalledWith({
        enabled: false,
        sensitivity: "high",
        floor_overrides: { USD: { hourly: null, daily: null } },
      }),
    );
  });

  it("rejects an override that is not above 0", async () => {
    renderPage("/admin/spend-anomalies?tab=settings");
    await userEvent.type(await screen.findByLabelText("USD daily override"), "0");
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    expect(screen.getByText("Enter an amount above 0, or leave it empty.")).toBeInTheDocument();
    expect(spendAnomalyService.putSettings).not.toHaveBeenCalled();
  });

  it("adds a currency", async () => {
    spendAnomalyService.putSettings.mockResolvedValue(settings());
    renderPage("/admin/spend-anomalies?tab=settings");
    await userEvent.type(await screen.findByLabelText("Add a currency"), "eur");
    await userEvent.click(screen.getByRole("button", { name: "Add" }));
    await userEvent.type(screen.getByLabelText("EUR daily override"), "40");
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() =>
      expect(spendAnomalyService.putSettings).toHaveBeenCalledWith(
        expect.objectContaining({ floor_overrides: { EUR: { hourly: null, daily: 40 }, USD: { hourly: null, daily: null } } }),
      ),
    );
  });

  it("says when the settings cannot be loaded, and retries", async () => {
    spendAnomalyService.getSettings.mockRejectedValueOnce({ response: { status: 500 } });
    renderPage("/admin/spend-anomalies?tab=settings");
    expect(await screen.findByText("Could not load the settings.")).toBeInTheDocument();
    expect(screen.queryByRole("progressbar")).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByLabelText("USD hourly override")).toBeInTheDocument();
  });

  it("is read-only without spend-anomalies:write", async () => {
    mockGranted = (p) => p === "spend-anomalies:read";
    renderPage("/admin/spend-anomalies?tab=settings");
    expect(await screen.findByLabelText("USD hourly override")).toBeDisabled();
    expect(screen.queryByRole("button", { name: "Save settings" })).not.toBeInTheDocument();
  });
});
