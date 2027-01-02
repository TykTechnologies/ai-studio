import React from "react";
import { MemoryRouter } from "react-router-dom";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import theme from "../theme";
import apiClient from "../utils/apiClient";
import { P } from "../rbac/permissions";
import VendorUsage from "./VendorUsage";

jest.mock("../components/vendorusage/SeatPrices", () => ({ __esModule: true, default: () => null }));
jest.mock("../utils/apiClient", () => ({ get: jest.fn(), post: jest.fn(), patch: jest.fn(), delete: jest.fn() }));

let mockCan = () => true;
jest.mock("../context/PermissionsContext", () => ({ usePermissions: () => ({ can: (p) => mockCan(p) }) }));

const connector = (over = {}) => ({
  id: 1,
  vendor: "one",
  name: "Console",
  config: {},
  paused: false,
  imported_through: "2026-12-27",
  last_run_at: "2026-12-29T01:00:00Z",
  last_error: "",
  ...over,
});

const vendors = [
  { id: "one", name: "Vendor one", key_help: "An admin key.", notes: ["Subscriptions cannot be read."], config: [] },
  { id: "two", name: "Vendor two", key_help: "A token.", notes: [], config: [{ key: "org", label: "Organization", help: "Its name." }] },
];

const respond = (data) => apiClient.get.mockResolvedValue({ data: { data, vendors } });

const renderPage = () =>
  render(
    <MemoryRouter>
      <ThemeProvider theme={theme}>
        <VendorUsage />
      </ThemeProvider>
    </MemoryRouter>,
  );

const type = (label, value) => fireEvent.change(screen.getByLabelText(label), { target: { value } });

describe("VendorUsage", () => {
  beforeEach(() => {
    mockCan = () => true;
    apiClient.post.mockResolvedValue({ data: {} });
    apiClient.patch.mockResolvedValue({ data: {} });
    apiClient.delete.mockResolvedValue({});
  });
  afterEach(() => jest.resetAllMocks());

  test("shows the state of each connector and what the vendors cannot report", async () => {
    respond([
      connector(),
      connector({ id: 2, name: "Broken", last_error: "the vendor refused the key" }),
      connector({ id: 3, name: "New", last_run_at: null, imported_through: null }),
      connector({ id: 4, name: "Stopped", paused: true }),
    ]);
    renderPage();
    expect(await screen.findByTestId("vendor-connector-1")).toHaveTextContent(/Vendor one.*2026-12-27.*Working/);
    expect(screen.getByTestId("vendor-connector-2")).toHaveTextContent(/Failed.*the vendor refused the key/);
    expect(screen.getByTestId("vendor-connector-3")).toHaveTextContent(/Nothing yet.*Waiting for its next run/);
    expect(screen.getByTestId("vendor-connector-4")).toHaveTextContent("Paused");
    expect(screen.getByLabelText("Run Stopped now")).toBeDisabled();
    expect(screen.getByText("Subscriptions cannot be read.")).toBeInTheDocument();
  });

  test("adds a connector with the settings of its vendor", async () => {
    respond([]);
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Add connector" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(screen.getByText("Enter a name and a key.")).toBeInTheDocument();
    expect(apiClient.post).not.toHaveBeenCalled();

    fireEvent.mouseDown(screen.getByRole("combobox"));
    fireEvent.click(await screen.findByRole("option", { name: "Vendor two" }));
    type("Name", " Two ");
    type("Key", "$SECRET/TWO");
    type("Organization", "acme");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.post).toHaveBeenCalledWith("/vendor-connectors", {
        vendor: "two",
        name: "Two",
        api_key: "$SECRET/TWO",
        config: { org: "acme" },
      }),
    );
  });

  test("a second connector of a vendor without an account setting has to be confirmed", async () => {
    respond([connector()]);
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Add connector" }));
    expect(screen.getByText(/There is a connector for Vendor one already: Console\./)).toBeInTheDocument();
    type("Name", "Two");
    type("Key", "made-up");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(screen.getByText(/confirm that this is another account/)).toBeInTheDocument();
    expect(apiClient.post).not.toHaveBeenCalled();
    fireEvent.click(screen.getByLabelText("This is another account"));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.post).toHaveBeenCalledWith("/vendor-connectors", { vendor: "one", name: "Two", api_key: "made-up", another_account: true }),
    );
  });

  test("the server tells whether the account of a setting has a connector", async () => {
    const account = { ...vendors[1], config: [{ ...vendors[1].config[0], account: true }] };
    apiClient.get.mockResolvedValue({ data: { data: [connector({ vendor: "two", config: { org: "acme" } })], vendors: [account] } });
    apiClient.post.mockRejectedValue({ response: { data: { errors: [{ detail: '"Console" already reads this account' }] } } });
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Add connector" }));
    expect(screen.queryByLabelText("This is another account")).not.toBeInTheDocument();
    type("Name", "Two");
    type("Key", "made-up");
    type("Organization", "acme");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText('"Console" already reads this account')).toBeInTheDocument();
    expect(apiClient.post.mock.calls[0][1]).not.toHaveProperty("another_account");
  });

  test("warns about connectors with the same account", async () => {
    apiClient.get.mockResolvedValue({ data: { data: [connector()], vendors, duplicates: [{ vendor: "two", vendor_name: "Vendor two", connectors: ["A", "B"] }] } });
    renderPage();
    expect(await screen.findByText(/These Vendor two connectors read the same account.*: A, B\./)).toBeInTheDocument();
  });

  test("a switch of a vendor is off until it is turned on", async () => {
    const billing = { key: "costs", label: "Read costs", help: "Needs another permission.", switch: true };
    apiClient.get.mockResolvedValue({
      data: { data: [connector({ vendor: "two", config: { org: "acme" } })], vendors: [vendors[0], { ...vendors[1], config: [...vendors[1].config, billing] }] },
    });
    renderPage();
    fireEvent.click(await screen.findByLabelText("Edit Console"));
    expect(screen.getByLabelText("Read costs")).not.toBeChecked();
    expect(screen.getByText("Needs another permission.")).toBeInTheDocument();
    fireEvent.click(screen.getByLabelText("Read costs"));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.patch).toHaveBeenCalledWith("/vendor-connectors/1", { name: "Console", config: { org: "acme", costs: "on" } }),
    );
  });

  test("a switch of a vendor can be turned off again", async () => {
    const billing = { key: "costs", label: "Read costs", help: "Needs another permission.", switch: true };
    apiClient.get.mockResolvedValue({
      data: { data: [connector({ vendor: "two", config: { org: "acme", costs: "on" } })], vendors: [vendors[0], { ...vendors[1], config: [...vendors[1].config, billing] }] },
    });
    renderPage();
    fireEvent.click(await screen.findByLabelText("Edit Console"));
    expect(screen.getByLabelText("Read costs")).toBeChecked();
    fireEvent.click(screen.getByLabelText("Read costs"));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.patch).toHaveBeenCalledWith("/vendor-connectors/1", { name: "Console", config: { org: "acme", costs: "" } }),
    );
  });

  test("editing sends only what changed, and never shows the key", async () => {
    respond([connector({ vendor: "two", config: { org: "acme" } })]);
    renderPage();
    fireEvent.click(await screen.findByLabelText("Edit Console"));
    expect(screen.getByLabelText("New key")).toHaveValue("");
    type("Name", "Renamed");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(apiClient.patch).toHaveBeenCalledWith("/vendor-connectors/1", { name: "Renamed" }));
  });

  test("tests, runs, pauses and deletes a connector", async () => {
    respond([connector()]);
    renderPage();
    apiClient.post.mockResolvedValueOnce({ data: { ok: false, error: "the key is not valid" } });
    fireEvent.click(await screen.findByLabelText("Test Console"));
    expect(await screen.findByText("Console does not work: the key is not valid")).toBeInTheDocument();
    apiClient.post.mockResolvedValueOnce({ data: { ok: true, error: "" } });
    fireEvent.click(screen.getByLabelText("Test Console"));
    expect(await screen.findByText(/^Console works/)).toBeInTheDocument();

    fireEvent.click(screen.getByLabelText("Run Console now"));
    expect(await screen.findByText(/^Console runs within/)).toBeInTheDocument();
    expect(apiClient.post).toHaveBeenLastCalledWith("/vendor-connectors/1/run");

    fireEvent.click(screen.getByLabelText("Pause Console"));
    await waitFor(() => expect(apiClient.post).toHaveBeenLastCalledWith("/vendor-connectors/1/pause"));

    await waitFor(() => expect(screen.getByLabelText("Delete Console")).toBeEnabled());
    fireEvent.click(screen.getByLabelText("Delete Console"));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("imported are deleted too");
    expect(apiClient.delete).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete connector" }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/vendor-connectors/1"));
  });

  test("lists the users of a vendor without email addresses once it has a connector", async () => {
    const named = [vendors[0], { ...vendors[1], no_email: true }];
    const answer = (data) =>
      apiClient.get.mockImplementation((path) =>
        Promise.resolve({ data: path === "/vendor-connectors" ? { data, vendors: named } : { data: [], total: 0, unmapped: 0 } }),
      );
    answer([connector()]);
    const { unmount } = renderPage();
    await screen.findByTestId("vendor-connector-1");
    expect(screen.queryByText("Users of Vendor two")).not.toBeInTheDocument();
    unmount();
    answer([connector({ vendor: "two" })]);
    renderPage();
    expect(await screen.findByText("Users of Vendor two")).toBeInTheDocument();
    expect(await screen.findByText("No use is imported yet.")).toBeInTheDocument();
    expect(apiClient.get).toHaveBeenLastCalledWith("/vendor-identities/two", expect.anything());
  });

  test("someone who can only read has no actions", async () => {
    mockCan = (p) => p === P.VENDOR_USAGE_READ;
    respond([connector()]);
    renderPage();
    await screen.findByTestId("vendor-connector-1");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });

  test("shows why the list could not be loaded", async () => {
    apiClient.get.mockRejectedValue(new Error("x"));
    renderPage();
    expect(await screen.findByText("The connectors could not be loaded.")).toBeInTheDocument();
  });
});
