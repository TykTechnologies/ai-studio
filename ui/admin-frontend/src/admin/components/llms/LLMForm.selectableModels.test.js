import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import LLMForm from "./LLMForm";
import apiClient from "../../utils/apiClient";
import pluginService from "../../services/pluginService";
import { useEdition } from "../../context/EditionContext";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../../context/EditionContext");
jest.mock("../../hooks/useSystemFeatures", () => ({
  __esModule: true,
  default: () => ({ features: {} }),
}));
jest.mock("../../services/pluginService", () => ({
  __esModule: true,
  default: { listPlugins: jest.fn(), getAvailableHookTypes: jest.fn(), getHookTypeLabel: jest.fn() },
}));
const mockNavigate = jest.fn();
let mockParams = {};
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
  useParams: () => mockParams,
}));

const HAIKU = "us.anthropic.claude-haiku-4-5-20251001-v1:0";
const SONNET = "global.anthropic.claude-sonnet-4-5-20250929-v1:0";

const renderForm = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <LLMForm />
      </MemoryRouter>
    </ThemeProvider>,
  );

const storedLLM = (attrs) => ({
  data: {
    data: {
      id: "5",
      attributes: {
        name: "Claude on Bedrock",
        vendor: "bedrock",
        privacy_score: 10,
        api_endpoint: "us-east-1",
        api_key: "",
        filters: [],
        plugins: [],
        allowed_models: ["claude"],
        default_model: SONNET,
        short_description: "",
        long_description: "",
        logo_url: "",
        namespace: "",
        vendor_workspace_id: "",
        metadata: { aws_access_key_id: "$SECRET/aws-id", aws_secret_access_key: "$SECRET/aws-key" },
        ...attrs,
      },
    },
  },
});

const editing = (attrs) => {
  mockParams = { id: "5" };
  apiClient.get.mockImplementation((url) => {
    if (url === "/llms/5") return Promise.resolve(storedLLM(attrs));
    if (url === "/filters") return Promise.resolve({ data: [] });
    return Promise.resolve({ data: { data: [] } });
  });
};

const pickVendor = async (name) => {
  fireEvent.mouseDown(screen.getByRole("combobox", { name: /Vendor/ }));
  fireEvent.click(await screen.findByRole("option", { name }));
};

const sentAttributes = (method) => {
  const call = apiClient[method].mock.calls.find((c) => String(c[0]).startsWith("/llms"));
  return call[1].data.attributes;
};

const addSelectable = (value) => {
  const input = screen.getByTestId("selectable-model-input");
  fireEvent.change(input, { target: { value } });
  fireEvent.keyPress(input, { key: "Enter", code: "Enter", charCode: 13 });
};

describe("LLMForm Bedrock selectable models", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockParams = {};
    useEdition.mockReturnValue({ isEnterprise: false });
    pluginService.listPlugins.mockResolvedValue({ data: [] });
    pluginService.getAvailableHookTypes.mockReturnValue([]);
    pluginService.getHookTypeLabel.mockImplementation((t) => t);
    apiClient.get.mockImplementation((url) => {
      if (url === "/filters") return Promise.resolve({ data: [] });
      return Promise.resolve({ data: { data: [] } });
    });
    apiClient.post.mockResolvedValue({ data: { data: { id: "9" } } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5" } } });
    apiClient.put.mockResolvedValue({ data: {} });
  });

  it("is shown only for the Bedrock vendor, with help about Claude Code's /model picker", async () => {
    renderForm();
    await screen.findByRole("button", { name: "Add model provider" });
    expect(screen.queryByTestId("selectable-models-section")).not.toBeInTheDocument();

    await pickVendor(/OpenAI/);
    expect(screen.queryByTestId("selectable-models-section")).not.toBeInTheDocument();

    await pickVendor(/Bedrock/);
    expect(screen.getByTestId("selectable-models-section")).toBeInTheDocument();
    expect(screen.getByText(/Claude Code's \/model picker/)).toBeInTheDocument();
    expect(screen.getByText(/Each must be allowed by Allowed Models/)).toBeInTheDocument();
  });

  it("loads the stored list on edit, adds and removes models, and saves the list", async () => {
    editing({ selectable_models: [SONNET] });
    renderForm();
    expect(await screen.findByText(SONNET)).toBeInTheDocument();

    addSelectable(HAIKU);
    addSelectable(HAIKU); // a repeat is not added twice
    const chips = () => within(screen.getByTestId("selectable-models-section")).queryAllByText(HAIKU, { selector: ".MuiChip-label" });
    expect(chips()).toHaveLength(1);

    fireEvent.click(within(screen.getByText(SONNET).closest(".MuiChip-root")).getByTestId("CancelIcon"));
    expect(screen.queryByText(SONNET)).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Update model provider" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalledWith("/llms/5", expect.anything()));
    expect(sentAttributes("patch").selectable_models).toEqual([HAIKU]);
  });

  it("sends [] for another vendor, so moving a provider off Bedrock clears its list", async () => {
    editing({ selectable_models: [SONNET] });
    renderForm();
    expect(await screen.findByText(SONNET)).toBeInTheDocument();
    await pickVendor(/OpenAI/);
    expect(screen.queryByTestId("selectable-models-section")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Update model provider" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalledWith("/llms/5", expect.anything()));
    expect(sentAttributes("patch").selectable_models).toEqual([]);
  });

  it("shows the server's refusal on the field", async () => {
    const detail = `selectable model "${HAIKU}" is not allowed by allowed_models`;
    apiClient.patch.mockRejectedValue({ response: { status: 400, data: { errors: [{ title: "Bad Request", detail }] } } });
    editing({ allowed_models: ["sonnet"], selectable_models: [] });
    renderForm();
    await screen.findByTestId("selectable-models-section");
    addSelectable(HAIKU);
    fireEvent.click(screen.getByRole("button", { name: "Update model provider" }));
    expect(await screen.findAllByText(/is not allowed by allowed_models/)).not.toHaveLength(0);
    expect(screen.getByTestId("selectable-model-input")).toHaveAttribute("aria-invalid", "true");
    expect(mockNavigate).not.toHaveBeenCalled();
  });
});
