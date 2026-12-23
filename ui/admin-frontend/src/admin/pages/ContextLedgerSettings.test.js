import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import theme from "../theme";
import apiClient from "../utils/apiClient";
import ContextLedgerSettings from "./ContextLedgerSettings";

jest.mock("../utils/apiClient", () => ({ get: jest.fn(), put: jest.fn() }));

const settings = (over = {}) => ({
  enabled: true,
  retention_days: 7,
  max_retention_days: 30,
  database: "postgres",
  updated_at: null,
  ...over,
});

const renderPage = async (stored) => {
  apiClient.get.mockResolvedValue({ data: { data: stored } });
  // The API answers with what it stored.
  apiClient.put.mockImplementation((_, body) => Promise.resolve({ data: { data: { ...stored, ...body } } }));
  render(
    <ThemeProvider theme={theme}>
      <ContextLedgerSettings />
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
    expect(await screen.findByText(/^Saved\./)).toBeInTheDocument();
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
    await screen.findByText(/^Saved\./);
  });

  test("a shorter retention is saved only after the confirmation", async () => {
    await renderPage(settings());
    type("1");
    fireEvent.click(saveButton());
    let dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("from 7 days to 1 day. Detailed records older than that are deleted");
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
    render(<ContextLedgerSettings />);
    expect(await screen.findByText("not for you")).toBeInTheDocument();
  });
});
