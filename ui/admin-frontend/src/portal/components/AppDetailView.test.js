import React from "react";
import { render, screen, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../admin/utils/testTheme";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import AppDetailView from "./AppDetailView";

jest.mock("../../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), delete: jest.fn() },
}));

jest.mock("react-chartjs-2", () => ({ Line: () => <div data-testid="chart" /> }));

let mockConfig = { apiUrl: "http://localhost", proxyUrl: "http://localhost:9090" };
jest.mock("../../config", () => ({
  getConfig: () => mockConfig,
}));

let mockEdition = null;
jest.mock("../../admin/context/EditionContext", () => ({
  useEditionOptional: () => mockEdition,
}));

const pubClient = require("../../admin/utils/pubClient").default;

// The component uses `response.data` directly as the app object, and the
// accessible-* endpoints as plain arrays.
const appFixture = (credentialActive, llmIds = [], extra = {}) => ({
  data: {
    id: "1",
    type: "apps",
    attributes: {
      name: "My App",
      description: "desc",
      credential: {
        key_id: "key-123",
        secret: "secret-abc",
        active: credentialActive,
      },
      llm_ids: llmIds,
      datasource_ids: [],
      tool_ids: [],
      plugin_resources: [],
      monthly_budget: null,
      ...extra,
    },
  },
});

const renderView = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/portal/apps/1"]}>
        <Routes>
          <Route path="/portal/apps/:id" element={<AppDetailView />} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>
  );

const llmFixture = {
  id: "7",
  type: "llms",
  attributes: {
    name: "Acme OpenAI",
    vendor: "openai",
    short_description: "desc",
    default_model: "gpt-4o",
    allowed_models: ["gpt-4o", "gpt-4o-mini"],
  },
};

describe("AppDetailView credential state", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockConfig = { apiUrl: "http://localhost", proxyUrl: "http://localhost:9090" };
    pubClient.get.mockResolvedValue({ data: [] });
  });

  // A portal-created App's credential is minted inactive; an administrator has
  // to approve the App before the key works. The portal showed a secret you
  // could copy with nothing indicating it was not yet live, so the state was
  // discovered as a 401.
  it("says the credential is waiting for approval when it is inactive", async () => {
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1") return Promise.resolve(appFixture(false));
      return Promise.resolve({ data: [] });
    });

    renderView();

    // The notice and the status chip use the same words (utils/appStatus.js).
    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent("Awaiting approval");
    });
    expect(screen.getByText(/401 Unauthorized/)).toBeInTheDocument();
    // One status for the App. The page used to say "Inactive" in App
    // Information and "Pending approval" beside the credential for the same
    // App (UX review F-04 / Q4).
    expect(screen.getByTestId("app-status")).toHaveTextContent("Awaiting approval");
    expect(screen.queryByText("Inactive")).not.toBeInTheDocument();
    expect(screen.queryByText("Pending approval")).not.toBeInTheDocument();
  });

  // An agent's key is shown once, when it is registered; the API sends no
  // secret for it afterwards (znqr.70).
  it("says an agent's key was shown once instead of a secret", async () => {
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1") {
        const app = appFixture(true);
        app.data.attributes.credential.secret = "";
        return Promise.resolve(app);
      }
      return Promise.resolve({ data: [] });
    });

    renderView();

    expect(await screen.findByText("Shown once, when the agent was registered")).toBeInTheDocument();
    expect(screen.queryByText("••••••••••••••••")).not.toBeInTheDocument();
  });

  it("shows no pending notice once the credential is active", async () => {
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1") return Promise.resolve(appFixture(true));
      return Promise.resolve({ data: [] });
    });

    renderView();

    await waitFor(() => {
      expect(screen.getByText("Key ID:")).toBeInTheDocument();
    });
    expect(screen.queryByText("Awaiting approval")).not.toBeInTheDocument();
    expect(screen.queryByText("Pending approval")).not.toBeInTheDocument();
    expect(screen.getByTestId("app-status")).toHaveTextContent("Active");
  });

  it.each([
    ["suspended", "Agent suspended", /until the agent is resumed/],
    ["revoked", "Agent revoked", /which is final/],
  ])("shows a %s agent as such, not as awaiting approval", async (agentStatus, label, hint) => {
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1") return Promise.resolve(appFixture(false, [], { agent_status: agentStatus }));
      return Promise.resolve({ data: [] });
    });

    renderView();

    const notice = await screen.findByTestId("agent-stopped");
    expect(notice).toHaveTextContent(hint);
    expect(screen.getByRole("link", { name: "Open the agent" })).toHaveAttribute("href", "/portal/agents/1");
    expect(screen.getByTestId("app-status")).toHaveTextContent(label);
    expect(screen.queryByText("Awaiting approval")).not.toBeInTheDocument();
  });

  it.each([
    ["an active App whose credential is off, waiting for approval or switched off", {}, true],
    ["an App that an administrator switched off", { is_active: false }, false],
    ["a suspended agent", { agent_status: "suspended" }, false],
    ["a revoked agent", { agent_status: "revoked" }, false],
  ])("the MCP section and the notice of %s", async (_, state, credentialOnly) => {
    const tool = { id: "3", attributes: { name: "Weather", slug: "weather", mcp_access_enabled: true, mcp_endpoint_url: "https://studio.example.com/tools/weather/mcp" } };
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1") return Promise.resolve(appFixture(false, [], { ...state, tool_ids: [3] }));
      if (url === "/common/accessible-tools") return Promise.resolve({ data: [tool] });
      return Promise.resolve({ data: [] });
    });

    renderView();

    const tools = await screen.findByTestId("mcp-connect-tools");
    expect(tools.textContent.includes("once an administrator approves the app or switches the credential back on")).toBe(credentialOnly);
    // The chip and the notice.
    expect(screen.queryAllByText("Awaiting approval")).toHaveLength(credentialOnly ? 2 : 0);
  });

  it.each([
    ["an agent that is switched off or waits for its approval", { agent_status: "active" }, true],
    ["an App that is not an agent", {}, false],
  ])("a Disabled App links to the agent page if it is one: %s", async (_, state, isAgent) => {
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1") return Promise.resolve(appFixture(false, [], { ...state, is_active: false }));
      return Promise.resolve({ data: [] });
    });

    renderView();

    expect(await screen.findByTestId("app-status")).toHaveTextContent("Disabled");
    expect(screen.queryAllByText(/switched off, or it waits for an administrator's approval/)).toHaveLength(isAgent ? 1 : 0);
    expect(screen.queryAllByRole("link", { name: "Open the agent" }).map((a) => a.getAttribute("href"))).toEqual(isAgent ? ["/portal/agents/1"] : []);
  });

  it("reports a switched-off App as Disabled whatever its credential says", async () => {
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1")
        return Promise.resolve(appFixture(true, [], { is_active: false }));
      return Promise.resolve({ data: [] });
    });

    renderView();

    await waitFor(() => {
      expect(screen.getByTestId("app-status")).toHaveTextContent("Disabled");
    });
  });
});

describe("AppDetailView coding agent setup", () => {
  const community = { isEnterprise: false, loading: false };
  const show = async (edition, app) => {
    mockEdition = edition;
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1") return Promise.resolve(app);
      if (url === "/common/apps/1/agent-setup")
        return Promise.resolve({
          data: {
            data: [
              {
                agent_type: "claude_code",
                name: "Claude Code",
                providers: [],
                policy: null,
                files: [{ path: "~/.claude/settings.json", content: "{}" }],
                key_env: "ANTHROPIC_AUTH_TOKEN",
                notice: "Not enforced.",
                warnings: [],
              },
            ],
          },
        });
      return Promise.resolve({ data: [] });
    });
    renderView();
    await screen.findByText("Key ID:");
  };

  beforeEach(() => jest.clearAllMocks());
  afterEach(() => {
    mockEdition = null;
  });

  it("offers it with the App's own key", async () => {
    await show(community, appFixture(true));
    expect(await screen.findByTestId("agent-setup-policy")).toHaveTextContent("These are the defaults");
    expect(screen.getByText(/set to this App's secret.*never in a repository, a \.env file/)).toBeInTheDocument();
    expect(screen.queryByTestId("agent-setup-needs")).not.toBeInTheDocument();
  });

  it.each([
    ["in the Enterprise Edition", { isEnterprise: true, loading: false }, appFixture(true)],
    ["before the edition is known", { isEnterprise: false, loading: true }, appFixture(true)],
    ["while the key waits for approval", community, appFixture(false)],
    ["for an App that is switched off", community, appFixture(true, [], { is_active: false })],
  ])("does not offer it %s", async (_, edition, app) => {
    await show(edition, app);
    expect(screen.queryByTestId("agent-setup")).not.toBeInTheDocument();
    expect(pubClient.get).not.toHaveBeenCalledWith("/common/apps/1/agent-setup", expect.anything());
  });
});

// A portal App silently receives DEFAULT_APP_BUDGET (UX review F-09, D6): the
// developer never chose it because the app builder has no budget field, so
// the page has to say where the figure came from.
describe("AppDetailView budget origin", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockConfig = { apiUrl: "http://localhost", proxyUrl: "http://localhost:9090" };
    pubClient.get.mockResolvedValue({ data: [] });
  });

  it("labels a budget the developer did not choose as the platform default", async () => {
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1")
        return Promise.resolve(appFixture(true, [], { monthly_budget: 100 }));
      return Promise.resolve({ data: [] });
    });

    renderView();

    await waitFor(() => {
      expect(screen.getByText("Budget (monthly, platform default):")).toBeInTheDocument();
    });
    expect(screen.getByText("$100")).toBeInTheDocument();
    expect(screen.getByText(/default app budget/)).toBeInTheDocument();
  });

  it("keeps the plain label when the backend reports a chosen budget", async () => {
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1")
        return Promise.resolve(
          appFixture(true, [], { monthly_budget: 25, budget_source: "custom" })
        );
      return Promise.resolve({ data: [] });
    });

    renderView();

    await waitFor(() => {
      expect(screen.getByText("Budget (monthly):")).toBeInTheDocument();
    });
    expect(screen.queryByText(/platform default/)).not.toBeInTheDocument();
  });

  it("names a weekly budget's period", async () => {
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1")
        return Promise.resolve(
          appFixture(true, [], { monthly_budget: 25, budget_source: "custom", budget_period: "weekly" })
        );
      return Promise.resolve({ data: [] });
    });

    renderView();

    await waitFor(() => {
      expect(screen.getByText("Budget (weekly):")).toBeInTheDocument();
    });
  });

  it("shows no budget in the Community Edition, which has none", async () => {
    mockEdition = { isEnterprise: false, loading: false };
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1")
        return Promise.resolve(appFixture(true, [], { monthly_budget: 100 }));
      if (url === "/analytics/budget-usage-for-app")
        return Promise.resolve({ data: { current_usage: 0, percentage: 0, start_date: "2026-12-01T00:00:00Z" } });
      return Promise.resolve({ data: [] });
    });

    renderView();

    await screen.findByText("Key ID:");
    expect(screen.queryByText(/^Budget \(/)).not.toBeInTheDocument();
    expect(screen.queryByText(/Current usage/)).not.toBeInTheDocument();
    mockEdition = null;
  });

  it("says there is no limit when no budget is set", async () => {
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1") return Promise.resolve(appFixture(true));
      return Promise.resolve({ data: [] });
    });

    renderView();

    await waitFor(() => {
      expect(screen.getByText("No budget limit")).toBeInTheDocument();
    });
    expect(screen.getByText("Budget (monthly):")).toBeInTheDocument();
  });
});

// The Main Ingress is the gateway's single OpenAI-compatible endpoint for the
// whole app. It differs from the per-LLM endpoints in two ways developers hit as
// 400s -- namespaced model strings and OpenAI-only payloads -- so the portal has
// to state both.
describe("AppDetailView Main Ingress endpoint", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockConfig = {
      apiUrl: "http://localhost",
      proxyURL: "http://gw.example.com",
      unifiedRouterPath: "/v1",
    };
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1") return Promise.resolve(appFixture(true, [7]));
      if (url === "/common/accessible-llms")
        return Promise.resolve({ data: [llmFixture] });
      return Promise.resolve({ data: [] });
    });
  });

  it("advertises the unified endpoint with its namespaced model name", async () => {
    renderView();

    await waitFor(() => {
      expect(
        screen.getByRole("heading", { name: "Main Ingress" })
      ).toBeInTheDocument();
    });
    expect(
      screen.getByText("http://gw.example.com/v1/chat/completions")
    ).toBeInTheDocument();
    // The model prefix is the LLM slug, not the vendor name.
    expect(screen.getByText("acme-openai/gpt-4o")).toBeInTheDocument();
    expect(screen.getByText(/Models must be namespaced/)).toBeInTheDocument();
    expect(screen.getByText(/OpenAI format only/)).toBeInTheDocument();
  });

  it("follows a relocated ingress base path", async () => {
    mockConfig = { ...mockConfig, unifiedRouterPath: "/ai-gw/v1" };

    renderView();

    await waitFor(() => {
      expect(
        screen.getByText("http://gw.example.com/ai-gw/v1/chat/completions")
      ).toBeInTheDocument();
    });
  });

  // An empty path means the gateway does not serve the ingress at all; showing
  // it anyway would send developers to a 404.
  it("hides the section when the ingress is disabled", async () => {
    mockConfig = { ...mockConfig, unifiedRouterPath: "" };

    renderView();

    await waitFor(() => {
      expect(screen.getByText("Per-Provider Endpoints")).toBeInTheDocument();
    });
    expect(
      screen.queryByRole("heading", { name: "Main Ingress" })
    ).not.toBeInTheDocument();
  });

  // The backend is the only source of truth for the path. A missing key must not
  // fall back to "/v1": that would advertise an endpoint on the strength of an
  // assumption about the backend rather than something it actually reported.
  it("hides the section when the backend reports no path at all", async () => {
    mockConfig = { apiUrl: "http://localhost", proxyURL: "http://gw.example.com" };

    renderView();

    await waitFor(() => {
      expect(screen.getByText("Per-Provider Endpoints")).toBeInTheDocument();
    });
    expect(
      screen.queryByRole("heading", { name: "Main Ingress" })
    ).not.toBeInTheDocument();
  });
});

// A model router is reached only through the Main Ingress, as
// "<router-slug>/<model>". The app response carries just {id, name, slug},
// so the page names the shape and links to the router's catalog page for
// the model list.
describe("AppDetailView model routers", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockConfig = {
      apiUrl: "http://localhost",
      proxyURL: "http://gw.example.com",
      unifiedRouterPath: "/v1",
    };
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1")
        return Promise.resolve(
          appFixture(true, [], {
            model_router_ids: [5],
            model_routers: [{ id: 5, name: "Prod router", slug: "prod" }],
          }),
        );
      return Promise.resolve({ data: [] });
    });
  });

  it("explains the model string for a router-only app and links to its models", async () => {
    renderView();

    const section = await screen.findByTestId("app-model-routers-ingress");
    expect(screen.getByTestId("app-model-routers")).toHaveTextContent("Prod router");
    expect(section).toHaveTextContent("http://gw.example.com/v1/chat/completions");
    expect(section).toHaveTextContent("prod/<model>");
    expect(screen.getByRole("link", { name: "See its models" })).toHaveAttribute(
      "href",
      "/portal/catalog/model-routers/5",
    );
  });

  it("warns that routers cannot be called when the ingress is off", async () => {
    mockConfig = { ...mockConfig, unifiedRouterPath: "" };
    renderView();

    const section = await screen.findByTestId("app-model-routers-ingress");
    expect(section).toHaveTextContent(/does not serve the Main Ingress/);
  });
});

// A semantic router is reached the same way, as "<router-slug>/auto" or
// "<router-slug>/<route>"; the app response carries the model strings.
describe("AppDetailView semantic routers", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockConfig = {
      apiUrl: "http://localhost",
      proxyURL: "http://gw.example.com",
      unifiedRouterPath: "/v1",
    };
    pubClient.get.mockImplementation((url) => {
      if (url === "/common/apps/1")
        return Promise.resolve(
          appFixture(true, [], {
            semantic_router_ids: [7],
            semantic_routers: [{ id: 7, name: "Smart router", slug: "smart", models: ["smart/auto", "smart/complex"] }],
          }),
        );
      return Promise.resolve({ data: [] });
    });
  });

  it("lists the model strings to call and links to the router's catalog page", async () => {
    renderView();

    const section = await screen.findByTestId("app-semantic-routers-ingress");
    expect(screen.getByTestId("app-semantic-routers")).toHaveTextContent("Smart router");
    expect(section).toHaveTextContent("http://gw.example.com/v1/chat/completions");
    expect(section).toHaveTextContent("smart/auto");
    expect(section).toHaveTextContent("smart/complex");
    expect(screen.getByRole("link", { name: "See its routes" })).toHaveAttribute(
      "href",
      "/portal/catalog/semantic-routers/7",
    );
  });
});
