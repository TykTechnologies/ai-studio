import React from "react";
import { render, screen, waitFor, fireEvent } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../../admin/utils/testTheme";
import PersonalKeyPanel, { chargeableProjects } from "./PersonalKeyPanel";

jest.mock("../../../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));
jest.mock("../../../config", () => ({ getConfig: () => ({ proxyURL: "https://gw.example" }) }));

const pubClient = require("../../../admin/utils/pubClient").default;

const membership = (id, name, code, extra = {}) => ({
  project: { type: "projects", id: String(id), attributes: { name, budget_code: code, status: "active" } },
  status: "active",
  app_id: 100 + id,
  assets: [{ type: "llm", id: "1", name: "OpenAI Prod" }],
  ...extra,
});

const one = [membership(1, "Apollo", "APL-1")];
const two = [membership(1, "Apollo", "APL-1"), membership(2, "Gemini", "GEM-2")];

const keyResponse = (data) => ({ data: { data } });
const noKey = (eligible, default_project_id = null) =>
  keyResponse({ credential_id: 0, key_id: "", active: false, last_used_at: null, eligible, default_project_id });

const renderPanel = (projects) =>
  render(
    <ThemeProvider theme={testTheme}>
      <PersonalKeyPanel myProjects={projects} />
    </ThemeProvider>
  );

describe("PersonalKeyPanel visibility", () => {
  beforeEach(() => jest.clearAllMocks());

  it("is hidden when personal keys are switched off", async () => {
    // Setting off: the API says not eligible, whatever the memberships.
    pubClient.get.mockResolvedValue(noKey(false));
    renderPanel(two);
    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith("/common/personal-key"));
    expect(screen.queryByTestId("personal-key-panel")).not.toBeInTheDocument();
  });

  it("is hidden with one membership", async () => {
    pubClient.get.mockResolvedValue(noKey(false));
    renderPanel(one);
    await waitFor(() => expect(pubClient.get).toHaveBeenCalled());
    expect(screen.queryByTestId("personal-key-panel")).not.toBeInTheDocument();
  });

  it("is shown with two memberships, offering to create a key with a default project", async () => {
    pubClient.get.mockResolvedValue(noKey(true));
    renderPanel(two);
    expect(await screen.findByTestId("personal-key-panel")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create personal key" })).toBeDisabled();
  });

  it("is hidden in Community Edition (402)", async () => {
    pubClient.get.mockRejectedValue({ response: { status: 402 } });
    renderPanel(two);
    await waitFor(() => expect(pubClient.get).toHaveBeenCalled());
    expect(screen.queryByTestId("personal-key-panel")).not.toBeInTheDocument();
  });

  it("stays shown for a suspended key, saying why", async () => {
    pubClient.get.mockResolvedValue(
      keyResponse({
        credential_id: 5, key_id: "pk-1", secret: "pk-secret", active: false,
        suspended_reason: "too_few_memberships", eligible: false, default_project_id: 1,
      })
    );
    renderPanel(one);
    expect(await screen.findByText(/Your personal key is suspended/)).toBeInTheDocument();
    expect(screen.getByText(/needs at least two active projects/)).toBeInTheDocument();
  });
});

describe("PersonalKeyPanel key", () => {
  beforeEach(() => jest.clearAllMocks());

  it("keeps the secret off the page until asked, and the example names the project by header", async () => {
    pubClient.get.mockResolvedValue(
      keyResponse({ credential_id: 5, key_id: "pk-1", secret: "pk-secret", active: true, eligible: true, default_project_id: 2 })
    );
    renderPanel(two);
    expect(await screen.findByText("Key ID: pk-1")).toBeInTheDocument();
    expect(screen.queryByText("pk-secret")).not.toBeInTheDocument();
    const example = screen.getByTestId("personal-key-example");
    expect(example).toHaveTextContent('default_headers={"X-Tyk-Project": "GEM-2"}');
    expect(example).toHaveTextContent("https://gw.example/ai/openai-prod/v1");
    expect(example).not.toHaveTextContent("pk-secret");

    fireEvent.click(screen.getByRole("button", { name: "Show personal key" }));
    expect(await screen.findByText("pk-secret")).toBeInTheDocument();
    expect(pubClient.get).toHaveBeenCalledTimes(2); // fetched again on demand
    fireEvent.click(screen.getByRole("button", { name: "Hide personal key" }));
    expect(screen.queryByText("pk-secret")).not.toBeInTheDocument();
  });

  it("creates a key with the chosen default project and shows it once", async () => {
    pubClient.get.mockResolvedValue(noKey(true));
    pubClient.post.mockResolvedValue(
      keyResponse({ credential_id: 6, key_id: "pk-new", secret: "fresh-secret", active: true, eligible: true, default_project_id: 1 })
    );
    renderPanel(two);
    await screen.findByTestId("personal-key-panel");
    fireEvent.mouseDown(screen.getByLabelText("Default project"));
    fireEvent.click(await screen.findByRole("option", { name: "Apollo (APL-1)" }));
    fireEvent.click(screen.getByRole("button", { name: "Create personal key" }));
    await waitFor(() =>
      expect(pubClient.post).toHaveBeenCalledWith("/common/personal-key", { data: { default_project_id: 1 } })
    );
    expect(await screen.findByText("fresh-secret")).toBeInTheDocument();
    expect(screen.getByText(/Copy your key now/)).toBeInTheDocument();
  });

  it("sets no default with null", async () => {
    pubClient.get.mockResolvedValue(
      keyResponse({ credential_id: 5, key_id: "pk-1", active: true, eligible: true, default_project_id: 1 })
    );
    pubClient.put.mockResolvedValue(
      keyResponse({ credential_id: 5, key_id: "pk-1", active: true, eligible: true, default_project_id: null })
    );
    renderPanel(two);
    await screen.findByText("Key ID: pk-1");
    fireEvent.mouseDown(screen.getByLabelText("Default project"));
    fireEvent.click(await screen.findByRole("option", { name: /No default/ }));
    await waitFor(() =>
      expect(pubClient.put).toHaveBeenCalledWith("/common/personal-key/default-project", { data: { default_project_id: null } })
    );
  });
});

describe("chargeableProjects", () => {
  it("leaves out suspended memberships and archived projects", () => {
    const list = [
      membership(1, "A", "A"),
      membership(2, "B", "B", { status: "suspended" }),
      { ...membership(3, "C", "C"), project: { id: "3", attributes: { name: "C", budget_code: "C", status: "archived" } } },
    ];
    expect(chargeableProjects(list).map((mp) => mp.project.id)).toEqual(["1"]);
  });
});
