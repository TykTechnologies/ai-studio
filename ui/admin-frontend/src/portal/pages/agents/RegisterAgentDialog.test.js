import React from "react";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import { tryToDismissDialog } from "../../../test-utils/oneTimeSecret";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../../admin/utils/testTheme";
import RegisterAgentDialog from "./RegisterAgentDialog";
import { agent } from "./fixtures";

jest.mock("../../../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn() },
}));

jest.mock("../../../admin/context/EditionContext", () => ({ useIsEnterprise: jest.fn() }));

const { useIsEnterprise } = require("../../../admin/context/EditionContext");
const pubClient = require("../../../admin/utils/pubClient").default;

// The register route's own rule decides these (api: Lead in force, with or
// without a membership row): the dialog offers exactly what it is sent.
const ledProjects = [
  { id: 42, name: "Apollo" },
  { id: 45, name: "Ares" },
];

const routes = ({ issuers = [{ id: 3, name: "Entra" }], projects = ledProjects } = {}) =>
  pubClient.get.mockImplementation((url) => {
    if (url === "/common/agent-identity-issuers") return Promise.resolve({ data: { data: issuers } });
    if (url === "/common/agent-identity-projects") return Promise.resolve({ data: { data: projects } });
    return Promise.reject({ response: { status: 404 } });
  });

const renderDialog = (props = {}) =>
  render(
    <ThemeProvider theme={testTheme}>
      <RegisterAgentDialog open onClose={jest.fn()} {...props} />
    </ThemeProvider>
  );

const type = (label, value) => fireEvent.change(screen.getByLabelText(label, { exact: false }), { target: { value } });

const choose = async (label, optionText) => {
  fireEvent.mouseDown(await screen.findByRole("combobox", { name: label }));
  fireEvent.click(await screen.findByRole("option", { name: optionText }));
};

describe("RegisterAgentDialog", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    useIsEnterprise.mockReturnValue(true);
  });

  it("registers a standalone agent with a key and shows the key once", async () => {
    routes();
    const onRegistered = jest.fn();
    const onClose = jest.fn();
    pubClient.post.mockResolvedValue({
      data: { data: agent(7, { name: "my-bot" }), key: { key_id: "k1", secret: "s3cr3t-key" }, awaiting_approval: true },
    });
    renderDialog({ onRegistered, onClose });
    type("Name", "my-bot");
    type("Agent type", "claude_code");
    fireEvent.click(screen.getByRole("button", { name: "Register" }));

    expect(await screen.findByTestId("register-agent-key")).toHaveTextContent("s3cr3t-key");
    expect(screen.getByText(/shown only this once/)).toBeInTheDocument();
    expect(screen.getByTestId("register-agent-awaiting")).toBeInTheDocument();
    expect(pubClient.post).toHaveBeenCalledWith("/common/agent-identities", {
      name: "my-bot",
      description: "",
      agent_type: "claude_code",
      identity: { kind: "key" },
    });
    expect(onRegistered).toHaveBeenCalled();

    // Only Done closes it while the key is on screen.
    tryToDismissDialog();
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByTestId("register-agent-key")).toHaveTextContent("s3cr3t-key");
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("offers the projects the register route accepts, and an IdP client for a project's agent", async () => {
    routes();
    pubClient.post.mockResolvedValue({ data: { data: agent(8, { name: "apollo-bot" }), awaiting_approval: true } });
    renderDialog();
    type("Name", "apollo-bot");
    fireEvent.mouseDown(await screen.findByRole("combobox", { name: "Owner" }));
    const options = (await screen.findAllByRole("option")).map((o) => o.textContent);
    expect(options).toEqual(["Me", "Project Apollo", "Project Ares"]);
    // Not the memberships list: a Lead without a membership row is offered.
    expect(pubClient.get).not.toHaveBeenCalledWith("/common/projects");
    fireEvent.click(screen.getByRole("option", { name: "Project Apollo" }));

    fireEvent.click(screen.getByLabelText("Identity provider client"));
    expect(screen.getByRole("button", { name: "Register" })).toBeDisabled();
    await choose(/^Identity provider/, "Entra");
    type("Tenant ID", "contoso");
    type("Client ID", "client-1");
    fireEvent.click(screen.getByRole("button", { name: "Register" }));

    expect(await screen.findByTestId("register-agent-awaiting")).toBeInTheDocument();
    expect(screen.queryByTestId("register-agent-key")).not.toBeInTheDocument();
    expect(pubClient.post).toHaveBeenCalledWith("/common/agent-identities", {
      name: "apollo-bot",
      description: "",
      agent_type: "",
      project_id: 42,
      identity: { kind: "idp_client", issuer_id: 3, tenant_id: "contoso", client_id: "client-1" },
    });
  });

  it("registers a project's agent with a key and shows the key once", async () => {
    routes();
    pubClient.post.mockResolvedValue({
      data: { data: agent(9, { name: "apollo-bot" }), key: { key_id: "k2", secret: "pr0ject-key" }, awaiting_approval: true },
    });
    renderDialog();
    type("Name", "apollo-bot");
    await choose("Owner", "Project Apollo");
    fireEvent.click(screen.getByRole("button", { name: "Register" }));
    expect(await screen.findByTestId("register-agent-key")).toHaveTextContent("pr0ject-key");
    expect(screen.getByTestId("register-agent-awaiting")).toBeInTheDocument();
    expect(pubClient.post).toHaveBeenCalledWith("/common/agent-identities", {
      name: "apollo-bot",
      description: "",
      agent_type: "",
      project_id: 42,
      identity: { kind: "key" },
    });
  });

  it("registers an agent with a SPIFFE ID", async () => {
    routes();
    pubClient.post.mockResolvedValue({ data: { data: agent(10, { name: "worker" }), awaiting_approval: true } });
    renderDialog();
    type("Name", "worker");
    fireEvent.click(screen.getByRole("radio", { name: "SPIFFE ID" }));
    expect(screen.getByRole("button", { name: "Register" })).toBeDisabled();
    fireEvent.change(screen.getByRole("textbox", { name: /Workload's SPIFFE ID/ }), {
      target: { value: " spiffe://example.org/worker " },
    });
    fireEvent.click(screen.getByRole("button", { name: "Register" }));
    expect(await screen.findByTestId("register-agent-awaiting")).toBeInTheDocument();
    expect(screen.queryByTestId("register-agent-key")).not.toBeInTheDocument();
    expect(pubClient.post).toHaveBeenCalledWith("/common/agent-identities", {
      name: "worker",
      description: "",
      agent_type: "",
      identity: { kind: "spiffe", spiffe_id: "spiffe://example.org/worker" },
    });
  });

  it("offers no IdP client without an identity provider", async () => {
    routes({ issuers: [], projects: [] });
    renderDialog();
    expect(await screen.findByText("No identity provider is set up for agents.")).toBeInTheDocument();
    expect(screen.getByLabelText("Identity provider client")).toBeDisabled();
    expect(screen.getByLabelText("SPIFFE ID")).toBeEnabled();
    expect(screen.queryByText("Available in the Enterprise Edition.")).not.toBeInTheDocument();
  });

  it("offers neither an IdP client nor a SPIFFE ID in the Community Edition", async () => {
    useIsEnterprise.mockReturnValue(false);
    routes({ issuers: [], projects: [] });
    renderDialog();
    await waitFor(() => expect(pubClient.get).toHaveBeenCalledWith("/common/agent-identity-issuers"));
    expect(screen.getByLabelText("SPIFFE ID")).toBeDisabled();
    expect(screen.getAllByText("Available in the Enterprise Edition.")).toHaveLength(2);
    expect(screen.getByLabelText("Identity provider client")).toBeDisabled();
    expect(screen.queryByText("No identity provider is set up for agents.")).not.toBeInTheDocument();
    expect(screen.queryByTestId("register-agent-project")).not.toBeInTheDocument();
  });

  it("shows why a registration was refused", async () => {
    routes();
    pubClient.post.mockRejectedValue({
      response: { status: 409, data: { errors: [{ detail: "this identity is already bound to an App" }] } },
    });
    renderDialog();
    type("Name", "x");
    fireEvent.click(screen.getByRole("button", { name: "Register" }));
    expect(await screen.findByText("this identity is already bound to an App")).toBeInTheDocument();
    expect(screen.queryByTestId("register-agent-key")).not.toBeInTheDocument();
  });
});
