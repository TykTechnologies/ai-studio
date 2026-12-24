import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { MemoryRouter } from "react-router-dom";
import { ThemeProvider } from "@mui/material/styles";
import theme from "../theme";
import apiClient from "../utils/apiClient";
import ContextLedgerSettings from "./ContextLedgerSettings";

jest.mock("../utils/apiClient", () => ({ get: jest.fn(), put: jest.fn() }));

const taxonomies = [
  { id: 1, name: "Coding", builtin: true, current_version_id: 1, versions: [{ id: 1, version: 1, published_at: "2026-12-01T00:00:00Z" }] },
  {
    id: 2,
    name: "Ours",
    builtin: false,
    current_version_id: 2,
    versions: [
      { id: 3, version: 2, published_at: null },
      { id: 2, version: 1, published_at: "2026-12-02T00:00:00Z" },
    ],
  },
];

const settings = (over = {}) => ({
  enabled: true,
  retention_days: 7,
  max_retention_days: 30,
  database: "postgres",
  updated_at: null,
  taxonomy_version_id: 0,
  ...over,
});

const renderPage = async (stored) => {
  apiClient.get.mockImplementation((url) =>
    Promise.resolve({ data: { data: url === "/taxonomies" ? taxonomies : stored } }),
  );
  // The API answers with what it stored.
  apiClient.put.mockImplementation((_, body) => Promise.resolve({ data: { data: { ...stored, ...body } } }));
  render(
    <ThemeProvider theme={theme}>
      <MemoryRouter>
        <ContextLedgerSettings />
      </MemoryRouter>
    </ThemeProvider>,
  );
  await screen.findByLabelText("Retention (days)");
};

const retention = () => screen.getByLabelText("Retention (days)");
const type = (value) => fireEvent.change(retention(), { target: { value } });
const toggle = () => fireEvent.click(screen.getByLabelText("Record the context ledger"));
const saveButton = () => screen.getByRole("button", { name: "Save" });

describe("ContextLedgerSettings", () => {
  afterEach(() => jest.resetAllMocks());

  test("switches the ledger on, without a confirmation", async () => {
    await renderPage(settings({ enabled: false }));
    expect(saveButton()).toBeDisabled();
    toggle();
    fireEvent.click(saveButton());
    expect(await screen.findByText("Saved. Edges get the change with their next configuration push.")).toBeInTheDocument();
    expect(apiClient.put).toHaveBeenCalledWith("/ledger-settings", { enabled: true, retention_days: 7 });
    expect(saveButton()).toBeDisabled();
  });

  test("says that switching off keeps what is stored until the retention", async () => {
    await renderPage(settings());
    expect(screen.queryByText(/kept until its retention ends/)).not.toBeInTheDocument();
    toggle();
    expect(screen.getByText(/kept until its retention ends/)).toBeInTheDocument();
  });

  test("a longer retention is saved at once", async () => {
    await renderPage(settings());
    type("14");
    fireEvent.click(saveButton());
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/ledger-settings", { enabled: true, retention_days: 14 }),
    );
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
  });

  test("a published taxonomy version can be chosen", async () => {
    await renderPage(settings());
    fireEvent.mouseDown(screen.getByRole("combobox", { name: "Taxonomy version" }));
    const options = await screen.findAllByRole("option");
    expect(options.map((o) => o.textContent)).toEqual([
      "Studio's own taxonomy, always its current version",
      "Coding, version 1",
      "Ours, version 1",
    ]);
    fireEvent.click(options[2]);
    fireEvent.click(saveButton());
    expect(await screen.findByText(/^Saved\. Edges get/)).toBeInTheDocument();
    expect(apiClient.put).toHaveBeenCalledWith("/ledger-settings", {
      enabled: true,
      retention_days: 7,
      taxonomy_version_id: 2,
    });
    expect(screen.getByText(/Past sessions keep their version/)).toBeInTheDocument();
  });

  test("a shorter retention is saved only after the confirmation", async () => {
    await renderPage(settings());
    type("1");
    fireEvent.click(saveButton());
    let dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("from 7 days to 1 day. Detailed records older than that are deleted");
    expect(dialog).toHaveTextContent("up to about a day longer");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(apiClient.put).not.toHaveBeenCalled();
    expect(retention()).toHaveValue(1);

    fireEvent.click(saveButton());
    dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Shorten and delete" }));
    await screen.findByText(/^Saved\./);
    expect(apiClient.put).toHaveBeenCalledTimes(1);
    expect(apiClient.put).toHaveBeenCalledWith("/ledger-settings", { enabled: true, retention_days: 1 });
  });

  test.each(["", "0", "31", "2.5"])("does not save a retention of %p", async (value) => {
    await renderPage(settings());
    type(value);
    expect(screen.getByText("Enter a whole number from 1 to 30.")).toBeInTheDocument();
    expect(saveButton()).toBeDisabled();
  });

  test("names the limit on SQLite", async () => {
    await renderPage(settings({ retention_days: 3, max_retention_days: 3, database: "sqlite" }));
    expect(screen.getByText(/1 to 3\. Studio on SQLite keeps less/)).toBeInTheDocument();
    type("4");
    expect(saveButton()).toBeDisabled();
  });

  test("shows why a save was refused and keeps what was entered", async () => {
    await renderPage(settings());
    apiClient.put.mockRejectedValue({ response: { data: { errors: [{ detail: "retention refused" }] } } });
    type("9");
    fireEvent.click(saveButton());
    expect(await screen.findByText("retention refused")).toBeInTheDocument();
    expect(retention()).toHaveValue(9);
    expect(saveButton()).toBeEnabled();
  });

  test("shows a load error", async () => {
    apiClient.get.mockRejectedValue({ response: { data: { errors: [{ detail: "not for you" }] } } });
    render(<ContextLedgerSettings />, { wrapper: MemoryRouter });
    expect(await screen.findByText("not for you")).toBeInTheDocument();
  });
});
