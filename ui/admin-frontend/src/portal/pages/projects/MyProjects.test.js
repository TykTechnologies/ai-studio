import React from "react";
import { render, screen, waitFor, fireEvent, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../../admin/utils/testTheme";
import MyProjects, { spendVsAllocation } from "./MyProjects";
import { PROJECT_INVITES_CHANGED } from "../../services/projectsPortalService";
import { invite, myProject, usage } from "./fixtures";

jest.mock("../../../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../../../config", () => ({ getConfig: () => ({ proxyURL: "https://gw.example" }) }));
const mockNavigate = jest.fn();
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
}));

const pubClient = require("../../../admin/utils/pubClient").default;

const routes = (over = {}) => {
  const table = {
    "/common/project-invites": [invite(5, 42)],
    "/common/projects": [myProject(7, "Gemini", "GEM-2")],
    "/common/projects/7/usage": usage(7),
    "/common/personal-key": { key_id: "", eligible: false },
    ...over,
  };
  pubClient.get.mockImplementation((url) =>
    url in table ? Promise.resolve({ data: { data: table[url] } }) : Promise.reject({ response: { status: 404 } })
  );
};

const renderPage = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <MyProjects />
      </MemoryRouter>
    </ThemeProvider>
  );

describe("MyProjects", () => {
  beforeEach(() => jest.clearAllMocks());

  it("lists invites with what joining gives, allocation and expiry", async () => {
    routes();
    renderPage();
    const card = await screen.findByTestId("invite-5");
    expect(within(card).getByText("Apollo")).toBeInTheDocument();
    expect(within(card).getByText(/Budget code APL-1 · Invited by Ada Admin/)).toBeInTheDocument();
    expect(within(card).getByText("OpenAI Prod")).toBeInTheDocument();
    expect(within(card).getByText("$25.00")).toBeInTheDocument();
    expect(within(card).getByText(new Date("2026-12-20T00:00:00Z").toLocaleDateString())).toBeInTheDocument();
  });

  it("leaves out an asset member Apps do not get", async () => {
    const assets = [
      { type: "tool", id: "9", name: "Weather" },
      { type: "tool", id: "10", name: "Generative UI", left_out: "chat_only" },
    ];
    routes({ "/common/project-invites": [invite(5, 42, { assets })] });
    renderPage();
    const card = await screen.findByTestId("invite-5");
    expect(card).toHaveTextContent("Weather");
    expect(card).not.toHaveTextContent("Generative UI");
  });

  it("says the project's default allocation when the invite sets none", async () => {
    routes({ "/common/project-invites": [invite(5, 42, { allocation: null })] });
    renderPage();
    expect(await screen.findByText("The project's default")).toBeInTheDocument();
  });

  it("joins and lands on the project page, refreshing the nav badge", async () => {
    routes();
    pubClient.post.mockResolvedValue({ data: { data: myProject(42, "Apollo", "APL-1") } });
    const changed = jest.fn();
    window.addEventListener(PROJECT_INVITES_CHANGED, changed);
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Join" }));
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/portal/projects/42"));
    expect(pubClient.post).toHaveBeenCalledWith("/common/project-invites/5/accept");
    expect(changed).toHaveBeenCalled();
    window.removeEventListener(PROJECT_INVITES_CHANGED, changed);
  });

  it("shows why a join is refused and stays", async () => {
    routes();
    pubClient.post.mockRejectedValue({
      response: { status: 409, data: { errors: [{ detail: "license limit reached: apps" }] } },
    });
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Join" }));
    expect(await screen.findByText("license limit reached: apps")).toBeInTheDocument();
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it("declines", async () => {
    routes();
    pubClient.post.mockResolvedValue({ status: 204 });
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Decline" }));
    await waitFor(() => expect(pubClient.post).toHaveBeenCalledWith("/common/project-invites/5/decline"));
  });

  it("lists my projects with my spend against my allocation and status", async () => {
    routes({ "/common/project-invites": [] });
    renderPage();
    expect(await screen.findByText("Gemini")).toBeInTheDocument();
    expect(screen.getByText("GEM-2")).toBeInTheDocument();
    expect(await screen.findByText("$5.00 of $20.00")).toBeInTheDocument();
    expect(screen.getByText("Active")).toBeInTheDocument();
    expect(screen.queryByText("Invites")).not.toBeInTheDocument();
  });

  it("never says App or credential", async () => {
    routes();
    renderPage();
    await screen.findByText("Gemini");
    expect(document.body.textContent).not.toMatch(/\bApps?\b|credential/i);
  });
});

describe("spendVsAllocation", () => {
  it("covers no limit, untracked spend and mixed currencies", () => {
    expect(spendVsAllocation(usage(1, { usage: { ...usage(1).usage, monthly_budget: null } }))).toBe("$5.00 (no limit)");
    expect(spendVsAllocation(usage(1, { spend_tracked: false }))).toBe("— of $20.00");
    expect(
      spendVsAllocation(usage(1, { usage: { ...usage(1).usage, mixed_currency_spend: { USD: 1, EUR: 2 } } }))
    ).toBe("EUR 2.00, USD 1.00 of $20.00");
    expect(spendVsAllocation(null)).toBe("—");
  });
});
