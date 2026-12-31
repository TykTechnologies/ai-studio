import React from "react";
import { act, render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import AppForm from "./AppForm";
import apiClient, { appToolAPI } from "../../utils/apiClient";
import { useEdition } from "../../context/EditionContext";
import {
  UnsavedChangesProvider,
  useUnsavedChanges,
} from "../../../components/unsaved-changes";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
  appToolAPI: { listAvailableTools: jest.fn() },
}));
jest.mock("../../context/EditionContext");
let mockFeatures = {};
jest.mock("../../hooks/useSystemFeatures", () => ({
  __esModule: true,
  default: () => ({ features: mockFeatures }),
}));
jest.mock("../../../components/common/Icon", () => {
  return function MockIcon(props) {
    return <div data-testid="mock-icon">{props.name}</div>;
  };
});
jest.mock("../common/relationship-picker", () =>
  require("../../../test-utils/component-mocks").relationshipPickerMock,
);

const mockNavigate = jest.fn();
let mockParams = {};
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
  useParams: () => mockParams,
}));

// Option lists are ordered so that the mock picker's "Add" (which appends
// options[0]) picks something that is not already selected.
const users = [{ id: "1", attributes: { name: "Test Admin" } }];
const llms = [
  { id: "2", attributes: { name: "Anthropic" } },
  { id: "1", attributes: { name: "OpenAI" } },
];
const datasources = [{ id: "3", attributes: { name: "Docs" } }];
const tools = [
  { id: "4", attributes: { name: "Weather" } },
  { id: "5", attributes: { name: "Time" } },
];
const resourceTypes = [
  { plugin_id: 3, slug: "vector-db", name: "Vector DBs", has_privacy_score: true, access_granted_via_app: true },
  // Catalog-style types: an app credential unlocks none of their instances.
  { plugin_id: 9, slug: "agent", name: "Agents", access_granted_via_app: false },
  { plugin_id: 9, slug: "prompt", name: "Prompts", access_granted_via_app: false },
];
const instances = [{ id: "i1", name: "Pinecone", privacy_score: 40, access_granted_via_app: true }];
const agentInstances = [{ id: "a1", name: "Agent One", access_granted_via_app: false }];

const appPayload = () => ({
  data: {
    data: {
      id: "5",
      attributes: {
        name: "Sales bot",
        description: "Answers sales questions",
        user_id: 1,
        llm_ids: [1],
        datasource_ids: [],
        tool_ids: [5],
        plugin_resources: [
          { plugin_id: 3, resource_type_slug: "vector-db", instance_ids: ["i1"] },
        ],
        monthly_budget: null,
        budget_start_date: null,
        namespace: "",
        metadata: {},
        credential_id: 9,
        tracing: { content_mode: "redacted" },
      },
    },
  },
});

const credentialPayload = (active) => ({
  data: { data: { id: "9", attributes: { key_id: "key", secret: "s3cret", active } } },
});

const DirtyProbe = () => {
  const { isDirty } = useUnsavedChanges();
  return <span data-testid="registry-dirty">{String(isDirty)}</span>;
};

// The caller's permissions: plugins and teams are global resources the form
// only reads for a caller who holds them (midsommar-clean-6bg5.10).
const globalReader = {
  id: "1",
  attributes: { has_admin_access: true, rbac_enabled: true, permissions: ["plugins:read", "groups:read"] },
};

const renderForm = ({ withGuard = false, identity = globalReader, kind } = {}) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={identity}>
          {withGuard ? (
            <UnsavedChangesProvider>
              <AppForm kind={kind} />
              <DirtyProbe />
            </UnsavedChangesProvider>
          ) : (
            <AppForm kind={kind} />
          )}
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const picker = (itemLabel) =>
  screen.getAllByTestId("relationship-picker").find((el) => el.dataset.itemLabel === itemLabel);

const pickerItems = (itemLabel) =>
  within(picker(itemLabel))
    .queryAllByTestId("relationship-picker-item")
    .map((el) => el.textContent);

const waitForLoaded = async () => {
  await screen.findByDisplayValue("Sales bot");
  await waitFor(() => expect(pickerItems("model provider")).toEqual(["OpenAI"]));
  await waitFor(() => expect(pickerItems("vector dbs")).toEqual(["Pinecone"]));
};

describe("AppForm relationships and commit semantics", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockParams = { id: "5" };
    mockFeatures = {};
    useEdition.mockReturnValue({ isEnterprise: false });
    apiClient.get.mockImplementation((url) => {
      if (url === "/users") return Promise.resolve({ data: { data: users } });
      if (url === "/llms") return Promise.resolve({ data: { data: llms } });
      if (url === "/datasources") return Promise.resolve({ data: { data: datasources } });
      if (url === "/apps/5") return Promise.resolve(appPayload());
      if (url === "/credentials/9") return Promise.resolve(credentialPayload(false));
      if (url === "/plugin-resource-types") return Promise.resolve({ data: { data: resourceTypes } });
      if (url === "/plugin-resource-types/3/vector-db/instances") {
        return Promise.resolve({ data: { data: instances } });
      }
      if (url === "/plugin-resource-types/9/agent/instances") {
        return Promise.resolve({ data: { data: agentInstances } });
      }
      if (url === "/plugin-resource-types/9/prompt/instances") {
        return Promise.resolve({ data: { data: [] } });
      }
      return Promise.resolve({ data: { data: [] } });
    });
    appToolAPI.listAvailableTools.mockResolvedValue({ data: { data: tools } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5" } } });
    apiClient.post.mockResolvedValue({ data: { data: { id: "6" } } });
  });

  // The multi-selects with chips were one of five idioms for "which X belong
  // to Y" (UX review F-05). Each relationship is now a compact picker.
  it("renders one compact picker per relationship with the loaded members", async () => {
    renderForm();
    await waitForLoaded();

    expect(picker("model provider")).toHaveAttribute("data-variant", "compact");
    expect(picker("data source")).toHaveAttribute("data-variant", "compact");
    expect(picker("tool")).toHaveAttribute("data-variant", "compact");
    expect(pickerItems("data source")).toEqual([]);
    expect(pickerItems("tool")).toEqual(["Time"]);
    // Every picker offers the full option list (the picker itself hides
    // what is already selected).
    expect(within(picker("model provider")).getByTestId("relationship-picker-options-count")).toHaveTextContent("2");
    expect(within(picker("tool")).getByTestId("relationship-picker-options-count")).toHaveTextContent("2");
    expect(within(picker("vector dbs")).getByTestId("relationship-picker-options-count")).toHaveTextContent("1");
    expect(screen.queryByRole("combobox", { name: /Model providers/ })).not.toBeInTheDocument();
  });

  it("saves changed alert thresholds after the App", async () => {
    useEdition.mockReturnValue({ isEnterprise: true });
    const withBudget = appPayload();
    withBudget.data.data.attributes.monthly_budget = 10;
    const settings = { alert_thresholds: [], default_alert_thresholds: [80, 100], applied: true };
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) => {
      if (url === "/apps/5") return Promise.resolve(withBudget);
      if (url === "/apps/5/budget-settings") return Promise.resolve({ data: { data: settings } });
      return base(url);
    });
    renderForm();
    await waitForLoaded();
    const field = await screen.findByTestId("app-alert-thresholds");
    expect(field).toHaveValue("");
    fireEvent.change(field, { target: { value: "0" } });
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    expect(apiClient.patch).not.toHaveBeenCalled();

    fireEvent.change(field, { target: { value: "50, 90" } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5", ...settings, alert_thresholds: [50, 90] } } });
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalledWith("/apps/5/budget-settings", { alert_thresholds: [50, 90] }));
    expect(apiClient.patch.mock.calls[0][0]).toBe("/apps/5");
  });

  // Types an app credential does not unlock get no picker, unless the app
  // already holds a binding from before the type was classified: that stays
  // visible, removable, and is sent back unchanged.
  it("hides non-app-granted resource types but keeps an app's existing bindings", async () => {
    renderForm();
    await waitForLoaded();
    expect(picker("agents")).toBeUndefined();
    expect(picker("prompts")).toBeUndefined();
  });

  it("shows a legacy binding to a non-app-granted type as a removable chip and resends it unchanged", async () => {
    const legacy = appPayload();
    legacy.data.data.attributes.plugin_resources.push({ plugin_id: 9, resource_type_slug: "agent", instance_ids: ["legacy-agent"] });
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) => (url === "/apps/5" ? Promise.resolve(legacy) : base(url)));

    renderForm();
    await waitForLoaded();
    await waitFor(() => expect(pickerItems("agents")).toEqual(["legacy-agent"]));
    expect(within(picker("agents")).getByTestId("relationship-picker-options-count")).toHaveTextContent("0");

    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const [, body] = apiClient.patch.mock.calls[0];
    expect(body.data.attributes.plugin_resources).toEqual([
      { plugin_id: 3, resource_type_slug: "vector-db", instance_ids: ["i1"] },
      { plugin_id: 9, resource_type_slug: "agent", instance_ids: ["legacy-agent"] },
    ]);
  });

  // midsommar-clean-6bg5.10: plugins are a global resource. Someone with only
  // a Workspace role cannot list plugin resource types: the form does not ask
  // (no 403), hides the section, and saving keeps what the App has attached.
  it("does not ask for plugin resource types without plugins:read and resends the App's bindings unchanged", async () => {
    const workspaceEditor = {
      id: "9",
      attributes: {
        has_admin_access: true,
        rbac_enabled: true,
        permissions: [],
        workspaces: [{ id: 2, name: "W1", permissions: ["apps:read", "apps:write"] }],
      },
    };
    renderForm({ identity: workspaceEditor });
    await screen.findByDisplayValue("Sales bot");
    await waitFor(() => expect(pickerItems("model provider")).toEqual(["OpenAI"]));
    expect(picker("vector dbs")).toBeUndefined();

    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const [, body] = apiClient.patch.mock.calls[0];
    expect(body.data.attributes.plugin_resources).toEqual([
      { plugin_id: 3, resource_type_slug: "vector-db", instance_ids: ["i1"] },
    ]);
    const asked = apiClient.get.mock.calls.map(([url]) => url);
    expect(asked.filter((url) => url.startsWith("/plugin-resource-types"))).toEqual([]);
    clearIdentity();
  });

  // midsommar-clean-6bg5.74: the same holds when the form does ask and the
  // server refuses (the permissions the UI holds are stale, or the route's
  // rule changes): no picker, and the save still carries the App's bindings.
  it("resends the App's plugin resources unchanged when the resource type list answers 403", async () => {
    const forbidden = Object.assign(new Error("Request failed with status code 403"), {
      response: { status: 403, data: { errors: [{ title: "Forbidden" }] } },
    });
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url) =>
      url.startsWith("/plugin-resource-types") ? Promise.reject(forbidden) : base(url),
    );

    renderForm();
    await screen.findByDisplayValue("Sales bot");
    await waitFor(() => expect(pickerItems("model provider")).toEqual(["OpenAI"]));
    await waitFor(() =>
      expect(apiClient.get.mock.calls.map(([url]) => url)).toContain("/plugin-resource-types"),
    );
    expect(picker("vector dbs")).toBeUndefined();

    fireEvent.change(screen.getByDisplayValue("Sales bot"), { target: { value: "Sales bot 2" } });
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const [, body] = apiClient.patch.mock.calls[0];
    expect(body.data.attributes.name).toBe("Sales bot 2");
    expect(body.data.attributes.plugin_resources).toEqual([
      { plugin_id: 3, resource_type_slug: "vector-db", instance_ids: ["i1"] },
    ]);
  });

  // Model routers (Enterprise) are granted like model providers; the picker
  // only shows when there are routers or the app already holds one.
  it("binds model routers through model_router_ids", async () => {
    const withRouter = appPayload();
    withRouter.data.data.attributes.model_router_ids = [21];
    withRouter.data.data.attributes.model_routers = [{ id: 21, name: "Prod router", slug: "prod" }];
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, config) => {
      if (url === "/apps/5") return Promise.resolve(withRouter);
      if (url === "/model-routers") {
        return Promise.resolve({
          data: {
            data: [
              { id: "22", attributes: { name: "Batch router" } },
              { id: "21", attributes: { name: "Prod router" } },
            ],
          },
        });
      }
      return base(url, config);
    });

    renderForm();
    await waitForLoaded();
    await waitFor(() => expect(pickerItems("model router")).toEqual(["Prod router"]));
    fireEvent.click(within(picker("model router")).getByTestId("relationship-picker-add"));

    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(apiClient.patch.mock.calls[0][1].data.attributes.model_router_ids).toEqual([21, 22]);
  });

  it("hides the model router picker when there are none", async () => {
    renderForm();
    await waitForLoaded();
    expect(picker("model router")).toBeUndefined();
    expect(picker("semantic router")).toBeUndefined();
  });

  // Semantic routers (Enterprise) are granted the same way.
  it("binds semantic routers through semantic_router_ids", async () => {
    const withRouter = appPayload();
    withRouter.data.data.attributes.semantic_router_ids = [31];
    withRouter.data.data.attributes.semantic_routers = [{ id: 31, name: "Smart", slug: "smart", models: ["smart/auto"] }];
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, config) => {
      if (url === "/apps/5") return Promise.resolve(withRouter);
      if (url === "/semantic-routers") {
        return Promise.resolve({
          data: {
            data: [
              { id: "32", attributes: { name: "Support triage" } },
              { id: "31", attributes: { name: "Smart" } },
            ],
          },
        });
      }
      return base(url, config);
    });

    renderForm();
    await waitForLoaded();
    await waitFor(() => expect(pickerItems("semantic router")).toEqual(["Smart"]));
    expect(apiClient.get).toHaveBeenCalledWith("/semantic-routers", { params: { page: 1, page_size: 100 } });
    fireEvent.click(within(picker("semantic router")).getByTestId("relationship-picker-add"));

    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(apiClient.patch.mock.calls[0][1].data.attributes.semantic_router_ids).toEqual([31, 32]);
  });

  it("saves the picker selections in the unchanged id-array payload", async () => {
    renderForm();
    await waitForLoaded();

    fireEvent.click(within(picker("model provider")).getByTestId("relationship-picker-add"));
    fireEvent.click(within(picker("data source")).getByTestId("relationship-picker-add"));
    fireEvent.click(within(picker("tool")).getByTestId("relationship-picker-remove"));
    expect(pickerItems("model provider")).toEqual(["OpenAI", "Anthropic"]);

    fireEvent.click(screen.getByRole("button", { name: "Update app" }));

    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const [url, body] = apiClient.patch.mock.calls[0];
    expect(url).toBe("/apps/5");
    expect(body.data.attributes.llm_ids).toEqual([1, 2]);
    expect(body.data.attributes.datasource_ids).toEqual([3]);
    expect(body.data.attributes.tool_ids).toEqual([]);
    expect(body.data.attributes.plugin_resources).toEqual([
      { plugin_id: 3, resource_type_slug: "vector-db", instance_ids: ["i1"] },
    ]);
    expect(mockNavigate).toHaveBeenCalledWith("/admin/apps", expect.anything());
  });

  // Agent tracing (Enterprise): hidden and never sent while the feature is
  // off, so the stored overrides are kept; shown and sent when it is on.
  it("leaves the tracing overrides out when agent tracing is off", async () => {
    renderForm();
    await waitForLoaded();
    expect(screen.queryByTestId("tracing-settings-section")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(apiClient.patch.mock.calls[0][1].data.attributes).not.toHaveProperty("tracing");
  });

  it("sends the edited tracing overrides when agent tracing is on", async () => {
    mockFeatures = { feature_agent_tracing: true };
    renderForm();
    await waitForLoaded();
    expect(screen.getByTestId("tracing-settings-section")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText(/session idle timeout/i), { target: { value: "2h" } });
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(apiClient.patch.mock.calls[0][1].data.attributes.tracing).toEqual({
      content_mode: "redacted",
      session_idle_timeout: "2h",
    });
  });

  it("refuses an invalid tracing timeout before saving", async () => {
    mockFeatures = { feature_agent_tracing: true };
    renderForm();
    await waitForLoaded();
    fireEvent.change(screen.getByLabelText(/session idle timeout/i), { target: { value: "soon" } });
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    expect(await screen.findByText(/use a duration such as 30m/i)).toBeInTheDocument();
    expect(apiClient.patch).not.toHaveBeenCalled();
  });

  // F-03: the credential switch commits on click while the rest of the form
  // waits for Update. It stays that way, but says so, and must not count as
  // an unsaved change.
  it("labels the credential Active switch as immediate and keeps it out of the dirty state", async () => {
    renderForm({ withGuard: true });
    await waitForLoaded();
    await waitFor(() => expect(screen.getByTestId("credential-active-caption")).toHaveTextContent("Applies immediately"));
    expect(screen.getByTestId("registry-dirty")).toHaveTextContent("false");

    fireEvent.click(screen.getByRole("button", { name: "Credential Information" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Credentials active (approved)", hidden: true }));

    await waitFor(() =>
      expect(apiClient.patch).toHaveBeenCalledWith("/credentials/9", {
        data: { type: "credentials", attributes: { active: true } },
      }),
    );
    expect(screen.getByTestId("registry-dirty")).toHaveTextContent("false");
  });

  it("has a Cancel that returns to the list when clean, and registers edits with the guard", async () => {
    renderForm({ withGuard: true });
    await waitForLoaded();

    const cancel = screen.getByRole("button", { name: "Cancel" });
    fireEvent.click(cancel);
    expect(mockNavigate).toHaveBeenCalledWith("/admin/apps");
    expect(screen.getByTestId("registry-dirty")).toHaveTextContent("false");

    fireEvent.click(within(picker("model provider")).getByTestId("relationship-picker-add"));
    await waitFor(() => expect(screen.getByTestId("registry-dirty")).toHaveTextContent("true"));

    mockNavigate.mockClear();
    fireEvent.click(cancel);
    expect(mockNavigate).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog")).toBeInTheDocument();
  });

  it("starts clean on create and marks the form saved before redirecting", async () => {
    mockParams = {};
    renderForm({ withGuard: true });
    await waitFor(() => expect(picker("model provider")).toBeTruthy());
    expect(screen.getByTestId("registry-dirty")).toHaveTextContent("false");

    fireEvent.change(screen.getByLabelText(/^Name/), { target: { value: "New app" } });
    await waitFor(() => expect(screen.getByTestId("registry-dirty")).toHaveTextContent("true"));
    fireEvent.mouseDown(screen.getByLabelText(/User/));
    fireEvent.click(await screen.findByRole("option", { name: "Test Admin" }));
    fireEvent.click(within(picker("tool")).getByTestId("relationship-picker-add"));

    fireEvent.click(screen.getByRole("button", { name: "Add app" }));
    await waitFor(() => expect(apiClient.post).toHaveBeenCalled());
    expect(apiClient.post.mock.calls[0][1].data.attributes.tool_ids).toEqual([4]);
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/admin/apps", expect.anything()));
    expect(screen.getByTestId("registry-dirty")).toHaveTextContent("false");
  });
});

describe("AppForm team budgets (Enterprise)", () => {
  const teamReport = {
    team_id: 3,
    enabled: true,
    managed: true,
    monthly_budget: 100,
    default_app_allocation: 20,
    unallocated: 40,
  };

  beforeEach(() => {
    jest.clearAllMocks();
    mockParams = { id: "5" };
    mockFeatures = {};
    useEdition.mockReturnValue({ isEnterprise: true });
    const payload = appPayload();
    Object.assign(payload.data.data.attributes, { team_id: 3, monthly_budget: 20 });
    apiClient.get.mockImplementation((url) => {
      if (url === "/users") return Promise.resolve({ data: { data: users } });
      if (url === "/groups") {
        return Promise.resolve({
          data: { data: [{ id: "3", attributes: { name: "Engineering" } }, { id: "4", attributes: { name: "Ops" } }] },
        });
      }
      if (url === "/groups/3/budget") return Promise.resolve({ data: teamReport });
      if (url === "/apps/5") return Promise.resolve(payload);
      if (url === "/credentials/9") return Promise.resolve(credentialPayload(true));
      if (url === "/plugin-resource-types") return Promise.resolve({ data: { data: [] } });
      return Promise.resolve({ data: { data: [] } });
    });
    appToolAPI.listAvailableTools.mockResolvedValue({ data: { data: tools } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5" } } });
  });

  it("shows the team's pool and sends the team", async () => {
    renderForm();
    await screen.findByDisplayValue("Sales bot");
    await waitFor(() =>
      expect(screen.getByTestId("app-team-pool")).toHaveTextContent("Team pool: $40.00 of $100.00 unallocated"),
    );
    expect(screen.getByTestId("app-budget-help")).toHaveTextContent("Requests are refused once");

    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const [, body] = apiClient.patch.mock.calls[0];
    expect(body.data.attributes.team_id).toBe(3);
    expect(body.data.attributes.monthly_budget).toBe(20);
  });

  it("shows why the server refused an allocation", async () => {
    apiClient.patch.mockRejectedValue({
      response: { data: { errors: [{ detail: "allocation exceeds the team's unallocated budget: requested 90.00, 40.00 of the team budget is unallocated" }] } },
    });
    renderForm();
    await screen.findByDisplayValue("Sales bot");

    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    expect(await screen.findByText(/40.00 of the team budget is unallocated/)).toBeInTheDocument();
  });
});

// midsommar-clean-9u1j.6: a change to an app's tools, datasources or plugin
// resources by someone who is not a full administrator resets its attested
// guardrail capability; the form warns first, when a guardrail applies.
describe("AppForm guardrail capability reset", () => {
  let capability;
  beforeEach(() => {
    jest.clearAllMocks();
    mockParams = { id: "5" };
    mockFeatures = {};
    capability = { value: "read_only", effective: "read_only", guardrails_apply: true };
    useEdition.mockReturnValue({ isEnterprise: false });
    apiClient.get.mockImplementation((url) => {
      if (url === "/users") return Promise.resolve({ data: { data: users } });
      if (url === "/llms") return Promise.resolve({ data: { data: llms } });
      if (url === "/datasources") return Promise.resolve({ data: { data: datasources } });
      if (url === "/apps/5") return Promise.resolve(appPayload());
      if (url === "/apps/5/guardrail-capability") return Promise.resolve({ data: { data: capability } });
      if (url === "/credentials/9") return Promise.resolve(credentialPayload(false));
      if (url === "/plugin-resource-types") return Promise.resolve({ data: { data: resourceTypes } });
      if (url === "/plugin-resource-types/3/vector-db/instances") {
        return Promise.resolve({ data: { data: instances } });
      }
      return Promise.resolve({ data: { data: [] } });
    });
    appToolAPI.listAvailableTools.mockResolvedValue({ data: { data: tools } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5", attributes: {} } } });
  });

  const capabilityLoaded = () =>
    waitFor(() => expect(apiClient.get).toHaveBeenCalledWith("/apps/5/guardrail-capability"));

  it("warns before a tool change clears the attested capability", async () => {
    renderForm();
    await waitForLoaded();
    await capabilityLoaded();
    fireEvent.click(within(picker("tool")).getByTestId("relationship-picker-remove"));
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));

    expect(await screen.findByText("Reset the guardrail capability?")).toBeInTheDocument();
    expect(apiClient.patch).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Save anyway" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
  });

  it("does not warn when the resources are unchanged or no guardrail applies", async () => {
    renderForm();
    await waitForLoaded();
    await capabilityLoaded();
    fireEvent.click(within(picker("model provider")).getByTestId("relationship-picker-add"));
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(screen.queryByText("Reset the guardrail capability?")).not.toBeInTheDocument();
  });

  it("says nothing when no guardrail applies to the app", async () => {
    capability = { value: "read_only", effective: "read_only", guardrails_apply: false };
    renderForm();
    await waitForLoaded();
    await capabilityLoaded();
    fireEvent.click(within(picker("tool")).getByTestId("relationship-picker-remove"));
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    expect(screen.queryByText("Reset the guardrail capability?")).not.toBeInTheDocument();
  });

  it("tells the editor after the save when the capability was reset", async () => {
    capability = { value: "", effective: "acting", guardrails_apply: true };
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5", attributes: { guardrail_capability_reset: true } } } });
    renderForm();
    await waitForLoaded();
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() =>
      expect(mockNavigate).toHaveBeenCalledWith("/admin/apps", {
        state: { snackbar: expect.objectContaining({ severity: "warning", message: expect.stringMatching(/guardrail capability was reset/) }) },
      })
    );
  });
});

// An agent App (TAS-118, znqr.300): the same form with the agent's type and
// minimum assurance, opened from the Agents page.
describe("AppForm for an agent", () => {
  const loadAgent = (attributes) => {
    const payload = appPayload();
    Object.assign(payload.data.data.attributes, { kind: "agent", owner_type: "user", agent_status: "active", ...attributes });
    return payload;
  };
  let loaded;

  beforeEach(() => {
    jest.clearAllMocks();
    jest.useRealTimers();
    mockParams = {};
    mockFeatures = {};
    useEdition.mockReturnValue({ isEnterprise: true });
    loaded = loadAgent({ agent_type: "coding", min_assurance: "jwt", may_assert_subject: true });
    apiClient.get.mockImplementation((url) => {
      if (url === "/users") return Promise.resolve({ data: { data: users } });
      if (url === "/llms") return Promise.resolve({ data: { data: llms } });
      if (url === "/datasources") return Promise.resolve({ data: { data: datasources } });
      if (url === "/apps/5") return Promise.resolve(loaded);
      if (url === "/credentials/9") return Promise.resolve(credentialPayload(true));
      return Promise.resolve({ data: { data: [] } });
    });
    appToolAPI.listAvailableTools.mockResolvedValue({ data: { data: tools } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5" } } });
    apiClient.post.mockResolvedValue({ data: { data: { id: "6" } } });
  });

  const fillNew = async () => {
    await waitFor(() => expect(picker("model provider")).toBeTruthy());
    fireEvent.change(screen.getByLabelText(/^Name/), { target: { value: "release-bot" } });
    fireEvent.mouseDown(screen.getByLabelText(/Owner/));
    fireEvent.click(await screen.findByRole("option", { name: "Test Admin" }));
    fireEvent.change(screen.getByTestId("agent-type"), { target: { value: " coding " } });
  };
  const pickAssurance = async (name) => {
    fireEvent.mouseDown(screen.getByTestId("agent-assurance"));
    fireEvent.click(await screen.findByRole("option", { name }));
  };
  const submit = () => fireEvent.click(screen.getByRole("button", { name: "Add agent" }));

  it("creates an agent with its access and budget and opens its page", async () => {
    renderForm({ kind: "agent" });
    await fillNew();
    await pickAssurance("Attested");
    ["model provider", "data source", "tool"].forEach((label) =>
      fireEvent.click(within(picker(label)).getByTestId("relationship-picker-add")),
    );
    submit();
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/apps", expect.anything()));
    expect(apiClient.post.mock.calls[0][1].data.attributes).toMatchObject({
      kind: "agent",
      name: "release-bot",
      user_id: 1,
      agent_type: "coding",
      min_assurance: "attested",
      llm_ids: [2],
      datasource_ids: [3],
      tool_ids: [4],
      monthly_budget: null,
    });
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/admin/agent-identities/6", expect.anything()));
  });

  it("asks for the owner and goes back to the agents", async () => {
    renderForm({ kind: "agent" });
    await waitFor(() => expect(picker("model provider")).toBeTruthy());
    expect(screen.getByRole("link", { name: "Back to agent identities" })).toHaveAttribute("href", "/admin/agent-identities");
    fireEvent.change(screen.getByLabelText(/^Name/), { target: { value: "release-bot" } });
    submit();
    expect(await screen.findByText("Owner is required")).toBeInTheDocument();
    expect(apiClient.post).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(mockNavigate).toHaveBeenCalledWith("/admin/agent-identities");
  });

  it("does not show or send the minimum assurance in the Community Edition", async () => {
    useEdition.mockReturnValue({ isEnterprise: false });
    renderForm({ kind: "agent" });
    await fillNew();
    expect(screen.queryByTestId("agent-assurance")).not.toBeInTheDocument();
    submit();
    await waitFor(() => expect(apiClient.post).toHaveBeenCalled());
    const { attributes } = apiClient.post.mock.calls[0][1].data;
    expect(attributes).toMatchObject({ kind: "agent", agent_type: "coding" });
    expect(attributes).not.toHaveProperty("min_assurance");
  });

  it.each([
    [402, "Identity requirements need the Enterprise Edition", undefined, false],
    [409, "These Microgateways do not enforce identity requirements: edge-old.", [{ edge_id: "edge-old" }], true],
  ])("shows a %s refusal; one that names Microgateways stays", async (status, detail, edges, stays) => {
    apiClient.post.mockRejectedValue({ response: { status, data: { errors: [{ detail }], edges } } });
    renderForm({ kind: "agent" });
    await fillNew();
    await pickAssurance("JWT");
    jest.useFakeTimers();
    submit();
    expect(await screen.findByText(detail)).toBeInTheDocument();
    // The auto-hide, then the exit transition.
    act(() => jest.advanceTimersByTime(10000));
    act(() => jest.advanceTimersByTime(1000));
    expect(screen.queryAllByText(detail)).toHaveLength(stays ? 1 : 0);
    jest.useRealTimers();
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it("edits an existing agent's fields without sending its kind", async () => {
    mockParams = { id: "5" };
    renderForm();
    await screen.findByDisplayValue("Sales bot");
    expect(screen.getByTestId("agent-type")).toHaveValue("coding");
    await pickAssurance("None");
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const { attributes } = apiClient.patch.mock.calls[0][1].data;
    expect(attributes).toMatchObject({ agent_type: "coding", min_assurance: "" });
    ["may_assert_subject", "assert_subject_pattern"].forEach((k) => expect(attributes).not.toHaveProperty(k));
    expect(attributes).not.toHaveProperty("kind");
  });

  it("does not offer to change a project's member agent", async () => {
    mockParams = { id: "5" };
    loaded = loadAgent({ agent_type: "coding", min_assurance: "jwt", project_id: 4, managed_by_project: true });
    renderForm();
    await screen.findByDisplayValue("Sales bot");
    expect(screen.getByTestId("agent-type")).toBeDisabled();
    expect(screen.getByTestId("agent-assurance")).toHaveAttribute("aria-disabled", "true");
  });

  it("shows and sends no agent fields for an ordinary App", async () => {
    mockParams = { id: "5" };
    loaded = appPayload();
    loaded.data.data.attributes.kind = "app";
    renderForm();
    await screen.findByDisplayValue("Sales bot");
    expect(screen.queryByTestId("agent-type")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Update app" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const { attributes } = apiClient.patch.mock.calls[0][1].data;
    ["agent_type", "min_assurance"].forEach((k) => expect(attributes).not.toHaveProperty(k));
  });
});
