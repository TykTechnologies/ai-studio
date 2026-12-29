import React from "react";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import FilterForm from "./FilterForm";
import FilterDetails from "./FilterDetails";
import apiClient from "../../utils/apiClient";
import { PermissionsProvider } from "../../context/PermissionsContext";

// TAS-113: the log-only mode on the filter form and details, and the warning
// about Microgateways too old for it.

jest.mock("prismjs/themes/prism-tomorrow.css", () => ({}));
jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), delete: jest.fn() },
}));
jest.mock("../common/EdgeAvailabilitySection", () => () => null);
jest.mock("../common/UsedBySection", () => () => null);
jest.mock("./ScriptTestPanel", () => () => null);
jest.mock("./ScriptTemplateSelector", () => () => null);
jest.mock("react-simple-code-editor", () => ({ value, onValueChange }) => (
  <textarea data-testid="script-editor" value={value} onChange={(e) => onValueChange(e.target.value)} />
));
const mockNavigate = jest.fn();
let mockParams = {};
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
  useParams: () => mockParams,
}));

const admin = { id: "1", attributes: { is_admin: true, has_admin_access: true, rbac_enabled: false, permissions: ["*"] } };
const OLD = { some_edges_without_log_only_filters: true, edges_without_log_only_filters: [{ edge_id: "eu-1" }] };

const show = (Component) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={admin}>
          <Component />
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );
const store = (extra) => {
  mockParams = { id: "7" };
  const attributes = { name: "PII", description: "d", script: btoa("x := 1"), kind: "script", namespace: "", mode: "log_only", ...extra };
  apiClient.get.mockImplementation((url) =>
    Promise.resolve({ data: url === "/filters/7" ? { id: "7", attributes } : { data: [] }, headers: {} }));
};
const sent = (method) => apiClient[method].mock.calls[0][1].data.attributes;

beforeEach(() => {
  jest.clearAllMocks();
  mockParams = {};
  apiClient.get.mockResolvedValue({ data: { data: [] }, headers: {} });
});

describe("filter mode", () => {
  it("creates an enforcing filter unless Log-only is chosen, and says when edges are too old for it", async () => {
    apiClient.post.mockResolvedValue({ data: { attributes: { mode: "log_only", ...OLD } } });
    show(FilterForm);
    expect(screen.getByRole("button", { name: "Enforce" })).toHaveAttribute("aria-pressed", "true");
    fireEvent.click(screen.getByRole("button", { name: "Log-only" }));
    expect(screen.queryByTestId("filter-older-edges")).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText(/^Name/), { target: { value: "PII" } });
    fireEvent.change(screen.getByTestId("script-editor"), { target: { value: "x := 1" } });
    fireEvent.click(screen.getByRole("button", { name: "Add filter" }));
    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(sent("post").mode).toBe("log_only");
    const { snackbar } = mockNavigate.mock.calls[0][1].state;
    expect(snackbar.severity).toBe("warning");
    expect(snackbar.message).toMatch(/created successfully.*too old.*eu-1/);
  });

  it("keeps the stored mode on edit and sends none of the server's notes back", async () => {
    store(OLD);
    apiClient.patch.mockResolvedValue({ data: { attributes: { mode: "enforce", ...OLD } } });
    show(FilterForm);
    expect(await screen.findByTestId("filter-older-edges")).toHaveTextContent("eu-1");
    fireEvent.click(screen.getByRole("button", { name: "Enforce" }));
    expect(screen.queryByTestId("filter-older-edges")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Update filter" }));
    await waitFor(() => expect(mockNavigate).toHaveBeenCalled());
    expect(sent("patch").mode).toBe("enforce");
    expect(Object.keys(sent("patch")).filter((k) => k.includes("edges"))).toEqual([]);
    expect(mockNavigate.mock.calls[0][1].state.snackbar.severity).toBe("success");
  });

  it.each([
    [OLD, /too old for log-only filters: eu-1\./],
    [{ some_edges_without_log_only_filters: true }, /Ask an administrator/],
    [{}, /Could not check/],
  ])("details warn about older Microgateways: %j", async (extra, text) => {
    store(extra);
    show(FilterDetails);
    expect(await screen.findByTestId("filter-older-edges")).toHaveTextContent(text);
    expect(screen.getByTestId("filter-log-only-badge")).toBeInTheDocument();
  });

  it.each([
    [{ some_edges_without_log_only_filters: false }, true],
    [{ ...OLD, mode: "enforce" }, false],
  ])("details do not warn when nothing is withheld: %j", async (extra, badge) => {
    store(extra);
    show(FilterDetails);
    await screen.findByText("Filter details");
    expect(screen.queryByTestId("filter-older-edges")).not.toBeInTheDocument();
    expect(Boolean(screen.queryByTestId("filter-log-only-badge"))).toBe(badge);
  });
});
