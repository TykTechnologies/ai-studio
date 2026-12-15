import React from "react";
import { render, screen, act } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import LLMForm from "./LLMForm";
import apiClient from "../../utils/apiClient";
import pluginService from "../../services/pluginService";
import { useEdition } from "../../context/EditionContext";

// Editing: the fields appear only once the model provider has loaded, so
// nothing typed before the load is overwritten by it (the UI E2E rename test
// lost that race once the page rendered a little later).

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../../context/EditionContext");
jest.mock("../../hooks/useSystemFeatures", () => ({ __esModule: true, default: () => ({ features: {} }) }));
jest.mock("../../services/pluginService", () => ({
  __esModule: true,
  default: { listPlugins: jest.fn(), getAvailableHookTypes: jest.fn(), getHookTypeLabel: jest.fn() },
}));
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => jest.fn(),
  useParams: () => ({ id: "5" }),
}));

describe("LLMForm edit load", () => {
  let resolveLLM;

  beforeEach(() => {
    jest.clearAllMocks();
    useEdition.mockReturnValue({ isEnterprise: false });
    pluginService.listPlugins.mockResolvedValue({ data: [] });
    pluginService.getAvailableHookTypes.mockReturnValue([]);
    pluginService.getHookTypeLabel.mockImplementation((t) => t);
    apiClient.get.mockImplementation((url) => {
      if (url === "/filters") return Promise.resolve({ data: [] });
      if (url === "/llms/5") return new Promise((resolve) => { resolveLLM = resolve; });
      return Promise.resolve({ data: { data: [] } });
    });
  });

  it("shows a spinner, not editable fields, until the model provider has loaded", async () => {
    render(
      <ThemeProvider theme={testTheme}>
        <MemoryRouter>
          <LLMForm />
        </MemoryRouter>
      </ThemeProvider>
    );

    expect(await screen.findByRole("progressbar", { name: "Loading model provider" })).toBeInTheDocument();
    expect(screen.queryByRole("textbox", { name: /^Name/ })).not.toBeInTheDocument();

    await act(async () => {
      resolveLLM({
        data: {
          data: {
            id: "5",
            attributes: {
              name: "Original Provider", vendor: "openai", api_endpoint: "https://api.openai.com/v1", api_key: "[redacted]",
              privacy_score: 50, active: true, filters: [], plugins: [], allowed_models: [], default_model: "gpt-4o", namespace: "",
            },
          },
        },
      });
    });

    expect(await screen.findByRole("textbox", { name: /^Name/ })).toHaveValue("Original Provider");
    expect(screen.queryByRole("progressbar", { name: "Loading model provider" })).not.toBeInTheDocument();
  });
});
