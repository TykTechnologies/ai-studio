import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import { MemoryRouter } from "react-router-dom";
import GuardrailConfigForm, {
  alertEventFrom,
  backstopMinScoreError,
  budgetErrors,
  effectiveToolAction,
  effectiveToolCallAction,
  effectiveToolDefinitionAction,
  emptyGuardrailConfig,
  scansToolCalls,
  scansToolResults,
  shadowAllowed,
} from "./GuardrailConfigForm";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn() },
}));

let mockEdition = null;
jest.mock("../../context/EditionContext", () => ({
  useEditionOptional: () => mockEdition,
}));

const apiClient = require("../../utils/apiClient").default;

const providers = [
  {
    name: "builtin",
    display_name: "Built-in pattern library",
    description: "Runs in-process.",
    redacts: true,
    local: true,
    available: true,
    detectors: [
      { name: "secrets", category: "secrets", label: "Credentials and API keys" },
      { name: "pii", category: "pii", label: "Personal data" },
    ],
    connection_fields: [],
  },
  {
    name: "azure_content_safety",
    display_name: "Azure AI Content Safety",
    description: "Prompt Shields and moderation.",
    redacts: false,
    available: false,
    detectors: [
      { name: "prompt_attack", category: "injection", label: "Prompt Shields" },
      { name: "Hate", category: "moderation", label: "Hate", has_threshold: true, threshold_hint: "severity 0..6" },
    ],
    connection_fields: [
      { name: "endpoint", label: "Endpoint", required: true, example: "https://x" },
      { name: "api_key", label: "Subscription key", required: true, secret: true },
    ],
  },
  {
    name: "http",
    display_name: "HTTP classifier",
    description: "Your own service.",
    redacts: true,
    available: true,
    open_detectors: true,
    detectors: [],
    connection_fields: [
      { name: "endpoint", label: "Endpoint URL", required: true, example: "https://x" },
      { name: "templates", label: "Reads trusted prompt templates", description: "Runs the backstop itself.", boolean: true },
    ],
  },
];

// A stateful harness: the form is controlled, so the test must feed changes
// back in the way FilterForm does.
const Harness = ({ initial, responseFilter = false, onChange = () => {}, filterName = "" }) => {
  const [value, setValue] = React.useState(initial);
  return (
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
      <GuardrailConfigForm
        value={value}
        responseFilter={responseFilter}
        filterName={filterName}
        onChange={(next) => {
          setValue(next);
          onChange(next);
        }}
      />
      </MemoryRouter>
    </ThemeProvider>
  );
};

describe("GuardrailConfigForm", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockEdition = null;
    apiClient.get.mockResolvedValue({ data: providers });
  });

  it("lists the built-in provider's detectors and toggles them into the config", async () => {
    const onChange = jest.fn();
    render(<Harness initial={emptyGuardrailConfig()} onChange={onChange} />);

    const secrets = await screen.findByTestId("guardrail-detector-secrets");
    fireEvent.click(secrets);
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ detectors: [{ name: "secrets" }] }));

    fireEvent.click(screen.getByTestId("guardrail-detector-pii"));
    expect(onChange).toHaveBeenLastCalledWith(
      expect.objectContaining({ detectors: [{ name: "secrets" }, { name: "pii" }] })
    );

    fireEvent.click(screen.getByTestId("guardrail-detector-secrets"));
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ detectors: [{ name: "pii" }] }));
  });

  it("switching provider resets detectors and shows its connection fields", async () => {
    const onChange = jest.fn();
    render(
      <Harness initial={{ ...emptyGuardrailConfig(), detectors: [{ name: "secrets" }] }} onChange={onChange} />
    );
    await screen.findByTestId("guardrail-detector-secrets");

    fireEvent.change(screen.getByTestId("guardrail-provider"), { target: { value: "azure_content_safety" } });

    await waitFor(() => expect(screen.getByTestId("guardrail-connection-endpoint")).toBeInTheDocument());
    expect(onChange).toHaveBeenLastCalledWith(
      expect.objectContaining({ provider: "azure_content_safety", detectors: [], connection: {} })
    );
    expect(screen.getByText(/not implemented in this edition/i)).toBeInTheDocument();

    fireEvent.change(screen.getByTestId("guardrail-connection-api_key"), { target: { value: "$SECRET/ACS" } });
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ connection: { api_key: "$SECRET/ACS" } }));
  });

  it("masks secret connection fields like an LLM's API key", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "azure_content_safety" }} />);
    const endpoint = await screen.findByTestId("guardrail-connection-endpoint");
    expect(endpoint).toHaveAttribute("type", "text");
    expect(screen.getByTestId("guardrail-connection-api_key")).toHaveAttribute("type", "password");
  });

  it("records a threshold for a detector that has one", async () => {
    const onChange = jest.fn();
    render(
      <Harness
        initial={{ ...emptyGuardrailConfig(), provider: "azure_content_safety", detectors: [{ name: "Hate" }] }}
        onChange={onChange}
      />
    );
    const threshold = await screen.findByTestId("guardrail-threshold-Hate");
    fireEvent.change(threshold, { target: { value: "2" } });
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ detectors: [{ name: "Hate", threshold: 2 }] }));
  });

  it("disables redact for a provider that cannot rewrite text", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "azure_content_safety" }} />);
    await screen.findByTestId("guardrail-connection-endpoint");

    // Open the action select and check the redact option is disabled.
    fireEvent.mouseDown(screen.getByLabelText(/on detection/i));
    const redact = await screen.findByRole("option", { name: /redact/i });
    expect(redact).toHaveAttribute("aria-disabled", "true");
  });

  it("explains that redact degrades to log on a response filter", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), on_detect: "redact" }} responseFilter />);
    await screen.findByTestId("guardrail-detector-secrets");
    expect(screen.getByTestId("guardrail-response-redact-warning")).toHaveTextContent(/does not change responses/i);
    // Nothing is rewritten on a response, so there is no style to choose.
    expect(screen.queryByLabelText(/redaction style/i)).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/messages to inspect/i)).not.toBeInTheDocument();
  });

  // Both selects used to render blank until a value was chosen: the default
  // option has value "" and MUI hides that without displayEmpty.
  it("shows the default scope and fail-mode labels for an empty request-filter config", async () => {
    render(<Harness initial={emptyGuardrailConfig()} />);
    await screen.findByTestId("guardrail-detector-secrets");
    expect(screen.getByText("All user messages (default)")).toBeInTheDocument();
    expect(screen.getByText("Block the request (default)")).toBeInTheDocument();
    expect(screen.getByText(/Fail closed blocks every request while the provider is unreachable/)).toBeInTheDocument();
  });

  // E-M3: a new response filter fails closed unless told otherwise.
  it("names the response-filter fail-mode default as blocking the response", async () => {
    render(<Harness initial={emptyGuardrailConfig()} responseFilter />);
    await screen.findByTestId("guardrail-detector-secrets");
    expect(screen.getByText("Block the response (default)")).toBeInTheDocument();
    expect(screen.queryByText("Let the response through (default)")).not.toBeInTheDocument();
  });

  it("names closed as a response shadow filter's default fail mode", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), on_detect: "log", shadow: true }} responseFilter />);
    expect(await screen.findByTestId("guardrail-fail-mode-help")).toHaveTextContent("never blocks or changes traffic");
    expect(screen.getByRole("combobox", { name: "If the provider fails" })).toHaveTextContent("Record as closed (default)");
  });

  it("explains that connection URLs resolve from the gateway's network, not the browser", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "azure_content_safety" }} />);
    await screen.findByTestId("guardrail-connection-endpoint");
    const endpointHelp = screen.getByTestId("guardrail-connection-endpoint").closest(".MuiFormControl-root");
    expect(endpointHelp).toHaveTextContent(
      "Resolved from the gateway's network, not your browser: localhost means the gateway container itself."
    );
    const keyHelp = screen.getByTestId("guardrail-connection-api_key").closest(".MuiFormControl-root");
    expect(keyHelp).not.toHaveTextContent("Resolved from the gateway's network");
  });
});

// 4uc.8: tool-result scanning, quarantine, the verdict cache and budgets.
describe("GuardrailConfigForm: tool results", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockResolvedValue({ data: providers });
  });

  const lastConfig = (onChange) => onChange.mock.calls[onChange.mock.calls.length - 1][0];

  it("scans tool results on a new filter and quarantines them under Block, without writing tool_results", async () => {
    const onChange = jest.fn();
    render(<Harness initial={emptyGuardrailConfig()} onChange={onChange} />);
    await screen.findByTestId("guardrail-detector-secrets");

    expect(screen.getByTestId("guardrail-tool-results-scan")).toBeChecked();
    expect(screen.getByText("Quarantine (default for Block filters)")).toBeInTheDocument();
    expect(screen.getByText(/The whole tool result is replaced with the placeholder/)).toBeInTheDocument();
    // Quarantine is in play, so its placeholder can be set.
    expect(screen.getByTestId("guardrail-quarantine-placeholder")).toHaveAttribute(
      "placeholder",
      "[content removed by policy: {{detector}} detected in {{source}}]"
    );

    // An unrelated change leaves the server default (absent means scan) alone.
    fireEvent.click(screen.getByTestId("guardrail-detector-secrets"));
    expect(lastConfig(onChange).tool_results).toBeUndefined();
    expect(lastConfig(onChange).quarantine).toBeUndefined();
  });

  it("treats a stored config without tool_results as scanning", async () => {
    render(<Harness initial={{ provider: "builtin", detectors: [{ name: "secrets" }], on_detect: "log" }} />);
    await screen.findByTestId("guardrail-detector-secrets");
    expect(screen.getByTestId("guardrail-tool-results-scan")).toBeChecked();
    expect(screen.getByText("Same as the filter (Log only)")).toBeInTheDocument();
    // Log has no quarantine anywhere: no placeholder to set.
    expect(screen.queryByTestId("guardrail-quarantine-placeholder")).not.toBeInTheDocument();
  });

  it("writes scan false when turned off, and removes tool_results when turned back on", async () => {
    const onChange = jest.fn();
    render(<Harness initial={emptyGuardrailConfig()} onChange={onChange} />);
    const scan = await screen.findByTestId("guardrail-tool-results-scan");

    fireEvent.click(scan);
    expect(lastConfig(onChange).tool_results).toEqual({ scan: false });
    expect(screen.getByTestId("guardrail-tool-action")).toBeDisabled();

    fireEvent.click(scan);
    expect(lastConfig(onChange).tool_results).toBeUndefined();
  });

  it("sets and clears a tool-result action override", async () => {
    const onChange = jest.fn();
    render(<Harness initial={emptyGuardrailConfig()} onChange={onChange} />);
    await screen.findByTestId("guardrail-detector-secrets");

    fireEvent.change(screen.getByTestId("guardrail-tool-action"), { target: { value: "block" } });
    expect(lastConfig(onChange).tool_results).toEqual({ on_detect: "block" });
    expect(screen.getByText(/The client resends the tool result on its next turn/)).toBeInTheDocument();
    // Nothing is quarantined any more.
    expect(screen.queryByTestId("guardrail-quarantine-placeholder")).not.toBeInTheDocument();

    fireEvent.change(screen.getByTestId("guardrail-tool-action"), { target: { value: "" } });
    expect(lastConfig(onChange).tool_results).toBeUndefined();
  });

  it("sets the quarantine placeholder, and removes it when cleared so the default applies", async () => {
    const onChange = jest.fn();
    render(<Harness initial={emptyGuardrailConfig()} onChange={onChange} />);
    const placeholder = await screen.findByTestId("guardrail-quarantine-placeholder");

    fireEvent.change(placeholder, { target: { value: "[removed from {{source}}]" } });
    expect(lastConfig(onChange).quarantine).toEqual({ placeholder: "[removed from {{source}}]" });

    // The server rejects an empty placeholder; clearing the field drops the key.
    fireEvent.change(placeholder, { target: { value: "" } });
    expect(lastConfig(onChange).quarantine).toBeUndefined();
  });

  it("offers Quarantine as the filter's action on a request filter", async () => {
    render(<Harness initial={emptyGuardrailConfig()} />);
    await screen.findByTestId("guardrail-detector-secrets");
    fireEvent.mouseDown(screen.getByLabelText(/on detection/i));
    expect(await screen.findByRole("option", { name: "Quarantine" })).toBeInTheDocument();
  });

  it("offers no quarantine, tool-result, cache or budget settings on a response filter", async () => {
    render(<Harness initial={emptyGuardrailConfig()} responseFilter />);
    await screen.findByTestId("guardrail-detector-secrets");

    fireEvent.mouseDown(screen.getByLabelText(/on detection/i));
    await screen.findByRole("option", { name: "Block" });
    expect(screen.queryByRole("option", { name: "Quarantine" })).not.toBeInTheDocument();

    expect(screen.queryByTestId("guardrail-tool-results-scan")).not.toBeInTheDocument();
    expect(screen.queryByTestId("guardrail-tool-action")).not.toBeInTheDocument();
    expect(screen.queryByTestId("guardrail-quarantine-placeholder")).not.toBeInTheDocument();
    expect(screen.queryByTestId("guardrail-cache")).not.toBeInTheDocument();
  });

  it("disables Redact as the tool-result action for a provider that cannot rewrite", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "azure_content_safety" }} />);
    await screen.findByTestId("guardrail-connection-endpoint");
    fireEvent.mouseDown(screen.getByLabelText(/action on tool results/i));
    const redact = await screen.findByRole("option", { name: /redact/i });
    expect(redact).toHaveAttribute("aria-disabled", "true");
  });

  it("warns that a remote provider receives tool output, and offers budgets for it", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "azure_content_safety" }} />);
    await screen.findByTestId("guardrail-connection-endpoint");
    expect(screen.getByTestId("guardrail-tool-results-remote")).toHaveTextContent(/tool output is sent to it/);
    expect(screen.getByTestId("guardrail-budget-max_scan_chars")).toBeInTheDocument();
    expect(screen.getByTestId("guardrail-budget-time_ms")).toHaveAttribute("placeholder", "8000");
  });

  it("offers the cache but no budgets for the in-process library", async () => {
    render(<Harness initial={emptyGuardrailConfig()} />);
    await screen.findByTestId("guardrail-detector-secrets");
    expect(screen.queryByTestId("guardrail-tool-results-remote")).not.toBeInTheDocument();
    expect(screen.getByTestId("guardrail-cache")).toBeInTheDocument();
    expect(screen.queryByTestId("guardrail-budget-max_scan_chars")).not.toBeInTheDocument();
  });

  it("writes cache false only when turned off", async () => {
    const onChange = jest.fn();
    render(<Harness initial={emptyGuardrailConfig()} onChange={onChange} />);
    const cache = await screen.findByTestId("guardrail-cache");
    expect(cache).toBeChecked();
    fireEvent.click(cache);
    expect(lastConfig(onChange).cache).toBe(false);
    fireEvent.click(cache);
    expect(lastConfig(onChange).cache).toBeUndefined();
  });

  it("writes budget values the admin sets, drops cleared ones and names one out of range", async () => {
    const onChange = jest.fn();
    render(
      <Harness
        initial={{ ...emptyGuardrailConfig(), provider: "azure_content_safety", timeout_ms: 5000 }}
        onChange={onChange}
      />
    );
    const timeBudget = await screen.findByTestId("guardrail-budget-time_ms");

    fireEvent.change(timeBudget, { target: { value: "3000" } });
    expect(lastConfig(onChange).budget).toEqual({ time_ms: 3000 });
    expect(screen.getByText("Between the timeout (5000) and 300000")).toBeInTheDocument();

    fireEvent.change(timeBudget, { target: { value: "" } });
    expect(lastConfig(onChange).budget).toBeUndefined();
  });
});

// 4uc.60: the defaults are shown as placeholders, which MUI hides under an
// unshrunk label until the field has focus.
describe("GuardrailConfigForm: defaults are visible", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockResolvedValue({ data: providers });
  });

  const labelOf = (testId) =>
    screen.getByTestId(testId).closest(".MuiFormControl-root").querySelector("label");

  it("keeps the labels of the quarantine placeholder and budget fields shrunk", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "azure_content_safety" }} />);
    await screen.findByTestId("guardrail-connection-endpoint");
    ["guardrail-quarantine-placeholder", "guardrail-budget-max_scan_chars", "guardrail-budget-time_ms"].forEach((id) =>
      expect(labelOf(id)).toHaveAttribute("data-shrink", "true")
    );
  });
});

describe("GuardrailConfigForm tool calls", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockResolvedValue({ data: providers });
  });

  it("saves only what the admin set, and removes the key when scanning is turned off", async () => {
    const onChange = jest.fn();
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "builtin", on_detect: "block" }} onChange={onChange} />);
    const scan = await screen.findByTestId("guardrail-tool-calls-scan");
    expect(scan).not.toBeChecked();
    expect(screen.getByTestId("guardrail-tool-calls-include-system")).toBeDisabled();

    fireEvent.click(scan);
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ tool_calls: { scan: true } }));
    fireEvent.click(screen.getByTestId("guardrail-tool-calls-include-system"));
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ tool_calls: { scan: true, include_system: true } }));
    fireEvent.click(screen.getByTestId("guardrail-tool-calls-include-system"));
    fireEvent.click(screen.getByTestId("guardrail-tool-calls-scan"));
    expect(onChange.mock.calls[onChange.mock.calls.length - 1][0].tool_calls).toBeUndefined();
  });

  it("is offered on response filters too, and warns that a remote provider receives the arguments", async () => {
    render(
      <Harness
        responseFilter
        initial={{ ...emptyGuardrailConfig(), provider: "azure_content_safety", tool_calls: { scan: true } }}
      />
    );
    expect(await screen.findByTestId("guardrail-tool-calls-scan")).toBeChecked();
    expect(screen.getByTestId("guardrail-tool-calls-remote")).toBeInTheDocument();
    expect(screen.getByText(/never sent to the client/)).toBeInTheDocument();
  });
});

describe("GuardrailConfigForm tool definitions", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockResolvedValue({ data: providers });
  });

  it("is a request-filter section that stores only what is set", async () => {
    const onChange = jest.fn();
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "builtin", on_detect: "block" }} onChange={onChange} />);
    fireEvent.click(await screen.findByTestId("guardrail-tool-definitions-scan"));
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ tool_definitions: { scan: true } }));
    expect(screen.getByText("Default (Remove the tool)")).toBeInTheDocument();
  });

  it("is not offered on response filters", async () => {
    render(<Harness responseFilter initial={{ ...emptyGuardrailConfig(), provider: "builtin" }} />);
    await screen.findByTestId("guardrail-tool-calls-scan");
    expect(screen.queryByTestId("guardrail-tool-definitions-scan")).not.toBeInTheDocument();
  });

  it("defaults to remove for block and quarantine filters", () => {
    expect(effectiveToolDefinitionAction({ on_detect: "block" })).toBe("remove");
    expect(effectiveToolDefinitionAction({ on_detect: "quarantine" })).toBe("remove");
    expect(effectiveToolDefinitionAction({ on_detect: "log" })).toBe("log");
    expect(effectiveToolDefinitionAction({ on_detect: "log", tool_definitions: { on_detect: "block" } })).toBe("block");
  });
});

describe("GuardrailConfigForm shadow", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockResolvedValue({ data: providers });
  });

  it("offers shadow only when every action is log, and flags a shadow filter that no longer qualifies", async () => {
    const onChange = jest.fn();
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "builtin", on_detect: "log" }} onChange={onChange} />);
    fireEvent.click(await screen.findByTestId("guardrail-shadow"));
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ shadow: true }));
    expect(screen.queryByTestId("guardrail-shadow-invalid")).not.toBeInTheDocument();
  });

  it("hides the toggle for a blocking filter", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "builtin", on_detect: "block" }} />);
    await screen.findByTestId("guardrail-tool-calls-scan");
    expect(screen.queryByTestId("guardrail-shadow")).not.toBeInTheDocument();
  });

  // o4a.8: a shadow filter's fail mode only labels its guardrail.error events.
  it("never offers to block the request as a shadow filter's fail mode", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "builtin", on_detect: "log", shadow: true, fail_mode: "closed" }} />);
    const help = await screen.findByTestId("guardrail-fail-mode-help");
    expect(help).toHaveTextContent("never blocks or changes traffic");
    expect(help).not.toHaveTextContent("Fail closed blocks");
    expect(screen.getByRole("combobox", { name: "If the provider fails" })).toHaveTextContent("Record as closed");
    fireEvent.mouseDown(screen.getByRole("combobox", { name: "If the provider fails" }));
    const options = within(await screen.findByRole("listbox")).getAllByRole("option").map((o) => o.textContent);
    expect(options).toEqual(["Record as closed (default)", "Record as closed", "Record as open"]);
  });

  it("keeps the blocking wording without shadow", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "builtin", on_detect: "log" }} />);
    expect(await screen.findByTestId("guardrail-fail-mode-help")).toHaveTextContent("Fail closed blocks every request");
    expect(screen.getByRole("combobox", { name: "If the provider fails" })).toHaveTextContent("Block the request (default)");
  });

  it("warns when a shadow filter has a non-log action", async () => {
    render(<Harness initial={{ ...emptyGuardrailConfig(), provider: "builtin", on_detect: "log", shadow: true, tool_results: { on_detect: "quarantine" } }} />);
    expect(await screen.findByTestId("guardrail-shadow-invalid")).toBeInTheDocument();
  });
});

describe("guardrail config helpers", () => {
  it("maps block to quarantine for tool results unless overridden", () => {
    expect(effectiveToolAction({ on_detect: "block" })).toBe("quarantine");
    expect(effectiveToolAction({ on_detect: "redact" })).toBe("redact");
    expect(effectiveToolAction({ on_detect: "block", tool_results: { on_detect: "block" } })).toBe("block");
  });

  it("scans unless scan is explicitly false", () => {
    expect(scansToolResults({})).toBe(true);
    expect(scansToolResults({ tool_results: {} })).toBe(true);
    expect(scansToolResults({ tool_results: { scan: false } })).toBe(false);
  });

  it("scans tool calls only when scan is true, and defaults their action to block or log", () => {
    expect(scansToolCalls({})).toBe(false);
    expect(scansToolCalls({ tool_calls: { scan: true } })).toBe(true);
    expect(effectiveToolCallAction({ on_detect: "block" })).toBe("block");
    expect(effectiveToolCallAction({ on_detect: "quarantine" })).toBe("log");
    expect(effectiveToolCallAction({ on_detect: "redact" })).toBe("log");
    expect(effectiveToolCallAction({ on_detect: "log", tool_calls: { on_detect: "block" } })).toBe("block");
  });

  it("checks single_call_chars against max_scan_chars", () => {
    expect(budgetErrors({ budget: { max_scan_chars: 1000, single_call_chars: 2000 } })).toHaveProperty(
      "single_call_chars"
    );
    expect(budgetErrors({ budget: { single_call_chars: 32768 } })).toEqual({});
  });

  it("turns the flagged-text excerpt on and off, keeping the length only while on", async () => {
    apiClient.get.mockResolvedValue({ data: providers });
    const onChange = jest.fn();
    render(<Harness initial={{ ...emptyGuardrailConfig(), detectors: [{ name: "secrets" }] }} onChange={onChange} />);

    const excerpt = await screen.findByTestId("guardrail-evidence-excerpt");
    expect(excerpt).not.toBeChecked();
    expect(screen.queryByTestId("guardrail-evidence-chars")).not.toBeInTheDocument();

    fireEvent.click(excerpt);
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ evidence: { excerpt: true } }));
    fireEvent.change(screen.getByTestId("guardrail-evidence-chars"), { target: { value: "400" } });
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ evidence: { excerpt: true, excerpt_chars: 400 } }));

    fireEvent.click(screen.getByTestId("guardrail-evidence-excerpt"));
    expect(onChange.mock.calls[onChange.mock.calls.length - 1][0].evidence).toBeUndefined();
  });

  it("shares a filter's blocks with app owners independently of the excerpt", async () => {
    apiClient.get.mockResolvedValue({ data: providers });
    const onChange = jest.fn();
    render(<Harness initial={{ ...emptyGuardrailConfig(), detectors: [{ name: "secrets" }] }} onChange={onChange} />);

    fireEvent.click(await screen.findByTestId("guardrail-share-with-owners"));
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ evidence: { share_with_app_owners: true } }));
    fireEvent.click(screen.getByTestId("guardrail-share-with-owners"));
    expect(onChange.mock.calls[onChange.mock.calls.length - 1][0].evidence).toBeUndefined();
  });
});

describe("GuardrailConfigForm template backstop (53e.31)", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockResolvedValue({ data: providers });
  });

  const rendered = async (initial, props = {}) => {
    const onChange = jest.fn();
    render(<Harness initial={{ ...emptyGuardrailConfig(), ...initial }} onChange={onChange} {...props} />);
    await screen.findByTestId("guardrail-tool-calls-scan");
    return onChange;
  };

  it.each(["builtin", "azure_content_safety", "http"])("is offered on a %s request filter, defaulting to log", async (provider) => {
    await rendered({ provider });
    expect(screen.getByLabelText(/template backstop/i)).toHaveTextContent("Log (default)");
    expect(screen.getByTestId("guardrail-template-backstop-min-score")).toHaveAttribute("placeholder", "0.9");
  });

  it("is not offered on response filters", async () => {
    await rendered({ provider: "builtin" }, { responseFilter: true });
    expect(screen.queryByTestId("guardrail-template-backstop")).not.toBeInTheDocument();
    expect(screen.queryByTestId("guardrail-template-backstop-min-score")).not.toBeInTheDocument();
  });

  it("stores the mode and the minimum score, and clears them back to the defaults", async () => {
    const onChange = await rendered({ provider: "builtin" });
    fireEvent.mouseDown(screen.getByLabelText(/template backstop/i));
    fireEvent.click(await screen.findByRole("option", { name: /^Off/ }));
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ template_backstop: "off" }));
    await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());

    const minScore = screen.getByTestId("guardrail-template-backstop-min-score");
    fireEvent.change(minScore, { target: { value: "0.7" } });
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ template_backstop: "off", template_backstop_min_score: 0.7 }));
    fireEvent.change(minScore, { target: { value: "" } });
    expect(onChange.mock.calls.at(-1)[0].template_backstop_min_score).toBeUndefined();

    fireEvent.mouseDown(screen.getByRole("combobox", { name: /template backstop/i }));
    fireEvent.click(await screen.findByRole("option", { name: /Log \(default\)/ }));
    expect(onChange.mock.calls.at(-1)[0].template_backstop).toBeUndefined();
  });

  it("keeps stored values on edit, and disables the minimum under enforce", async () => {
    const onChange = await rendered({ provider: "builtin", template_backstop: "enforce", template_backstop_min_score: 0.7 });
    expect(screen.getByLabelText(/template backstop/i)).toHaveTextContent(/^Enforce/);
    const minScore = screen.getByTestId("guardrail-template-backstop-min-score");
    expect(minScore).toHaveValue(0.7);
    expect(minScore).toBeDisabled();
    fireEvent.change(screen.getByLabelText(/timeout/i), { target: { value: "3000" } });
    expect(onChange).toHaveBeenLastCalledWith(
      expect.objectContaining({ template_backstop: "enforce", template_backstop_min_score: 0.7, timeout_ms: 3000 })
    );
  });

  it("flags a minimum score outside 0..1", async () => {
    await rendered({ provider: "builtin", template_backstop_min_score: 1.5 });
    expect(screen.getByText("Between 0 and 1")).toBeInTheDocument();
    expect(backstopMinScoreError({ template_backstop_min_score: 1.5 })).toBe("Between 0 and 1");
    expect(backstopMinScoreError({ template_backstop_min_score: 0 })).toBe("");
    expect(backstopMinScoreError({})).toBe("");
  });

  it("shows the HTTP classifier's template setting as a checkbox storing \"true\"", async () => {
    const onChange = await rendered({ provider: "http", connection: { endpoint: "https://c" } });
    const box = screen.getByTestId("guardrail-connection-templates");
    expect(box).toHaveAttribute("type", "checkbox");
    expect(box).not.toBeChecked();
    fireEvent.click(box);
    expect(onChange).toHaveBeenLastCalledWith(
      expect.objectContaining({ connection: { endpoint: "https://c", templates: "true" } })
    );
    fireEvent.click(box);
    expect(onChange.mock.calls.at(-1)[0].connection).toEqual({ endpoint: "https://c" });
  });

  it("shows a stored ParseBool-true value as checked", async () => {
    await rendered({ provider: "http", connection: { endpoint: "https://c", templates: "1" } });
    expect(screen.getByTestId("guardrail-connection-templates")).toBeChecked();
  });

  it("'Log and raise event' asks for an event name, pre-filled from the filter name", async () => {
    const onChange = jest.fn();
    render(<Harness initial={emptyGuardrailConfig()} onChange={onChange} filterName="Wolf Defender (Visor)" />);
    await screen.findByTestId("guardrail-detector-secrets");
    expect(screen.queryByTestId("guardrail-alert-event")).not.toBeInTheDocument();

    fireEvent.mouseDown(screen.getByLabelText(/on detection/i));
    fireEvent.click(await screen.findByRole("option", { name: "Log and raise event" }));
    const field = await screen.findByTestId("guardrail-alert-event");
    expect(field).toHaveValue("wolf-defender-visor");
    expect(screen.getByText("Webhooks subscribe to guardrail.alert.wolf-defender-visor")).toBeInTheDocument();
    expect(onChange).toHaveBeenLastCalledWith(
      expect.objectContaining({ on_detect: "alert", alert: { event: "wolf-defender-visor" } })
    );

    fireEvent.change(field, { target: { value: "Bad Name" } });
    expect(screen.getByText(/2-64 lowercase letters/)).toBeInTheDocument();
    fireEvent.change(field, { target: { value: "visor-pr-flag" } });
    expect(onChange).toHaveBeenLastCalledWith(expect.objectContaining({ alert: { event: "visor-pr-flag" } }));

    // Leaving the action drops the alert.
    fireEvent.mouseDown(screen.getByLabelText(/on detection/i));
    fireEvent.click(await screen.findByRole("option", { name: "Log only" }));
    expect(onChange.mock.calls[onChange.mock.calls.length - 1][0].alert).toBeUndefined();
    expect(screen.queryByTestId("guardrail-alert-event")).not.toBeInTheDocument();
  });

  it("tool results can raise their own event", async () => {
    const onChange = jest.fn();
    render(<Harness initial={emptyGuardrailConfig()} onChange={onChange} filterName="Wolf" />);
    await screen.findByTestId("guardrail-detector-secrets");
    fireEvent.mouseDown(screen.getByLabelText(/action on tool results/i));
    fireEvent.click(await screen.findByRole("option", { name: "Log and raise event" }));
    expect(await screen.findByTestId("guardrail-tool-alert-event")).toHaveValue("wolf-tool-results");
    expect(onChange).toHaveBeenLastCalledWith(
      expect.objectContaining({ tool_results: { on_detect: "alert", alert: { event: "wolf-tool-results" } } })
    );
  });

  it("alert counts as log for shadow, and names are slugs", () => {
    expect(shadowAllowed({ ...emptyGuardrailConfig(), on_detect: "alert", alert: { event: "x1" } })).toBe(true);
    expect(alertEventFrom("Wolf Defender!")).toBe("wolf-defender");
    expect(alertEventFrom("")).toBe("guardrail");
    expect(alertEventFrom("a".repeat(80), "tool-results")).toHaveLength(64);
  });

  it("links an alert to a new webhook in Enterprise, and says it only logs in CE", async () => {
    mockEdition = { isEnterprise: true };
    const config = { ...emptyGuardrailConfig(), on_detect: "alert", alert: { event: "visor-pr-flag" } };
    const { unmount } = render(<Harness initial={config} />);
    const link = await screen.findByTestId("guardrail-alert-event-webhook");
    expect(link).toHaveAttribute("href", "/admin/webhooks?topic=guardrail.alert.visor-pr-flag");
    expect(screen.queryByTestId("guardrail-alert-event-ce")).not.toBeInTheDocument();
    unmount();

    mockEdition = { isEnterprise: false };
    render(<Harness initial={config} />);
    expect(await screen.findByTestId("guardrail-alert-event-ce")).toHaveTextContent(/needs Enterprise/);
    expect(screen.queryByTestId("guardrail-alert-event-webhook")).not.toBeInTheDocument();
  });
});
