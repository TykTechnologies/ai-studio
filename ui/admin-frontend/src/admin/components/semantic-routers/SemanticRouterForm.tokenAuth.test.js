import React from "react";
import { render, screen, fireEvent, waitFor, within, configure } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import SemanticRouterForm from "./SemanticRouterForm";
import { useEdition } from "../../context/EditionContext";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import { resetWorkspaceNames } from "../workspaces/workspaceFields";
import { pickIssuer, tokenAuthPuts, tokenAuthResponse, tokenSwitch } from "../../../test-utils/tokenAuth";

// Role queries skip the visibility check on this large form (see
// SemanticRouterForm.test.js).
configure({ defaultHidden: true });

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), patch: jest.fn(), put: jest.fn() },
}));
jest.mock("../../utils/pubClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
jest.mock("../../context/EditionContext");
jest.mock("../../hooks/useSystemFeatures", () => ({ __esModule: true, default: () => ({ features: {} }) }));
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

// TAS-51 task 11: the semantic router editor's Token authentication section.

const llms = [{ id: "1", attributes: { name: "OpenAI", vendor: "openai" } }];

const storedRouter = {
  data: {
    data: {
      id: "5",
      attributes: {
        name: "Smart",
        slug: "smart",
        description: "",
        active: false,
        namespace: "",
        short_description: "",
        long_description: "",
        logo_url: "",
        catalogues: [],
        workspace_id: 2,
        settings: {
          mode: "enforce",
          allow_explicit_route: false,
          input_scope: "last_user",
          judge: { enabled: false, model_ref: { llm_id: 0, model: "" }, when: "low_confidence" },
          affinity: { enabled: false },
          default_route: "simple",
        },
        routes: [{ name: "simple", description: "", target: { type: "llm", llm_id: 1, model: "gpt-4o-mini" } }],
      },
    },
  },
};

const identity = (attributes) => ({ id: "9", attributes: { has_admin_access: true, permissions: [], ...attributes } });
const editorW1 = identity({
  rbac_enabled: true,
  workspaces: [{ id: 2, name: "W1", permissions: ["semantic-routers:read", "semantic-routers:write"] }],
});
const readerW1 = identity({
  rbac_enabled: true,
  workspaces: [{ id: 2, name: "W1", permissions: ["semantic-routers:read"] }],
});

let stored;

const renderForm = (who) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter>
        <PermissionsProvider identity={who}>
          <SemanticRouterForm />
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const choose = (label, option, container = document.body) => {
  const select = within(container).getByLabelText(label, { selector: "[role=combobox]" });
  fireEvent.mouseDown(select);
  const labels = (select.getAttribute("aria-labelledby") || "").split(" ");
  const listbox = screen.getAllByRole("listbox").find((lb) => labels.includes(lb.getAttribute("aria-labelledby")));
  fireEvent.click(within(listbox).getByText(option));
};

// A minimal valid router: one LLM route, which is also the default.
const fillRequired = async () => {
  await waitFor(() => expect(apiClient.get).toHaveBeenCalledWith("/llms", expect.anything()));
  await screen.findAllByTestId("relationship-picker");
  fireEvent.change(screen.getByLabelText(/^Name/), { target: { value: "Smart" } });
  fireEvent.click(screen.getByText("Add Route"));
  const card = screen.getByTestId("route-card-0");
  fireEvent.change(within(card).getByLabelText(/^Route name/), { target: { value: "simple" } });
  choose("Model provider", "OpenAI (openai)", card);
  fireEvent.change(within(card).getByLabelText(/^Model(?! provider)/), { target: { value: "gpt-4o-mini" } });
  choose("Default route", "simple");
};

describe("SemanticRouterForm token authentication", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    clearIdentity();
    resetWorkspaceNames();
    mockParams = {};
    stored = { enabled: false, issuer_ids: [], allow_app_keys: false };
    useEdition.mockReturnValue({ isEnterprise: true });
    apiClient.get.mockImplementation((url) => {
      const ta = tokenAuthResponse(url, stored);
      if (ta) return ta;
      if (url === "/llms") return Promise.resolve({ data: { data: llms }, headers: {} });
      if (url === "/semantic-routers/5") return Promise.resolve(storedRouter);
      return Promise.resolve({ data: { data: [] }, headers: {} });
    });
    apiClient.post.mockResolvedValue({ data: { data: { id: "9", attributes: {} } } });
    apiClient.patch.mockResolvedValue({ data: { data: { id: "5", attributes: {} } } });
    apiClient.put.mockResolvedValue({ data: { data: { catalogues: [] } } });
  });

  it("a Workspace editor creates a router with token auth and an issuer", async () => {
    renderForm(editorW1);
    await waitFor(() => expect(screen.getByTestId("workspace-select")).toHaveTextContent("W1"));
    await fillRequired();
    expect(tokenSwitch()).toBeEnabled();
    fireEvent.click(tokenSwitch());
    await pickIssuer("Entra");
    fireEvent.click(screen.getByRole("button", { name: "Create" }));

    await waitFor(() => expect(tokenAuthPuts("/semantic-routers/9/token-auth")).toHaveLength(1));
    expect(tokenAuthPuts("/semantic-routers/9/token-auth")[0]).toEqual({ enabled: true, issuer_ids: [1], allow_app_keys: false });
  });

  it("loads the stored value on Edit, read-only without semantic-routers write in its Workspace", async () => {
    mockParams = { id: "5" };
    stored = { enabled: true, issuer_ids: [2], allow_app_keys: false };
    renderForm(readerW1);
    await waitFor(() => expect(tokenSwitch()).toBeChecked());
    expect(tokenSwitch()).toBeDisabled();
    expect(apiClient.get).not.toHaveBeenCalledWith("/token-auth/issuer-options");
  });

  it("is hidden in the Community Edition", async () => {
    useEdition.mockReturnValue({ isEnterprise: false });
    mockParams = { id: "5" };
    renderForm(editorW1);
    await screen.findByDisplayValue("Smart");
    expect(screen.queryByTestId("token-auth-section")).not.toBeInTheDocument();
    expect(apiClient.get).not.toHaveBeenCalledWith("/semantic-routers/5/token-auth");
  });
});
