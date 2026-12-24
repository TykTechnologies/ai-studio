import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../../utils/testTheme";
import apiClient from "../../../utils/apiClient";
import RateLimitsDrawer from "./RateLimitsDrawer";
import RateLimitsSection from "./RateLimitsSection";
import RateLimitRuleForm from "./RateLimitRuleForm";
import { PermissionsProvider } from "../../../context/PermissionsContext";
import { clearIdentity } from "../../../utils/identityStore";
import {
  validateRule,
  newRule,
  fromFormRule,
  toFormRule,
  literalModelName,
  rateLimitModelOptions,
  toggleDimension,
  llmSlug,
  ruleWarnings,
} from "./rateLimitRules";

jest.mock("../../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), put: jest.fn() },
}));

const stored = [
  {
    id: 1, name: "Per app", enabled: true, action: "enforce", limit_type: "requests", limit_value: 100,
    window_seconds: 60, models: ["gpt-4o"], match: {}, dimensions: ["app_id"], counter_group: "g1", position: 0,
  },
  {
    id: 2, name: "In flight", enabled: true, action: "log", limit_type: "concurrent", limit_value: 5,
    window_seconds: 0, models: [], match: { user_id: "7" }, dimensions: ["global"], counter_group: "g2", position: 1,
  },
];

const ruleSet = (rules, version = 3) => ({ data: { data: { llm_id: 4, version, rules } } });

const renderDrawer = (props = {}) =>
  render(
    <ThemeProvider theme={testTheme}>
      <RateLimitsDrawer open llmId="4" llmName="GPT" modelOptions={["gpt-4o", "gpt-4o-mini"]} {...props} />
    </ThemeProvider>,
  );

const rows = () => screen.getAllByTestId("rate-limit-rule");

describe("RateLimitsDrawer", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockResolvedValue(ruleSet(stored));
    apiClient.put.mockImplementation((url, body) =>
      Promise.resolve(ruleSet(body.rules.map((r, i) => ({ ...r, id: r.id || 10 + i, position: i })), body.version + 1)),
    );
  });

  it("lists the LLM's rules in evaluation order", async () => {
    renderDrawer();
    expect(await screen.findByText("Per app")).toBeInTheDocument();
    expect(apiClient.get).toHaveBeenCalledWith("/llms/4/rate-limit-rules");
    expect(within(rows()[0]).getByText("Per app")).toBeInTheDocument();
    expect(within(rows()[0]).getByText(/100 requests per 60 s by App/)).toBeInTheDocument();
    expect(within(rows()[1]).getByText("Log only")).toBeInTheDocument();
    expect(within(rows()[1]).getByText(/5 in flight/)).toBeInTheDocument();
    expect(within(rows()[1]).getByText("When user_id = 7")).toBeInTheDocument();
  });

  it("starts below the top nav so its heading is not hidden", async () => {
    renderDrawer();
    await screen.findByText("Per app");
    expect(screen.getByTestId("rate-limits-drawer")).toHaveStyle({
      top: "var(--studio-header-height)",
      height: "calc(100% - var(--studio-header-height))",
    });
    expect(screen.getByRole("heading", { name: "Rate limits" })).toBeVisible();
  });

  it("reorders, disables and deletes, then saves the whole set with the version", async () => {
    renderDrawer();
    await screen.findByText("Per app");
    expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();

    fireEvent.click(screen.getByRole("button", { name: "Move In flight up" }));
    expect(within(rows()[0]).getByText("In flight")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("checkbox", { name: "Enable Per app" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(apiClient.put).toHaveBeenCalled());
    const [url, body] = apiClient.put.mock.calls[0];
    expect(url).toBe("/llms/4/rate-limit-rules");
    expect(body.version).toBe(3);
    expect(body.rules.map((r) => [r.id, r.enabled])).toEqual([[2, true], [1, false]]);
    expect(body.rules[0]).not.toHaveProperty("counter_group");
    await waitFor(() => expect(screen.getByRole("button", { name: "Save" })).toBeDisabled());

    fireEvent.click(screen.getByRole("button", { name: "Delete Per app" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(apiClient.put).toHaveBeenCalledTimes(2));
    const second = apiClient.put.mock.calls[1][1];
    expect(second.version).toBe(4);
    expect(second.rules.map((r) => r.id)).toEqual([2]);
  });

  it("adds a rule through the form, checking it first", async () => {
    renderDrawer();
    await screen.findByText("Per app");
    fireEvent.click(screen.getByRole("button", { name: "Add rate limit" }));
    const dialog = await screen.findByRole("dialog", { name: "Add rate limit" });

    fireEvent.click(within(dialog).getByRole("button", { name: "Apply" }));
    expect(within(dialog).getByText("Name is required")).toBeInTheDocument();
    expect(within(dialog).getByText("Limit must be a whole number above 0")).toBeInTheDocument();

    fireEvent.change(within(dialog).getByLabelText(/Name/), { target: { value: "Tokens per user" } });
    fireEvent.change(within(dialog).getByRole("spinbutton", { name: /^Limit/ }), { target: { value: "5000" } });
    fireEvent.change(within(dialog).getByRole("spinbutton", { name: /Window/ }), { target: { value: "5" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Apply" }));
    expect(within(dialog).getByText("Window must be between 10 and 3600 seconds")).toBeInTheDocument();
    fireEvent.change(within(dialog).getByRole("spinbutton", { name: /Window/ }), { target: { value: "120" } });
    fireEvent.click(within(dialog).getByRole("checkbox", { name: "User (App owner)" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Apply" }));

    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Add rate limit" })).not.toBeInTheDocument());
    expect(rows()).toHaveLength(3);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(apiClient.put).toHaveBeenCalled());
    const added = apiClient.put.mock.calls[0][1].rules[2];
    expect(added).toEqual({
      name: "Tokens per user", enabled: true, action: "enforce", limit_type: "requests", limit_value: 5000,
      window_seconds: 120, models: [], match: {}, dimensions: ["app_id", "user_id"],
    });
  });

  describe("limits by the caller's identity", () => {
    const byUser = { ...stored[0], id: 5, name: "Per signed-in user", dimensions: ["identity_user_id"] };
    const withEdges = (rules, answer) => {
      const res = ruleSet(rules);
      Object.assign(
        res.data.data,
        answer || {
          some_edges_without_identity_limits: true,
          edges_without_identity_limits: [{ edge_id: "edge-old", namespace: "", version: "v2.3.1", status: "connected" }],
        },
      );
      return res;
    };

    it.each([
      ["some, not named (no edges:read)", true, /^Some connected Microgateways are too old/],
      ["not known", null, /^Could not check whether every connected Microgateway/],
      ["none", false, null],
    ])("warns without names: %s", async (_, some, text) => {
      apiClient.get.mockResolvedValue(withEdges([byUser], { some_edges_without_identity_limits: some }));
      renderDrawer();
      await screen.findByText("Per signed-in user");
      if (text) await screen.findByText(text);
      expect(screen.queryAllByText(/skip those rules/)).toHaveLength(text ? 1 : 0);
    });

    it("names the Microgateways that skip an enabled rule", async () => {
      apiClient.get.mockResolvedValue(withEdges([byUser]));
      renderDrawer();
      expect(await screen.findByText(/skip those rules: edge-old/)).toBeInTheDocument();
      fireEvent.click(screen.getByRole("checkbox", { name: "Enable Per signed-in user" }));
      expect(screen.queryByText(/skip those rules/)).not.toBeInTheDocument();
    });

    it("warns for a match condition, and not for other rules", async () => {
      apiClient.get.mockResolvedValue(withEdges(stored));
      const { unmount } = renderDrawer();
      await screen.findByText("Per app");
      expect(screen.queryByText(/skip those rules/)).not.toBeInTheDocument();
      unmount();
      apiClient.get.mockResolvedValue(withEdges([{ ...stored[0], match: { agent_type: "codex" } }]));
      renderDrawer();
      expect(await screen.findByText(/skip those rules: edge-old/)).toBeInTheDocument();
    });

    it("says in the form which requests the rule does not cover", async () => {
      renderDrawer();
      await screen.findByText("Per app");
      fireEvent.click(screen.getByRole("button", { name: "Add rate limit" }));
      const dialog = await screen.findByRole("dialog", { name: "Add rate limit" });
      expect(within(dialog).queryByText(/applies only/, { selector: ".MuiAlert-message" })).not.toBeInTheDocument();
      fireEvent.click(within(dialog).getByRole("checkbox", { name: "Agent type" }));
      expect(within(dialog).getByText(/only where the agent type is verified/)).toBeInTheDocument();
      fireEvent.click(within(dialog).getByRole("checkbox", { name: "Signed-in user" }));
      expect(within(dialog).getByText(/a project member.s key.*Requests with another App key are not limited/)).toBeInTheDocument();
    });
  });

  it("has no window field for a concurrent limit", async () => {
    render(
      <ThemeProvider theme={testTheme}>
        <RateLimitRuleForm open rule={{ ...newRule(), limit_type: "concurrent" }} onSave={jest.fn()} onCancel={jest.fn()} />
      </ThemeProvider>,
    );
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByRole("spinbutton", { name: /Window/ })).not.toBeInTheDocument();
    expect(within(dialog).getByRole("spinbutton", { name: /^Limit/ })).toBeInTheDocument();
  });

  it("shows the API's validation error", async () => {
    apiClient.put.mockRejectedValue({
      response: { status: 400, data: { errors: [{ title: "Bad Request", detail: 'invalid rate limit configuration: rule 1 ("Per app"): invalid dimension: x' }] } },
    });
    renderDrawer();
    await screen.findByText("Per app");
    fireEvent.click(screen.getByRole("checkbox", { name: "Enable Per app" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText(/rule 1 \("Per app"\): invalid dimension: x/)).toBeInTheDocument();
  });

  it("on a conflict keeps the edits and offers a reload", async () => {
    apiClient.put.mockRejectedValue({ response: { status: 409, data: { errors: [{ title: "Conflict" }] } } });
    renderDrawer();
    await screen.findByText("Per app");
    fireEvent.click(screen.getByRole("button", { name: "Delete Per app" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    expect(await screen.findByText(/Someone else changed these rate limits/)).toBeInTheDocument();
    expect(screen.queryByText("Per app")).not.toBeInTheDocument();
    expect(rows()).toHaveLength(1);

    apiClient.get.mockResolvedValue(ruleSet([...stored, { ...stored[0], id: 9, name: "Added elsewhere" }], 5));
    fireEvent.click(screen.getByRole("button", { name: "Reload" }));
    expect(await screen.findByText("Added elsewhere")).toBeInTheDocument();
    expect(screen.queryByText(/Someone else changed/)).not.toBeInTheDocument();
    expect(rows()).toHaveLength(3);
  });

  it("asks before closing with unsaved edits", async () => {
    const onClose = jest.fn();
    renderDrawer({ onClose });
    await screen.findByText("Per app");
    fireEvent.click(screen.getByRole("button", { name: "Close rate limits" }));
    expect(onClose).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole("button", { name: "Delete Per app" }));
    fireEvent.click(screen.getByRole("button", { name: "Close rate limits" }));
    const dialog = await screen.findByRole("dialog", { name: "Discard unsaved changes?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Keep editing" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Discard unsaved changes?" })).not.toBeInTheDocument());
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(rows()).toHaveLength(1);

    fireEvent.click(screen.getByRole("button", { name: "Close rate limits" }));
    fireEvent.click(within(await screen.findByRole("dialog", { name: "Discard unsaved changes?" })).getByRole("button", { name: "Discard" }));
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("with startAdding, opens the add form only once the rules have loaded", async () => {
    let resolveGet;
    apiClient.get.mockReturnValue(new Promise((resolve) => (resolveGet = resolve)));
    renderDrawer({ startAdding: true });
    expect(screen.queryByRole("dialog", { name: "Add rate limit" })).not.toBeInTheDocument();

    resolveGet(ruleSet(stored));
    const dialog = await screen.findByRole("dialog", { name: "Add rate limit" });
    fireEvent.change(within(dialog).getByLabelText(/Name/), { target: { value: "Early" } });
    fireEvent.change(within(dialog).getByRole("spinbutton", { name: /^Limit/ }), { target: { value: "10" } });
    fireEvent.click(within(dialog).getByRole("checkbox", { name: "User (App owner)" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Add rate limit" })).not.toBeInTheDocument());
    expect(rows()).toHaveLength(3);
    expect(within(rows()[2]).getByText("Early")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeEnabled();
  });

  it("is read-only without LLM write", async () => {
    renderDrawer({ readOnly: true });
    await screen.findByText("Per app");
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add rate limit" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Delete/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: /Enable/ })).not.toBeInTheDocument();
  });
});

describe("RateLimitsSection", () => {
  const identity = (permissions) => ({
    id: "9",
    attributes: { is_admin: false, has_admin_access: true, rbac_enabled: true, permissions },
  });
  const renderSection = (permissions) =>
    render(
      <ThemeProvider theme={testTheme}>
        <PermissionsProvider identity={identity(permissions)}>
          <RateLimitsSection llmId="4" llmName="GPT" />
        </PermissionsProvider>
      </ThemeProvider>,
    );

  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    apiClient.get.mockResolvedValue(ruleSet(stored));
  });

  it("counts the rules and opens the drawer to manage them", async () => {
    renderSection(["llms:read", "llms:write"]);
    expect(await screen.findByText("2 rate limits.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add rate limit" })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Manage rate limits" }));
    expect(await screen.findByRole("button", { name: "Add rate limit" })).toBeInTheDocument();
  });

  it("offers a read-only view without LLM write", async () => {
    renderSection(["llms:read"]);
    fireEvent.click(await screen.findByRole("button", { name: "View rate limits" }));
    expect(await screen.findByText("Per app")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add rate limit" })).not.toBeInTheDocument();
  });

  it("offers Add rate limit when there are none, opening straight into the form", async () => {
    apiClient.get.mockResolvedValue(ruleSet([]));
    renderSection(["llms:read", "llms:write"]);
    expect(await screen.findByText("No rate limits.")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Add rate limit" }));
    const dialog = await screen.findByRole("dialog", { name: "Add rate limit" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Add rate limit" })).not.toBeInTheDocument());
    expect(screen.getByText("No rate limits on this LLM.")).toBeInTheDocument();
  });

  it("opens Manage rate limits without the form, and has no add button once rules exist", async () => {
    apiClient.get.mockResolvedValue(ruleSet([]));
    renderSection(["llms:read", "llms:write"]);
    fireEvent.click(await screen.findByRole("button", { name: "Manage rate limits" }));
    expect(await screen.findByText("No rate limits on this LLM.")).toBeInTheDocument();
    expect(screen.queryByRole("dialog", { name: "Add rate limit" })).not.toBeInTheDocument();
  });

  it("shows no add button to read-only users", async () => {
    apiClient.get.mockResolvedValue(ruleSet([]));
    renderSection(["llms:read"]);
    expect(await screen.findByText("No rate limits.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add rate limit" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "View rate limits" })).toBeInTheDocument();
  });

  it("takes the count from the drawer's save, with no fetch on close", async () => {
    apiClient.put.mockImplementation((url, body) => Promise.resolve(ruleSet(body.rules, body.version + 1)));
    renderSection(["llms:read", "llms:write"]);
    expect(await screen.findByText("2 rate limits.")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Manage rate limits" }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete Per app" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("1 rate limit.")).toBeInTheDocument();
    const fetches = apiClient.get.mock.calls.length;
    fireEvent.click(screen.getByRole("button", { name: "Close rate limits" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument());
    expect(apiClient.get).toHaveBeenCalledTimes(fetches);
    expect(screen.getByText("1 rate limit.")).toBeInTheDocument();
  });
});

describe("validateRule", () => {
  const valid = { ...newRule(), name: "r", limit_value: "10" };

  it("accepts a valid rule and maps it for the API", () => {
    expect(validateRule(valid)).toEqual({});
    const rule = toFormRule({ ...fromFormRule(valid), match: { app_id: "3" } });
    expect(rule.match).toEqual([{ key: "app_id", value: "3" }]);
    expect(fromFormRule(rule).match).toEqual({ app_id: "3" });
  });

  it("refuses what the API refuses", () => {
    expect(validateRule({ ...valid, dimensions: [] })).toHaveProperty("dimensions");
    expect(validateRule({ ...valid, match: [{ key: "app_id", value: " " }] })).toHaveProperty("match");
    expect(validateRule({ ...valid, match: [{ key: "app_id", value: "1" }, { key: "app_id", value: "2" }] })).toHaveProperty("match");
    expect(validateRule({ ...valid, limit_value: "1.5" })).toHaveProperty("limit_value");
    expect(validateRule({ ...valid, limit_type: "concurrent", window_seconds: 0 })).toEqual({});
    expect(fromFormRule({ ...valid, limit_type: "concurrent" }).window_seconds).toBe(0);
  });
});

describe("model suggestions", () => {
  it("offers literal names only, never a regex", () => {
    expect(literalModelName("^gpt-4o$")).toBe("gpt-4o");
    expect(literalModelName("gpt-4o-mini")).toBe("gpt-4o-mini");
    expect(literalModelName("^gpt-3.5-turbo$")).toBe("gpt-3.5-turbo");
    expect(literalModelName("^claude-3\\.5-sonnet$")).toBe("claude-3.5-sonnet");
    expect(literalModelName("^gpt-4.*$")).toBeNull();
    expect(literalModelName("gpt-4o|gpt-4o-mini")).toBeNull();
    expect(literalModelName("^claude-[0-9]$")).toBeNull();
    expect(literalModelName("^o\\d$")).toBeNull();
    expect(literalModelName("^$")).toBeNull();

    expect(
      rateLimitModelOptions({
        default_model: "gpt-4o",
        selectable_models: ["us.anthropic.claude-sonnet-4"],
        allowed_models: ["^gpt-4o$", "^gpt-4o-mini$", "^gpt-4.*$"],
      }),
    ).toEqual(["gpt-4o", "us.anthropic.claude-sonnet-4", "gpt-4o-mini"]);
  });
});

describe("rule form guidance", () => {
  const renderForm = (rule, llm = { name: "GPT 4o", hasAllowedModels: true }) =>
    render(
      <ThemeProvider theme={testTheme}>
        <RateLimitRuleForm open rule={rule} llm={llm} modelOptions={["gpt-4o"]} onSave={jest.fn()} onCancel={jest.fn()} />
      </ThemeProvider>,
    );
  const checkbox = (name) => screen.getByRole("checkbox", { name });

  it("explains Models and the counting split", () => {
    renderForm(newRule());
    expect(screen.getByText(/Which requested models the rule applies to \(a filter\)/)).toBeInTheDocument();
    expect(screen.getByText(/How the limit is split/)).toBeInTheDocument();
  });

  it("makes Global exclusive", () => {
    renderForm(newRule());
    expect(checkbox("App")).toBeChecked();
    fireEvent.click(checkbox("Global (one counter)"));
    expect(checkbox("Global (one counter)")).toBeChecked();
    expect(checkbox("App")).not.toBeChecked();
    fireEvent.click(checkbox("Requested model"));
    expect(checkbox("Requested model")).toBeChecked();
    expect(checkbox("Global (one counter)")).not.toBeChecked();

    expect(toggleDimension(["app_id", "model"], "global")).toEqual(["global"]);
    expect(toggleDimension(["global"], "user_id")).toEqual(["user_id"]);
    expect(toggleDimension(["global", "app_id"], "global")).toEqual(["app_id"]);
  });

  it("offers LLM as a dimension only on rules that already have it", () => {
    const { unmount } = renderForm(newRule());
    expect(screen.queryByRole("checkbox", { name: "LLM" })).not.toBeInTheDocument();
    unmount();
    renderForm(toFormRule({ ...fromFormRule({ ...newRule(), name: "x", limit_value: "1" }), dimensions: ["llm_slug"] }));
    expect(checkbox("LLM")).toBeChecked();
  });

  it("labels User as the App owner and says what an API key match value is", () => {
    renderForm({ ...newRule(), match: [{ key: "api_key", value: "" }] });
    expect(checkbox("User (App owner)")).toBeInTheDocument();
    expect(screen.getByText(/SHA-256 hex of the credential/)).toBeInTheDocument();
  });

  it("warns about rules that never apply", () => {
    renderForm({ ...newRule(), models: ["gpt-4o"], match: [{ key: "llm_slug", value: "other" }, { key: "model", value: "gpt-4o-mini" }] });
    expect(screen.getByText(/this LLM's slug is "gpt-4o", so the rule never applies/)).toBeInTheDocument();
    expect(screen.getByText(/"gpt-4o-mini" is not in Models/)).toBeInTheDocument();
  });

  it("warns about per-model counting on an LLM with no allowed models", () => {
    renderForm({ ...newRule(), dimensions: ["model"] }, { name: "GPT", hasAllowedModels: false });
    expect(screen.getByText(/each name gets its own counter/)).toBeInTheDocument();
  });

  it("computes warnings only when sure", () => {
    const rule = (over) => ({ ...newRule(), ...over });
    expect(llmSlug("GPT-4o (EU)")).toBe("gpt-4o-eu");
    expect(llmSlug("A & B")).toBeNull(); // gosimple/slug: "a-and-b"
    expect(llmSlug("my_llm")).toBeNull(); // gosimple/slug keeps "_"
    expect(llmSlug("Café")).toBeNull();
    expect(ruleWarnings(rule({ match: [{ key: "llm_slug", value: "gpt-4o-eu" }] }), { name: "GPT-4o (EU)" })).toEqual([]);
    expect(ruleWarnings(rule({ match: [{ key: "llm_slug", value: "x" }] }), { name: "A & B" })).toEqual([]);
    expect(ruleWarnings(rule({ match: [{ key: "model", value: "m" }] }), {})).toEqual([]); // empty Models: every model
    expect(ruleWarnings(rule({ dimensions: ["model"], models: ["a"] }), { hasAllowedModels: false })).toEqual([]);
    expect(ruleWarnings(rule({ dimensions: ["model"] }), { hasAllowedModels: undefined })).toEqual([]);
  });
});
