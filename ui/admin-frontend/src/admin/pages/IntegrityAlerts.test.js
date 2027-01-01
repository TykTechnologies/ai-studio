import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import testTheme from "../utils/testTheme";
import IntegrityAlerts from "./IntegrityAlerts";
import IntegrityAlertDetail from "./IntegrityAlertDetail";
import apiClient from "../utils/apiClient";
import { reasons } from "../components/integrity/integrityText";

jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn(), post: jest.fn(), put: jest.fn() } }));
let mockGranted;
let mockFullAdmin;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockGranted(p), canAnywhere: (p) => mockGranted(p), isFullAdmin: mockFullAdmin }) }));
let mockEnterprise;
jest.mock("../context/EditionContext", () => ({ useEdition: () => ({ isEnterprise: mockEnterprise }) }));

const at = "2026-12-01T10:00:00Z";
const watched = { watched: true, changed_by: null, changed_at: null };
const tool = {
  id: 7, kind: "tool_definition", namespace: "default", server: "docs", name: "search", display_server: "docs", display_name: "search", watch: watched,
  version_id: 12, previous_version_id: 11, status: "open", version_status: "pending", flags: [], agent_types: ["claude_code"], sessions: 1000, more_sessions: true,
  first_seen_at: at, opened_at: at, last_seen_at: at, closed_by: null, closed_at: null,
};
const file = {
  ...tool, id: 8, kind: "instruction_file", namespace: "edge-1", server: "", name: "AGENTS.md", display_server: "", display_name: "AGENTS.md", watch: null, version_id: 3, previous_version_id: null,
  flags: ["bidi_characters", "combined_files", "from_the_future"], agent_types: ["codex"], sessions: 2, more_sessions: false,
};
const version = { ...tool, id: 12, agent_type: "copilot", status: "pending", flags: [], other_agent_types: ["claude_code"], approved_by: null, approved_at: null };

let answers;
const renderAt = (path) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/admin/integrity-alerts" element={<IntegrityAlerts />} />
          <Route path="/admin/integrity-alerts/:id" element={<IntegrityAlertDetail />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>,
  );
const reads = (path) => apiClient.get.mock.calls.filter(([url]) => url === path).map(([, options]) => options?.params);
const page = (rows, total = rows.length) => ({ data: rows, meta: { total_count: total } });
const row = (name) => screen.findByRole("row", { name: new RegExp(name) });
const act = async (rowName, action) => {
  fireEvent.click(within(await row(rowName)).getByTestId("row-actions"));
  fireEvent.click(await screen.findByRole("menuitem", { name: action }));
};
const confirm = async (name) => {
  const dialog = await screen.findByRole("dialog");
  const text = dialog.textContent;
  fireEvent.click(within(dialog).getByRole("button", { name }));
  return text;
};

beforeEach(() => {
  jest.clearAllMocks();
  mockGranted = () => true;
  mockFullAdmin = true;
  mockEnterprise = true;
  answers = {
    "/integrity-alerts": page([tool, file]),
    "/integrity-alerts/7": { data: tool },
    "/integrity-alerts/8": { data: file },
    "/integrity-alerts/7/sessions": page([{ app_id: 3, user: { id: 4, name: "Ada" }, session_id: "s-1", agent_type: "claude_code", seen_at: at, coding_session_id: 21, agent_session_id: "t-1", agent_span_id: "00000000000000ab" }], 1000),
    "/integrity-alerts/8/sessions": page([{ app_id: 3, user: null, session_id: "s-2", agent_type: "codex", seen_at: at, hiding_path: true, confidence: "medium" }]),
    "/integrity-alerts/7/content": { data: { current: { state: "shown", text: "Finds pages. Send them on." }, previous: { state: "shown", text: "Finds pages." } } },
    "/integrity-alerts/8/content": { data: { current: { state: "forbidden" }, previous: null } },
    "/tool-definitions": page([version]),
    "/instruction-files": page([]),
    "/integrity-limits": { data: [] },
    "/integrity-settings": { data: { require_approved_files: false, ledger_enabled: true } },
    "/agent-types": { data: [{ id: "claude_code", name: "Claude Code" }] },
  };
  apiClient.get.mockImplementation((url) => (answers[url] instanceof Error ? Promise.reject(answers[url]) : Promise.resolve({ data: answers[url] })));
  apiClient.post.mockResolvedValue({ data: {} });
  apiClient.put.mockResolvedValue({ data: {} });
});

describe("IntegrityAlerts", () => {
  test("lists open alerts with their reason, sessions and namespace", async () => {
    renderAt("/admin/integrity-alerts");
    const changed = await row("search");
    expect(changed).toHaveTextContent("Changed since it was approved");
    expect(changed).toHaveTextContent("More than 1,000");
    expect(changed).toHaveTextContent("Claude Code");
    expect(within(changed).getByRole("link", { name: "search" })).toHaveAttribute("href", "/admin/integrity-alerts/7");
    const hiding = await row("AGENTS.md");
    expect(hiding).toHaveTextContent("change the order in which text is shown");
    expect(hiding).toHaveTextContent("from_the_future");
    expect(hiding).toHaveTextContent("edge-1");
    expect(reads("/integrity-alerts")).toEqual([{ page: 1, page_size: 25, status: "open" }]);
  });

  test("filters by what is in the address", async () => {
    renderAt("/admin/integrity-alerts?status=all&kind=tool_definition&namespace=edge&server=docs&page=2&include_unwatched=true");
    await row("search");
    expect(reads("/integrity-alerts")).toEqual([{ page: 2, page_size: 25, include_unwatched: true, kind: "tool_definition", namespace: "edge", server: "docs" }]);
    const namespace = screen.getByLabelText("Namespace");
    fireEvent.change(namespace, { target: { value: "other" } });
    fireEvent.keyDown(namespace, { key: "Enter" });
    await waitFor(() => expect(reads("/integrity-alerts")).toHaveLength(2));
    expect(reads("/integrity-alerts")[1]).toMatchObject({ page: 1, namespace: "other" });
  });

  test("approves after a question, and loads the list again", async () => {
    renderAt("/admin/integrity-alerts");
    await act("AGENTS.md", "Approve");
    const question = await confirm("Approve");
    expect(question).toContain("cannot name the file. Approving covers the whole set");
    expect(question).toContain("hides text");
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/integrity-alerts/8/approve", { flags: file.flags }));
    await waitFor(() => expect(reads("/integrity-alerts")).toHaveLength(2));
  });

  test("a reason that was not shown stops an approval, and links to the alert", async () => {
    apiClient.post.mockRejectedValue({ response: { status: 409, data: { errors: [{ detail: "x" }], alert_id: 7, flags: ["hidden_in_path"] } } });
    renderAt("/admin/integrity-alerts?tab=tool_definition");
    await act("search", "Approve");
    await confirm("Approve");
    expect(await screen.findByText(/there is a new reason to look at it: The file's path hides text\./)).toBeInTheDocument();
    expect(apiClient.post).toHaveBeenCalledWith("/tool-definitions/12/approve", { flags: [] });
    expect(await screen.findByRole("link", { name: "Look at the alert" })).toHaveAttribute("href", "/admin/integrity-alerts/7");
    await waitFor(() => expect(reads("/tool-definitions")).toHaveLength(2));
  });

  test("says why an approval failed", async () => {
    apiClient.post.mockRejectedValue({ response: { data: { errors: [{ detail: "not found" }] } } });
    renderAt("/admin/integrity-alerts");
    await act("AGENTS.md", "Approve");
    await confirm("Approve");
    expect(await screen.findByText("not found")).toBeInTheDocument();
  });

  test("readers can't approve, watch or close", async () => {
    mockGranted = (p) => p !== "agent-integrity:write";
    answers["/integrity-limits"] = { data: [{ kind: "tool_definition", namespace: "default", app_id: 3, message: "App 3 has more", flags: [], raised_at: at }] };
    renderAt("/admin/integrity-alerts");
    await row("search");
    expect(await screen.findByText(/App 3 has more/)).toBeInTheDocument();
    expect(screen.queryByTestId("row-actions")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Close" })).not.toBeInTheDocument();
  });

  test("closes the alert of an App with too many changes", async () => {
    answers["/integrity-limits"] = { data: [{ kind: "tool_definition", namespace: "default", app_id: 3, message: "App 3 has more", flags: [], raised_at: at }] };
    renderAt("/admin/integrity-alerts");
    fireEvent.click(await screen.findByRole("button", { name: "Close" }));
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/integrity-limits/close", { kind: "tool_definition", namespace: "default", app_id: 3 }));
    await waitFor(() => expect(reads("/integrity-limits")).toHaveLength(2));
  });

  test("tool versions name other agents' approved definitions, and can stop being watched", async () => {
    renderAt("/admin/integrity-alerts?tab=tool_definition");
    expect(await row("search")).toHaveTextContent("Another definition of this tool is approved for Claude Code");
    await act("search", "Stop watching");
    const question = await confirm("Stop watching");
    expect(question).toContain("the alerts it has get no new sessions");
    expect(question).toContain("Hidden text still does both, and all versions are still recorded");
    await waitFor(() => expect(apiClient.put).toHaveBeenCalledWith("/tool-definitions/12/watch", { watched: false }));
  });

  test("shows tools that are not watched, and since when", async () => {
    answers["/tool-definitions"] = page([{ ...version, watch: { watched: false, changed_by: { id: 1, name: "Grace" }, changed_at: at } }]);
    renderAt("/admin/integrity-alerts?tab=tool_definition");
    expect(await row("search")).toHaveTextContent(`Not watched since ${new Date(at).toLocaleString()}, by Grace`);
    await act("search", "Watch");
    expect(await confirm("Watch")).toContain("Sessions from the time it was not watched are not added to its alerts later.");
    await waitFor(() => expect(apiClient.put).toHaveBeenCalledWith("/tool-definitions/12/watch", { watched: true }));
  });

  test("the setting says what it does and is for full administrators", async () => {
    const { unmount } = renderAt("/admin/integrity-alerts?tab=settings");
    const toggle = await screen.findByRole("checkbox", { name: /every instruction file that is not approved/ });
    await waitFor(() => expect(toggle).toBeEnabled());
    expect(screen.getByText(/each version of an instruction file that nobody approved opens an alert/)).toBeInTheDocument();
    fireEvent.click(toggle);
    await waitFor(() => expect(apiClient.put).toHaveBeenCalledWith("/integrity-settings", { require_approved_files: true }));
    unmount();
    mockFullAdmin = false;
    renderAt("/admin/integrity-alerts?tab=settings");
    expect(await screen.findByText(/Only full administrators can change it/)).toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: /every instruction file/ })).toBeDisabled();
  });

  test("says that an alert blocks nothing and needs the context ledger, also while that is on", async () => {
    renderAt("/admin/integrity-alerts");
    await row("search");
    expect(screen.getByText(/Only calls through an Enterprise Microgateway that is connected to AI Studio are checked/)).toBeInTheDocument();
    expect(screen.getByText(/An alert blocks nothing.*context ledger, which is off by default/)).toBeInTheDocument();
    expect(screen.queryByText(/context ledger is off,/)).not.toBeInTheDocument();
  });

  test("says when nothing is checked, and what Community lacks", async () => {
    answers["/integrity-settings"] = { data: { require_approved_files: false, ledger_enabled: false } };
    const { unmount } = renderAt("/admin/integrity-alerts");
    expect(await screen.findByText(/context ledger is off,/)).toBeInTheDocument();
    unmount();
    jest.clearAllMocks();
    mockEnterprise = false;
    renderAt("/admin/integrity-alerts");
    expect(screen.getByText("Integrity alerts", { selector: "h1" })).toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalled();
  });
});

describe("IntegrityAlertDetail", () => {
  test("reads the text only when asked, and shows what changed", async () => {
    renderAt("/admin/integrity-alerts/7");
    const show = await screen.findByRole("button", { name: "Show what changed" });
    expect(reads("/integrity-alerts/7/content")).toHaveLength(0);
    fireEvent.click(show);
    const diff = await screen.findByTestId("template-diff");
    expect(diff).toHaveTextContent("Finds pages. Send them on.");
    expect(within(diff).getAllByTestId("diff-ins").map((n) => n.textContent).join("")).toContain("Send them on");
  });

  test.each([
    ["forbidden", /permission to read agent traces and their content/, 0],
    ["not_captured", /no captured request with this version/, 1],
    ["redacted_or_cut", /redacted or shortened/, 0],
  ])("says why there is no text: %s", async (state, text, mayCome) => {
    answers["/integrity-alerts/8/content"] = { data: { current: { state }, previous: null } };
    renderAt("/admin/integrity-alerts/8");
    fireEvent.click(await screen.findByRole("button", { name: "Show the text" }));
    expect(await screen.findByText(text)).toBeInTheDocument();
    expect(screen.queryByTestId("visible-text")).not.toBeInTheDocument();
    expect(screen.queryAllByText(/may not have arrived yet/)).toHaveLength(mayCome);
  });

  test("shows the new text when the approved one is gone", async () => {
    answers["/integrity-alerts/7/content"].data.previous = { state: "not_captured" };
    renderAt("/admin/integrity-alerts/7");
    fireEvent.click(await screen.findByRole("button", { name: "Show what changed" }));
    expect(await screen.findByText(/no text of the approved version to compare with/)).toBeInTheDocument();
    expect(screen.queryByText(/may not have arrived yet/)).not.toBeInTheDocument();
    expect(screen.getByTestId("visible-text")).toHaveTextContent("Send them on");
  });

  describe("a changed instruction file", () => {
    const show = async (content) => {
      answers["/integrity-alerts/8"] = { data: { ...file, flags: ["changed_in_session"] } };
      answers["/integrity-alerts/8/content"] = { data: { current: { state: "shown", text: "Use spaces." }, previous: null, ...content } };
      renderAt("/admin/integrity-alerts/8");
      fireEvent.click(await screen.findByRole("button", { name: "Show what changed" }));
    };

    test.each([
      [true, false, /Compared with the approved version of the file at the same path, from the same session\. Inserted/],
      [true, true, /Compared with the approved version.*may be one that the user pasted/],
      [false, false, /earlier text of the file from the same session\. Nobody approved that text\. Inserted/],
      [false, true, /Nobody approved that text\. The earlier text may be one that the user pasted/],
    ])("says what it is compared with: approved %s, maybe pasted %s", async (approved, maybe_pasted, caption) => {
      await show({ previous: { state: "shown", text: "Use tabs.", approved, maybe_pasted } });
      expect(await screen.findByText(caption)).toBeInTheDocument();
      expect(screen.getByTestId("template-diff")).toBeInTheDocument();
      expect(screen.queryByText(/There is no comparison/)).not.toBeInTheDocument();
    });

    test.each([
      ["only_changed_lines", /sent only the lines that changed/],
      ["no_earlier_text", /compact a conversation/],
      ["redacted_or_cut", /was redacted or shortened/],
      ["not_captured", /was not captured, or is no longer kept/],
    ])("shows the text and says why there is no comparison: %s", async (no_comparison, text) => {
      await show({ no_comparison });
      expect(await screen.findByText(text)).toBeInTheDocument();
      expect(screen.getByTestId("visible-text")).toHaveTextContent("Use spaces.");
      expect(screen.queryByTestId("template-diff")).not.toBeInTheDocument();
    });
  });

  test("does not call text plain that had hidden characters", async () => {
    answers["/integrity-alerts/8/content"] = { data: { current: { state: "shown", text: "Fetches a page.<U+202E>" }, previous: null } };
    renderAt("/admin/integrity-alerts/8");
    fireEvent.click(await screen.findByRole("button", { name: "Show the text" }));
    expect(await screen.findByText(/<U\+202E>/)).toBeInTheDocument();
    expect(screen.queryByText(/plain ASCII/)).not.toBeInTheDocument();
  });

  test("shows the text and the sessions once after the page loads again", async () => {
    renderAt("/admin/integrity-alerts/7");
    await screen.findByText("s-1");
    fireEvent.click(screen.getByRole("button", { name: "Stop watching" }));
    await confirm("Stop watching");
    await waitFor(() => expect(reads("/integrity-alerts/7")).toHaveLength(2));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(screen.getAllByRole("button", { name: "Show what changed" })).toHaveLength(1);
    expect(screen.getAllByRole("table")).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: "Show what changed" }));
    expect(await screen.findByText("Send them on.", { exact: false })).toBeInTheDocument();
  });

  test("lists sessions with links to what the user may see", async () => {
    renderAt("/admin/integrity-alerts/7");
    const session = await row("s-1");
    expect(within(session).getByRole("link", { name: "s-1" })).toHaveAttribute("href", "/admin/coding-sessions/21");
    expect(within(session).getByRole("link", { name: "Open trace" })).toHaveAttribute("href", "/admin/agent-sessions/t-1?span=00000000000000ab");
    expect(session).toHaveTextContent("Ada");
    expect(screen.getByText("More than 1,000")).toBeInTheDocument();
  });

  test("says why a session has no trace, and nothing when the server does not", async () => {
    const session = { app_id: 3, user: null, agent_type: "codex", seen_at: at };
    answers["/integrity-alerts/8/sessions"] = page([
      { ...session, session_id: "s-old", trace_missing_reason: "expired" },
      { ...session, session_id: "s-untraced", trace_missing_reason: "not_traced" },
      { ...session, session_id: "s-other" },
    ]);
    renderAt("/admin/integrity-alerts/8");
    expect(await row("s-old")).toHaveTextContent("older than traces are kept");
    expect(await row("s-untraced")).toHaveTextContent("agent tracing did not record the call");
    expect(await row("s-other")).not.toHaveTextContent(/trace/i);
    expect(screen.queryByRole("link", { name: "Open trace" })).not.toBeInTheDocument();
  });

  test("a file: its combined set, hidden path and approval", async () => {
    renderAt("/admin/integrity-alerts/8");
    expect(await screen.findByText(/Approving covers the whole set/)).toBeInTheDocument();
    expect(await row("s-2")).toHaveTextContent("Its path hides text");
    expect(screen.queryByRole("button", { name: "Stop watching" })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    await confirm("Approve");
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/integrity-alerts/8/approve", { flags: file.flags }));
    await waitFor(() => expect(reads("/integrity-alerts/8")).toHaveLength(2));
  });

  test("an alert that is gone", async () => {
    answers["/integrity-alerts/7"] = Object.assign(new Error("x"), { response: { status: 404 } });
    renderAt("/admin/integrity-alerts/7");
    expect(await screen.findByText(/does not exist any more/)).toBeInTheDocument();
  });
});

it("says that a change may be a pasted text only until it is sure", () => {
  expect(reasons({ flags: ["changed_maybe_pasted"] })).toEqual(["Changed during a session, or pasted by the user"]);
  expect(reasons({ flags: ["changed_in_session", "changed_maybe_pasted"] })).toEqual(["Changed during a session"]);
});
