import React from "react";
import { render, screen, fireEvent, waitFor, within, act } from "@testing-library/react";
import "@testing-library/jest-dom";
import { MemoryRouter } from "react-router-dom";
import { ThemeProvider } from "@mui/material/styles";
import theme from "../theme";
import apiClient from "../utils/apiClient";
import { useUnsavedChangesGuard } from "../../components/unsaved-changes";
import RetentionSettings from "./RetentionSettings";

jest.mock("../../components/unsaved-changes", () => ({ useUnsavedChangesGuard: jest.fn() }));
jest.mock("../utils/apiClient", () => ({ get: jest.fn(), put: jest.fn() }));

const SEEN = "2026-12-01T10:11:12.123456Z";

const dataset = (name, over = {}) => ({
  dataset: name,
  retention_days: null,
  days_in_effect: null,
  confirm_below_days: null,
  minimum_days: 36,
  minimum_set_by: ["performance rollups"],
  warnings: [
    { consumer: "log export", below_days: 0, message: "Log exports leave out removed logs." },
    { consumer: "agent last seen", below_days: 91, message: "Last seen covers 90 days." },
  ],
  confirmed_at: null,
  last_runs: [],
  updated_at: null,
  updated_by: null,
  updated_by_name: "",
  ...over,
});
const kept = (days, over = {}) => ({
  retention_days: days,
  days_in_effect: days,
  confirm_below_days: days,
  updated_at: SEEN,
  updated_by_name: "Probe",
  ...over,
});
const IDLE = {
  state: "idle",
  step: "",
  dataset: "",
  daily_totals: null,
  reason: "",
  waiting_until: null,
  checked_at: "2026-12-31T10:00:00Z",
  replica: "studio-0",
};
const run = (over = {}) => ({
  id: 1,
  dataset: "llm_chat_records",
  cutoff: "2026-10-01T00:00:00Z",
  method: "batch",
  rows_removed: 1234,
  started_at: "2026-12-31T10:00:00Z",
  duration_ms: 1500,
  outcome: "done",
  error: "",
  ...over,
});
const previewOf = (over = {}) => ({
  days: 90,
  cutoff: "2026-10-03T00:00:00Z",
  oldest: "2025-02-03T04:05:06Z",
  records: 5000,
  more_records: false,
  up_to: false,
  warnings: [{ consumer: "log export", below_days: 0, message: "Log exports leave out removed logs." }],
  ...over,
});

let answers;

const renderPage = async ({ chats, logs, events, purge, runs = [], preview = previewOf() } = {}) => {
  answers = {
    "/retention-settings": {
      datasets: [
        dataset("llm_chat_records", chats),
        dataset("proxy_logs", logs),
        dataset("compliance_events", { minimum_days: 1, minimum_set_by: [], ...events }),
      ],
      purge: { ...IDLE, ...purge },
    },
    "/retention-runs": runs,
  };
  apiClient.get.mockImplementation((url, config) =>
    url === "/retention-settings/preview"
      ? preview instanceof Error
        ? Promise.reject(preview)
        : Promise.resolve({ data: { data: { ...preview, ...config.params } } })
      : Promise.resolve({ data: { data: answers[url] } }),
  );
  // The API answers with what it stored, and has it from then on.
  apiClient.put.mockImplementation((url, body) => {
    const datasets = answers["/retention-settings"].datasets;
    const i = datasets.findIndex((d) => url.endsWith(d.dataset));
    datasets[i] = { ...datasets[i], ...kept(body.retention_days), updated_at: "2026-12-31T00:00:00Z" };
    return Promise.resolve({ data: { data: datasets[i] } });
  });
  render(
    <ThemeProvider theme={theme}>
      <MemoryRouter>
        <RetentionSettings />
      </MemoryRouter>
    </ThemeProvider>,
  );
  await screen.findByRole("region", { name: "Proxy logs" });
};

// Also while a dialog is open, which hides the page behind it.
const copyOf = (value) => JSON.parse(JSON.stringify(value));
const section = (name) => within(screen.getByRole("region", { name, hidden: true }));
const enter = (name, days) => {
  fireEvent.click(section(name).getByLabelText("Delete after a number of days"));
  fireEvent.change(section(name).getByLabelText("Days to keep"), { target: { value: days } });
};
const saveButton = (name) => section(name).getByRole("button", { name: "Save", hidden: true });
const failure = (status, detail) =>
  Object.assign(new Error("refused"), { response: { status, data: { errors: [{ detail }] } } });

beforeEach(() => jest.clearAllMocks());

describe("RetentionSettings", () => {
  it("keeps everything until a period is set", async () => {
    await renderPage({ purge: { state: "off", checked_at: null, replica: "" } });
    for (const name of ["Chat records", "Proxy logs", "Compliance events"]) {
      expect(section(name).getByLabelText("Keep everything")).toBeChecked();
      expect(saveButton(name)).toBeDisabled();
    }
    expect(section("Status").getByText("No data set has a period, so nothing is deleted.")).toBeInTheDocument();
    expect(section("Last runs").getByText("Nothing was deleted yet.")).toBeInTheDocument();
  });

  it("takes the minimum from the service", async () => {
    await renderPage();
    enter("Proxy logs", "35");
    expect(section("Proxy logs").getByText(/at least 36, needed by: performance rollups/)).toBeInTheDocument();
    expect(saveButton("Proxy logs")).toBeDisabled();
    enter("Proxy logs", "36");
    expect(saveButton("Proxy logs")).toBeEnabled();
    enter("Proxy logs", "36.5");
    expect(saveButton("Proxy logs")).toBeDisabled();
    enter("Compliance events", "1");
    expect(saveButton("Compliance events")).toBeEnabled();
  });

  it("shows the warnings of the period", async () => {
    await renderPage();
    enter("Proxy logs", "90");
    expect(section("Proxy logs").getByText("Last seen covers 90 days.")).toBeInTheDocument();
    enter("Proxy logs", "91");
    expect(section("Proxy logs").queryByText("Last seen covers 90 days.")).not.toBeInTheDocument();
    expect(section("Proxy logs").getByText("Log exports leave out removed logs.")).toBeInTheDocument();
  });

  it("asks before the first period, with what it deletes", async () => {
    await renderPage();
    enter("Proxy logs", "90");
    fireEvent.click(saveButton("Proxy logs"));
    const dialog = await screen.findByRole("dialog");
    expect(apiClient.get).toHaveBeenCalledWith("/retention-settings/preview", { params: { dataset: "proxy_logs", days: 90 } });
    expect(dialog).toHaveTextContent("Delete proxy logs after 90 days?");
    expect(dialog).toHaveTextContent("This deletes 5,000 records. Deleted records can't be restored.");
    expect(dialog).toHaveTextContent("from before 2026-10-03 (UTC). The oldest is from 2025-02-03. All of them are kept now.");
    expect(dialog).toHaveTextContent("It can start within about 10 minutes, or later if something is still waiting: this page shows why.");
    expect(dialog).toHaveTextContent("Log exports leave out removed logs.");
    expect(dialog).not.toHaveTextContent("daily totals");
    expect(apiClient.put).not.toHaveBeenCalled();

    fireEvent.click(within(dialog).getByRole("button", { name: "Save and delete" }));
    await waitFor(() => expect(section("Proxy logs").getByText("Saved.")).toBeInTheDocument());
    expect(apiClient.put).toHaveBeenCalledWith("/retention-settings/proxy_logs", { retention_days: 90, updated_at: null, confirm: true });
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(section("Proxy logs").getByLabelText("Days to keep")).toHaveValue(90);
  });

  it("saves nothing when it is cancelled", async () => {
    await renderPage({ logs: kept(120) });
    enter("Proxy logs", "90");
    fireEvent.click(saveButton("Proxy logs"));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("Now it is 120 days.");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(apiClient.put).not.toHaveBeenCalled();
  });

  it("saves nothing when the dialog is closed with Escape or a click beside it", async () => {
    await renderPage();
    const closings = [
      (dialog) => fireEvent.keyDown(dialog, { key: "Escape" }),
      (dialog) => {
        const beside = dialog.closest(".MuiDialog-container");
        fireEvent.mouseDown(beside);
        fireEvent.click(beside);
      },
    ];
    for (const close of closings) {
      enter("Proxy logs", "90");
      fireEvent.click(saveButton("Proxy logs"));
      close(await screen.findByRole("dialog"));
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    }
    expect(apiClient.put).not.toHaveBeenCalled();
  });

  it("saves once, and can't be closed while it saves", async () => {
    await renderPage();
    enter("Proxy logs", "90");
    fireEvent.click(saveButton("Proxy logs"));
    const dialog = await screen.findByRole("dialog");
    const answer = apiClient.put.getMockImplementation();
    let finish;
    apiClient.put.mockImplementation((...args) => new Promise((resolve) => (finish = () => resolve(answer(...args)))));
    const button = within(dialog).getByRole("button", { name: "Save and delete" });
    fireEvent.click(button);
    expect(button).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    await act(async () => finish());
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(apiClient.put).toHaveBeenCalledTimes(1);
  });

  it.each([
    [{ records: 1000000, more_records: true }, "This deletes more than 1,000,000 records."],
    [{ records: 1000000, more_records: true, up_to: true }, "More than 1,000,000 records are that old, and are deleted."],
    [{ up_to: true }, "This deletes up to 5,000 records."],
    [{ records: 1 }, "This deletes 1 record."],
    [{ records: 0, oldest: null }, "No chat records are that old now, so nothing is deleted yet."],
    [{ records: null, oldest: null }, "it isn't known how many chat records this deletes."],
    [{ oldest: null }, "This deletes 5,000 records."], // SQLite: no time left for the date
  ])("says how many: %j", async (over, text) => {
    await renderPage({ preview: previewOf(over) });
    enter("Chat records", "90");
    fireEvent.click(saveButton("Chat records"));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent(text);
    const canStay = "Some of them can stay for now: those of a day whose daily total has to be repaired first.";
    if (over.up_to) expect(dialog).toHaveTextContent(canStay);
    else expect(dialog).not.toHaveTextContent(canStay);
    if (over.oldest === null) expect(dialog).not.toHaveTextContent("The oldest");
    expect(dialog).toHaveTextContent(
      "Chat records are first added up into daily totals, so their deletion can start later than that of other records. With a lot of history, removing everything can take many hours.",
    );
  });

  it("says when the deletion can't start", async () => {
    await renderPage({ purge: { state: "waiting", reason: "A replica runs an older version.", waiting_until: "2027-01-02T03:04:00Z" } });
    expect(section("Status").getByText(/Nothing is deleted for now: A replica runs an older version\. It goes on by itself after 2027-01-02 03:04 UTC\./)).toBeInTheDocument();
    enter("Proxy logs", "90");
    fireEvent.click(saveButton("Proxy logs"));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("It can't start now: A replica runs an older version (until 2027-01-02 03:04 UTC).");
    expect(dialog).not.toHaveTextContent("10 minutes");
  });

  it.each([
    [{ state: "failed", reason: "no space." }, "The last check failed, and nothing is deleted until one succeeds: no space."],
    [{ state: "overdue" }, "No replica has reported a check lately. Nothing is deleted until one does."],
  ])("says what the deletion depends on: %j", async (purge, text) => {
    await renderPage({ purge });
    enter("Proxy logs", "90");
    fireEvent.click(saveButton("Proxy logs"));
    expect(await screen.findByRole("dialog")).toHaveTextContent(text);
  });

  it("saves a longer period, and keeping everything, without asking", async () => {
    await renderPage({ logs: kept(90) });
    enter("Proxy logs", "120");
    fireEvent.click(saveButton("Proxy logs"));
    await waitFor(() => expect(section("Proxy logs").getByText("Saved.")).toBeInTheDocument());
    expect(apiClient.put).toHaveBeenLastCalledWith("/retention-settings/proxy_logs", { retention_days: 120, updated_at: SEEN, confirm: false });
    fireEvent.click(section("Proxy logs").getByLabelText("Keep everything"));
    expect(section("Proxy logs").getByText(/Once saved, no more proxy logs expire/)).toBeInTheDocument();
    fireEvent.click(saveButton("Proxy logs"));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenLastCalledWith("/retention-settings/proxy_logs", {
        retention_days: null,
        updated_at: "2026-12-31T00:00:00Z",
        confirm: false,
      }),
    );
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("asks for a consent of its own for compliance events, also for a longer period", async () => {
    await renderPage({ events: kept(30, { confirm_below_days: null }) });
    enter("Compliance events", "60");
    fireEvent.click(saveButton("Compliance events"));
    const dialog = await screen.findByRole("dialog");
    const button = within(dialog).getByRole("button", { name: "Save and delete" });
    expect(button).toBeDisabled();
    fireEvent.click(within(dialog).getByRole("checkbox"));
    fireEvent.click(button);
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/retention-settings/compliance_events", { retention_days: 60, updated_at: SEEN, confirm: true }),
    );
  });

  it("asks when the server doesn't say which periods need it", async () => {
    await renderPage({ logs: kept(90, { confirm_below_days: undefined }) });
    enter("Proxy logs", "120");
    fireEvent.click(saveButton("Proxy logs"));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();
  });

  it("saves nothing when it can't say what would be deleted", async () => {
    await renderPage({ preview: failure(500, "the request could not be completed") });
    enter("Proxy logs", "90");
    fireEvent.click(saveButton("Proxy logs"));
    await waitFor(() => expect(section("Proxy logs").getByText("the request could not be completed")).toBeInTheDocument());
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();
  });

  it("shows the current period when another administrator was first", async () => {
    await renderPage({ logs: kept(120) });
    enter("Proxy logs", "90");
    fireEvent.click(saveButton("Proxy logs"));
    const dialog = await screen.findByRole("dialog");
    apiClient.put.mockRejectedValueOnce(failure(409, "changed"));
    answers["/retention-settings"].datasets[1] = dataset("proxy_logs", kept(200, { updated_at: "2026-12-30T00:00:00Z" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save and delete" }));
    await waitFor(() => expect(section("Proxy logs").getByText(/another administrator has changed this period/)).toBeInTheDocument());
    await waitFor(() => expect(section("Proxy logs").getByLabelText("Days to keep")).toHaveValue(200));
  });

  it.each([
    ["the server says so", failure(500, "The setting was saved and is in effect, but it could not be read back."), /The setting was saved and is in effect/, 90],
    ["there is no answer", new Error("Network Error"), /There was no answer, so the period may have been saved/, 120],
  ])("shows the stored period when saving fails halfway: %s", async (_, error, text, stored) => {
    await renderPage({ logs: kept(120) });
    enter("Proxy logs", "90");
    fireEvent.click(saveButton("Proxy logs"));
    const dialog = await screen.findByRole("dialog");
    apiClient.put.mockRejectedValueOnce(error);
    if (stored === 90) answers["/retention-settings"].datasets[1] = dataset("proxy_logs", kept(90, { updated_at: "2026-12-31T00:00:00Z" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save and delete" }));
    await waitFor(() => expect(section("Proxy logs").getByText(text)).toBeInTheDocument());
    await waitFor(() => expect(section("Proxy logs").getByLabelText("Days to keep")).toHaveValue(stored));
    expect(saveButton("Proxy logs")).toBeDisabled();
  });

  it("doesn't claim to show the stored period when it can't be loaded after a conflict", async () => {
    await renderPage({ logs: kept(90) });
    enter("Proxy logs", "120");
    apiClient.put.mockRejectedValueOnce(failure(409, "changed"));
    apiClient.get.mockRejectedValue(new Error("Network Error"));
    fireEvent.click(saveButton("Proxy logs"));
    await waitFor(() =>
      expect(section("Proxy logs").getByText(/Nothing was saved: .* The stored period could not be loaded/)).toBeInTheDocument(),
    );
    expect(section("Proxy logs").getByLabelText("Days to keep")).toHaveValue(120);
  });

  it("keeps what was typed for one data set when another is saved", async () => {
    await renderPage({ logs: kept(90), chats: kept(90) });
    enter("Proxy logs", "120");
    fireEvent.click(saveButton("Proxy logs"));
    await waitFor(() => expect(section("Proxy logs").getByText("Saved.")).toBeInTheDocument());
    enter("Proxy logs", "150");
    enter("Chat records", "120");
    fireEvent.click(saveButton("Chat records"));
    await waitFor(() => expect(section("Chat records").getByText("Saved.")).toBeInTheDocument());
    expect(section("Proxy logs").getByLabelText("Days to keep")).toHaveValue(150);
  });

  it("ignores an older answer that comes last", async () => {
    await renderPage({ logs: kept(90) });
    const before = copyOf(answers);
    const answer = apiClient.get.getMockImplementation();
    const late = [];
    apiClient.get.mockImplementation((url) => new Promise((resolve) => late.push(() => resolve({ data: { data: before[url] } }))));
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    expect(late).toHaveLength(2);
    apiClient.get.mockImplementation(answer);
    enter("Proxy logs", "120");
    fireEvent.click(saveButton("Proxy logs"));
    await waitFor(() => expect(section("Proxy logs").getByText("Saved.")).toBeInTheDocument());
    await act(async () => late.forEach((resolve) => resolve()));
    expect(section("Proxy logs").getByLabelText("Days to keep")).toHaveValue(120);
  });

  it("shows what the server refuses", async () => {
    await renderPage({ logs: kept(90) });
    enter("Proxy logs", "99999");
    apiClient.put.mockRejectedValueOnce(failure(400, "retention_days must be at most 36500"));
    fireEvent.click(saveButton("Proxy logs"));
    await waitFor(() => expect(section("Proxy logs").getByText("retention_days must be at most 36500")).toBeInTheDocument());
    expect(section("Proxy logs").getByLabelText("Days to keep")).toHaveValue(99999);
  });

  it("marks a failed deletion although the purge is idle and a later run was fine", async () => {
    const failed = run({ outcome: "failed", error: "expired chat records that were not deleted: 7" });
    const late = run({ id: 2, method: "late", started_at: "2026-12-31T11:00:00Z" });
    await renderPage({ chats: kept(90, { last_runs: [late, failed] }), runs: [late, failed] });
    expect(section("Status").getByText("The last run failed for: Chat records. See below.")).toBeInTheDocument();
    const alert = section("Chat records").getByRole("alert");
    expect(alert).toHaveTextContent("Deletion, 2026-12-31 10:00 UTC: 1,234 records removed, from before 2026-10-01. Failed.");
    expect(alert).toHaveTextContent("expired chat records that were not deleted: 7");
    expect(alert).toHaveTextContent("Each check tries again.");
    expect(section("Chat records").getByText(/Adding late records to daily totals, 2026-12-31 11:00 UTC/)).toBeInTheDocument();
    expect(section("Last runs").getByText("Failed: expired chat records that were not deleted: 7")).toBeInTheDocument();
  });

  it("doesn't say that a failed deletion is tried again once everything is kept", async () => {
    const late = run({ id: 2, method: "late", outcome: "failed", error: "still tried" });
    await renderPage({ logs: { last_runs: [run({ dataset: "proxy_logs", outcome: "failed", error: "old" })] }, chats: { last_runs: [late] } });
    expect(section("Proxy logs").getByRole("alert")).toHaveTextContent("Everything is kept now, so this isn't tried again.");
    expect(section("Chat records").getByRole("alert")).toHaveTextContent("Each check tries again.");
    expect(section("Status").getByText("The last run failed for: Chat records. See below.")).toBeInTheDocument();
  });

  it("warns before a typed period is lost", async () => {
    await renderPage();
    expect(useUnsavedChangesGuard).not.toHaveBeenCalledWith(true);
    enter("Proxy logs", "90");
    expect(useUnsavedChangesGuard).toHaveBeenCalledWith(true);
  });

  it("says when the last runs can't be loaded", async () => {
    await renderPage();
    apiClient.get.mockImplementation((url) =>
      url === "/retention-runs" ? Promise.reject(failure(500, "no runs")) : Promise.resolve({ data: { data: answers[url] } }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    expect(await screen.findByText("no runs")).toBeInTheDocument();
    expect(section("Last runs").queryByText("Nothing was deleted yet.")).not.toBeInTheDocument();
  });

  it.each([
    [{ state: "pending" }, "The next check is within about 10 minutes."],
    [{ state: "overdue" }, /No replica has reported a check for more than 30 minutes/],
    [{ state: "running", step: "summarising", dataset: "llm_chat_records" }, /preparing daily totals/],
    [{ state: "running", step: "deleting", dataset: "proxy_logs" }, "Running: deleting proxy logs."],
    [{ state: "failed", reason: "no space" }, "The last check failed: no space"],
    [{ state: "off", reason: "no space" }, /Adding late chat records to their daily totals is held up: no space/],
  ])("says what the purge does: %j", async (purge, text) => {
    await renderPage({ purge });
    expect(section("Status").getByText(text)).toBeInTheDocument();
  });

  it("shows how far the daily totals are, and a minimum that has risen", async () => {
    await renderPage({ chats: kept(36, { days_in_effect: 50 }), purge: { daily_totals: { days_done: 12, days_left: 300 } } });
    expect(section("Status").getByText("Daily totals of chat records: 12 days done, at most 300 days left.")).toBeInTheDocument();
    expect(section("Status").getByText("Last report: 2026-12-31 10:00 UTC, from studio-0")).toBeInTheDocument();
    expect(section("Chat records").getByText(/so chat records are kept for 50 days/)).toBeInTheDocument();
  });

  it("says when the settings can't be loaded", async () => {
    apiClient.get.mockRejectedValue(failure(500, "the request could not be completed"));
    render(
      <ThemeProvider theme={theme}>
        <RetentionSettings />
      </ThemeProvider>,
    );
    expect(await screen.findByText("the request could not be completed")).toBeInTheDocument();
  });
});
