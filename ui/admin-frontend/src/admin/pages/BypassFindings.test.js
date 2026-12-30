import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../utils/testTheme";
import BypassFindings from "./BypassFindings";
import apiClient from "../utils/apiClient";

jest.mock("../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn(), put: jest.fn() } }));
let mockWrite;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockWrite || !p.endsWith(":write") }) }));
let mockEnterprise;
jest.mock("../context/EditionContext", () => ({ useEdition: () => ({ isEnterprise: mockEnterprise }) }));

const finding = {
  id: 1, type: "not_on_gateway", vendor: "anthropic", vendor_name: "Anthropic", actor: "ada@example.com", agent_type: "claude_code", user: { id: 4, name: "Ada" },
  status: "open", first_seen_on: "2026-12-01", last_seen_on: "2026-12-04", acknowledged_by: null, acknowledged_at: null,
};
const rows = [
  finding,
  { ...finding, id: 2, actor: "nobody@example.com", user: null, vendor: "github", agent_type: "copilot", detail: "chat, code review" },
  { ...finding, id: 3, type: "unknown_key", actor: "ci-key", user: null, status: "acknowledged", acknowledged_by: { id: 9 }, acknowledged_at: "2026-12-05T10:00:00Z" },
  { ...finding, id: 4, type: "unverified_policy", vendor: undefined, actor: undefined, user: { id: 5, name: "Ben" }, detail: "acme" },
  { ...finding, id: 6, type: "old_client", vendor: undefined, actor: undefined, user: { id: 7 }, detail: "0.9.1, 0.9.2" },
];

const unverifiable = {
  data: [
    { credential: "app_key", agent_type: "claude_code", calls: 1234, last_seen_on: "2026-12-09" },
    { credential: "external_token", agent_type: "claude_code", calls: 5, last_seen_on: "2026-12-08" },
  ],
  meta: { from: "2026-12-03", to: "2026-12-09", counted_at: "2026-12-10T06:00:00Z", more: false },
};

const renderAt = (path) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[path]}>
        <BypassFindings />
      </MemoryRouter>
    </ThemeProvider>,
  );
const asked = () => apiClient.get.mock.calls.filter(([url]) => url === "/bypass-findings").map(([, options]) => options.params);
const row = (name) => screen.findByRole("row", { name: new RegExp(name) });
const menu = async (name) => {
  fireEvent.click(within(await row(name)).getByTestId("row-actions"));
  return (await screen.findAllByRole("menuitem")).map((i) => i.textContent);
};

beforeEach(() => {
  jest.clearAllMocks();
  mockWrite = true;
  mockEnterprise = true;
  apiClient.get.mockImplementation((url) =>
    url === "/bypass-findings/unverifiable-calls" ? Promise.resolve({ data: unverifiable }) :
    Promise.resolve({ data: url === "/bypass-findings" ? { data: rows, meta: { total_count: rows.length } } : { data: [{ id: "claude_code", name: "Claude Code" }] } }),
  );
  apiClient.put.mockResolvedValue({ data: {} });
});

test("shows who, what was seen and what to do", async () => {
  renderAt("/admin/bypass-findings");
  const ada = await row("ada@example.com");
  await waitFor(() => expect(ada).toHaveTextContent("Claude Code"));
  ["Ada", "Anthropic", "without a call through the gateway", "sign the agent in through the gateway", "2026-12-01", "2026-12-04"].forEach((t) => expect(ada).toHaveTextContent(t));
  expect(await row("nobody@")).toHaveTextContent("matches no Studio user. It was chat, code review.");
  expect(await row("ci-key")).toHaveTextContent("revoke it at the vendor");
  expect(await row("ci-key")).toHaveTextContent("by User 9");
  expect(await row("Ben")).toHaveTextContent("applies to the user: acme");
  expect(await row("Ben")).toHaveTextContent("Gateway");
  expect(await row("User 7")).toHaveTextContent("0.9.1, 0.9.2");
  expect(screen.getByText(/people a published policy applies to/)).toBeInTheDocument();
  expect(screen.getByText(/No finding is no proof/)).toBeInTheDocument();
  expect(asked()[0]).toEqual({ page: 1, page_size: 25, status: "open" });
});

test("changes the status, and loads again", async () => {
  renderAt("/admin/bypass-findings?status=all");
  expect(await menu("Ben")).toEqual(["Acknowledge"]);
  fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" });
  await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
  expect(await menu("ci-key")).toEqual(["Mark as the gateway's own", "Open again"]);
  fireEvent.click(screen.getByRole("menuitem", { name: "Mark as the gateway's own" }));
  await waitFor(() => expect(asked()).toHaveLength(2));
  expect(apiClient.put).toHaveBeenCalledWith("/bypass-findings/3/status", { status: "gateway" });
});

test("says when a change fails", async () => {
  apiClient.put.mockRejectedValue({ response: { data: { errors: [{ detail: "Not now" }] } } });
  renderAt("/admin/bypass-findings");
  await menu("Ben");
  fireEvent.click(screen.getByRole("menuitem", { name: "Acknowledge" }));
  expect(await screen.findByText("Not now")).toBeInTheDocument();
});

test("shows calls that can't carry a verified policy apart from the findings", async () => {
  renderAt("/admin/bypass-findings");
  const section = within(screen.getByRole("region", { name: "Calls with an App key or an external token" }));
  const key = await section.findByRole("row", { name: /App key/ });
  await waitFor(() => expect(key).toHaveTextContent("Claude Code"));
  [/1.?234/, "2026-12-09"].forEach((t) => expect(key).toHaveTextContent(t));
  expect(section.getByRole("row", { name: /External token/ })).toHaveTextContent("2026-12-08");
  expect(section.getByText(/authentication plugin accepted\. The days from 2026-12-03 to 2026-12-09 \(UTC\), counted .*2026/)).toBeInTheDocument();
  expect(section.queryByText(/with the most calls/)).toBeNull();
});

test("asks again while these calls are being counted", async () => {
  const get = apiClient.get.getMockImplementation();
  let answers = 0;
  apiClient.get.mockImplementation((url) => {
    if (!url.endsWith("/unverifiable-calls")) return get(url);
    answers += 1;
    return answers === 1 ? Promise.resolve({ data: { data: [], meta: { more: false, pending: true } } }) : get(url);
  });
  renderAt("/admin/bypass-findings");
  expect(await screen.findByText(/AI Studio is counting them/)).toBeInTheDocument();
  expect(screen.queryByText("No such calls")).toBeNull();
  expect(await screen.findByRole("row", { name: /External token/ }, { timeout: 8000 })).toBeInTheDocument();
  expect(screen.queryByText(/AI Studio is counting them/)).toBeNull();
}, 15000);

test("says when these calls can't be loaded, and still shows the findings", async () => {
  const get = apiClient.get.getMockImplementation();
  apiClient.get.mockImplementation((url) => (url.endsWith("/unverifiable-calls") ? Promise.reject(new Error("x")) : get(url)));
  renderAt("/admin/bypass-findings");
  expect(await screen.findByText("Could not load these calls.")).toBeInTheDocument();
  expect(await row("Ben")).toBeInTheDocument();
});

test("a link opens one finding, whatever its status", async () => {
  apiClient.get.mockResolvedValue({ data: { data: [], meta: { total_count: 0 } } });
  renderAt("/admin/bypass-findings?id=12");
  expect(await screen.findByText(/This finding is gone/)).toBeInTheDocument();
  expect(asked()[0]).toEqual({ id: "12" });
  fireEvent.click(screen.getByRole("button", { name: "Show all findings" }));
  await waitFor(() => expect(asked()[1]).toEqual({ page: 1, page_size: 25, status: "open" }));
});

test("no actions for a reader, and nothing is asked in the Community Edition", async () => {
  mockWrite = false;
  const { unmount } = renderAt("/admin/bypass-findings");
  expect(within(await row("Ben")).queryByTestId("row-actions")).toBeNull();
  unmount();
  jest.clearAllMocks();
  mockEnterprise = false;
  renderAt("/admin/bypass-findings");
  expect(apiClient.get).not.toHaveBeenCalled();
  expect(screen.getByRole("heading", { name: "Bypass findings", level: 1 })).toBeInTheDocument();
});
