import React from "react";
import { render, screen, waitFor, fireEvent, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import testTheme from "../../../admin/utils/testTheme";
import ProjectPage from "./ProjectPage";
import { myProject, usage } from "./fixtures";

jest.mock("../../../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../../../config", () => ({ getConfig: () => ({ proxyURL: "https://gw.example" }) }));
jest.mock("react-chartjs-2", () => ({ Line: () => <div data-testid="trend" /> }));
const mockNavigate = jest.fn();
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
}));

const pubClient = require("../../../admin/utils/pubClient").default;

const KEY = { credential_id: 3, key_id: "key-42", secret: "s3cret-42", active: true, last_used_at: null };

const AGENT_SETUPS = [
  {
    agent_type: "claude_code",
    name: "Claude Code",
    providers: [],
    policy: { pack_id: "eng", pack_version: "1", locked: ["credential"] },
    files: [{ path: "~/.claude/settings.json", content: "{}" }],
    sign_in_command: "tyk-ai login",
    notice: "This setup is not enforced.",
    warnings: [],
  },
];

const routes = (over = {}) => {
  const table = {
    "/common/projects/42": myProject(42, "Apollo", "APL-1"),
    "/common/projects/42/key": KEY,
    "/common/projects/42/usage": usage(42),
    "/common/projects/42/agent-setup": AGENT_SETUPS,
    ...over,
  };
  pubClient.get.mockImplementation((url) => {
    if (url === "/common/apps/142/analytics/usage") {
      return Promise.resolve({ data: { labels: ["2026-12-08"], datasets: [{ data: [1] }, { data: [5] }] } });
    }
    return url in table && table[url] !== undefined
      ? Promise.resolve({ data: { data: table[url] } })
      : Promise.reject({ response: { status: 404 } });
  });
};

const renderPage = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/portal/projects/42"]}>
        <Routes>
          <Route path="/portal/projects/:id" element={<ProjectPage />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>
  );

describe("ProjectPage", () => {
  beforeEach(() => jest.clearAllMocks());

  it("shows the key masked and fetches the secret only when asked", async () => {
    routes();
    renderPage();
    const keySection = await screen.findByTestId("project-key");
    expect(within(keySection).getByText("Key ID: key-42")).toBeInTheDocument();
    expect(screen.queryByText("s3cret-42")).not.toBeInTheDocument();
    expect(within(keySection).getByText(/Last used:/)).toHaveTextContent(
      new Date("2026-12-08T10:00:00Z").toLocaleString()
    );
    const keyReads = () => pubClient.get.mock.calls.filter(([u]) => u === "/common/projects/42/key").length;
    expect(keyReads()).toBe(1);
    fireEvent.click(within(keySection).getByRole("button", { name: "Show project key" }));
    expect(await screen.findByText("s3cret-42")).toBeInTheDocument();
    expect(keyReads()).toBe(2);
  });

  it("rotates after confirming and shows the new key", async () => {
    routes();
    pubClient.post.mockResolvedValue({ data: { data: { ...KEY, key_id: "key-43", secret: "new-secret" } } });
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Rotate" }));
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Rotate" }));
    await waitFor(() => expect(pubClient.post).toHaveBeenCalledWith("/common/projects/42/key/rotate"));
    expect(await screen.findByText("new-secret")).toBeInTheDocument();
    expect(screen.getByText("Key ID: key-43")).toBeInTheDocument();
  });

  it("gives a quick start with the base URL and slugs, never the secret", async () => {
    routes();
    renderPage();
    const qs = await screen.findByTestId("quick-start");
    expect(within(qs).getByText("https://gw.example/ai/openai-prod/v1")).toBeInTheDocument();
    expect(within(qs).getByText("https://gw.example/ai/claude/v1")).toBeInTheDocument();
    const snippet = within(qs).getByTestId("quick-start-snippet");
    expect(snippet).toHaveTextContent('api_key=os.environ["TYK_AI_KEY"]');
    expect(snippet).not.toHaveTextContent("s3cret-42");
    fireEvent.click(within(qs).getByRole("tab", { name: "Anthropic SDK" }));
    expect(within(qs).getByTestId("quick-start-snippet")).toHaveTextContent("https://gw.example/llm/call/openai-prod");
  });

  it("sets up a coding agent for the project", async () => {
    routes();
    renderPage();
    const setup = await screen.findByTestId("agent-setup");
    expect(await within(setup).findByText("tyk-ai login")).toBeInTheDocument();
    expect(within(setup).getByTestId("agent-setup-notice")).toHaveTextContent("not enforced");
  });

  it("lists what the member can use, by type", async () => {
    routes();
    renderPage();
    const assets = await screen.findByTestId("project-assets");
    expect(within(assets).getByText("Model providers")).toBeInTheDocument();
    expect(within(assets).getByText("Tools")).toBeInTheDocument();
    expect(within(assets).getByText("Weather")).toBeInTheDocument();
  });

  it("shows only the member's own usage and the project ceiling as a percentage", async () => {
    routes();
    renderPage();
    const mine = await screen.findByTestId("my-usage");
    expect(await within(mine).findByText("$5.00 of $20.00")).toBeInTheDocument();
    expect(within(mine).getByTestId("project-ceiling")).toHaveTextContent("40%");
    expect(await within(mine).findByTestId("trend")).toBeInTheDocument();
    // Only the caller's own portal routes are read: no admin budget or member reports.
    const urls = pubClient.get.mock.calls.map(([u]) => u);
    expect(urls.every((u) => u.startsWith("/common/projects/42") || u === "/common/apps/142/analytics/usage")).toBe(true);
  });

  it("warns when the membership is suspended and disables rotation", async () => {
    routes({ "/common/projects/42": myProject(42, "Apollo", "APL-1", { status: "suspended" }) });
    renderPage();
    expect(await screen.findByText(/Your membership is suspended/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Rotate" })).toBeDisabled();
    expect(screen.queryByTestId("agent-setup")).not.toBeInTheDocument();
  });

  it("leaves after confirming", async () => {
    routes();
    pubClient.post.mockResolvedValue({ status: 204 });
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Leave project" }));
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Leave" }));
    await waitFor(() => expect(pubClient.post).toHaveBeenCalledWith("/common/projects/42/leave"));
    expect(mockNavigate).toHaveBeenCalledWith("/portal/projects");
  });

  it("says so for someone else's project", async () => {
    routes({ "/common/projects/42": undefined });
    renderPage();
    expect(await screen.findByText("You are not a member of this project.")).toBeInTheDocument();
  });

  it("never says App or credential", async () => {
    routes();
    renderPage();
    await screen.findByTestId("agent-setup-policy");
    expect(document.body.textContent).not.toMatch(/\bApps?\b|credential/i);
  });
});
