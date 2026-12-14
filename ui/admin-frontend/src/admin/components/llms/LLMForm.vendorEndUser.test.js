import React from "react";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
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

const SWITCH_LABEL = "Send a hashed end-user ID to the vendor";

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
        name: "GPT",
        vendor: "openai",
        privacy_score: 10,
        api_endpoint: "https://api.openai.com/v1/",
        api_key: "$SECRET/openai",
        filters: [],
        plugins: [],
        allowed_models: [],
        default_model: "",
        short_description: "",
        long_description: "",
        logo_url: "",
        namespace: "",
        vendor_workspace_id: "",
        ...attrs,
      },
    },
  },
});

const pickVendor = async (name) => {
  fireEvent.mouseDown(screen.getByRole("combobox", { name: /Vendor/ }));
  fireEvent.click(await screen.findByRole("option", { name }));
};

const sentAttributes = (method) => {
  const call = apiClient[method].mock.calls.find((c) => String(c[0]).startsWith("/llms"));
  return call[1].data.attributes;
};

describe("LLMForm vendor end-user ID", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockParams = {};
    useEdition.mockReturnValue({ isEnterprise: false });
    pluginService.listPlugins.mockResolvedValue({ data: [] });
    pluginService.getAvailableHookTypes.mockReturnValue([]);
    pluginService.getHookTypeLabel.mockImplementation((t) => t);
    apiClient.get.mockImplementation((url) => {
      if (url === "/filters") return Promise.resolve({ data: [] });
      if (url === "/llms") return Promise.resolve({ data: { data: [] } });
      return Promise.resolve({ data: { data: [] } });
    });
    apiClient.post.mockResolvedValue({ data: { data: { id: "9" } } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5" } } });
    apiClient.put.mockResolvedValue({ data: {} });
  });

  it("is shown for OpenAI and Anthropic only, naming the field and the key rotation", async () => {
    renderForm();
    await screen.findByRole("button", { name: "Add model provider" });
    expect(screen.queryByLabelText(SWITCH_LABEL)).not.toBeInTheDocument();

    await pickVendor(/OpenAI/);
    expect(screen.getByLabelText(SWITCH_LABEL)).not.toBeChecked();
    expect(screen.getByText(/safety_identifier/)).toBeInTheDocument();
    expect(screen.getByText(/MICROGATEWAY_ENCRYPTION_KEY is rotated/)).toBeInTheDocument();

    await pickVendor(/Anthropic/);
    expect(screen.getByText(/metadata\.user_id/)).toBeInTheDocument();

    await pickVendor(/Ollama/);
    expect(screen.queryByLabelText(SWITCH_LABEL)).not.toBeInTheDocument();
  });

  it("sends the switch on create, off by default", async () => {
    renderForm();
    fireEvent.change(await screen.findByLabelText(/^Name/), { target: { value: "GPT" } });
    await pickVendor(/OpenAI/);
    fireEvent.click(screen.getByLabelText(SWITCH_LABEL));
    fireEvent.click(screen.getByRole("button", { name: "Add model provider" }));
    await waitFor(() => expect(apiClient.post).toHaveBeenCalledWith("/llms", expect.anything()));
    expect(sentAttributes("post").vendor_end_user_id).toBe(true);
  });

  it("loads the stored value on edit and turns it off", async () => {
    mockParams = { id: "5" };
    apiClient.get.mockImplementation((url) => {
      if (url === "/llms/5") return Promise.resolve(storedLLM({ vendor_end_user_id: true }));
      if (url === "/filters") return Promise.resolve({ data: [] });
      return Promise.resolve({ data: { data: [] } });
    });
    renderForm();
    const field = await screen.findByLabelText(SWITCH_LABEL);
    await waitFor(() => expect(field).toBeChecked());

    fireEvent.click(field);
    fireEvent.click(screen.getByRole("button", { name: "Update model provider" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalledWith("/llms/5", expect.anything()));
    expect(sentAttributes("patch").vendor_end_user_id).toBe(false);
  });
});
