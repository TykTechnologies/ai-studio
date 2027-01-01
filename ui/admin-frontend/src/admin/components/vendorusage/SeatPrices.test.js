import React from "react";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import SeatPrices from "./SeatPrices";

jest.mock("../../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn(), put: jest.fn(), delete: jest.fn() } }));

const vendors = [
  { id: "anthropic", name: "Anthropic", note: "Nobody knows who uses a seat." },
  { id: "grok", name: "Grok Build" },
];
const price = { id: 3, vendor: "anthropic", valid_from: "2026-11-01", price: 25, currency: "USD", seats: 40 };
const renderIt = (props) =>
  render(
    <ThemeProvider theme={testTheme}>
      <SeatPrices canWrite canDelete {...props} />
    </ThemeProvider>,
  );
const type = (label, value) => fireEvent.change(screen.getByLabelText(label), { target: { value } });

describe("SeatPrices", () => {
  beforeEach(() => {
    apiClient.get.mockResolvedValue({ data: { data: [price], vendors } });
    apiClient.put.mockResolvedValue({});
    apiClient.delete.mockResolvedValue({});
  });
  afterEach(() => jest.resetAllMocks());

  test("adds a price", async () => {
    renderIt();
    fireEvent.click(await screen.findByRole("button", { name: "Add seat price" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(screen.getByText("Enter a day, a price and the number of seats.")).toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();
    expect(screen.getByLabelText("Vendor")).not.toHaveAttribute("aria-disabled");
    expect(screen.getByLabelText("From")).toBeEnabled();
    type("From", "2026-12-01");
    type("Price of a seat per month", "30.5");
    type("Currency", "eur");
    type("Seats", "50");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/vendor-seat-prices", { vendor: "anthropic", valid_from: "2026-12-01", price: 30.5, currency: "EUR", seats: 50 }),
    );
    await waitFor(() => expect(apiClient.get).toHaveBeenCalledTimes(2));
  });

  test("says when a vendor does not report who uses a seat", async () => {
    renderIt();
    fireEvent.click(await screen.findByRole("button", { name: "Add seat price" }));
    expect(screen.getByText("Nobody knows who uses a seat.")).toBeInTheDocument();
    fireEvent.mouseDown(screen.getByLabelText("Vendor"));
    fireEvent.click(await screen.findByRole("option", { name: "Grok Build" }));
    expect(screen.queryByText("Nobody knows who uses a seat.")).not.toBeInTheDocument();
  });

  test("shows, edits and deletes prices", async () => {
    renderIt();
    expect(await screen.findByRole("row", { name: /2026-11-01/ })).toHaveTextContent("Anthropic2026-11-0140$25.00");
    fireEvent.click(screen.getByRole("button", { name: "Edit the price of Anthropic from 2026-11-01" }));
    expect(screen.getByLabelText("Seats")).toHaveValue(40);
    // Another vendor or day would add a price and leave this one.
    expect(screen.getByLabelText("Vendor")).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByLabelText("From")).toBeDisabled();
    type("Seats", "50");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/vendor-seat-prices", { vendor: "anthropic", valid_from: "2026-11-01", price: 25, currency: "USD", seats: 50 }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

    const ask = () => fireEvent.click(screen.getByRole("button", { name: "Delete the price of Anthropic from 2026-11-01" }));
    ask();
    expect(screen.getByRole("dialog")).toHaveTextContent("the price of Anthropic from 2026-11-01");
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    ask();
    expect(apiClient.delete).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Delete seat price" }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/vendor-seat-prices/3"));
    await waitFor(() => expect(apiClient.get).toHaveBeenCalledTimes(3));
  });

  test("says when a price could not be saved or deleted", async () => {
    apiClient.put.mockRejectedValue(new Error("no"));
    apiClient.delete.mockRejectedValue(new Error("no"));
    renderIt();
    fireEvent.click(await screen.findByRole("button", { name: /^Edit the price/ }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("The price could not be saved.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeEnabled();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    fireEvent.click(screen.getByRole("button", { name: /^Delete the price/ }));
    fireEvent.click(screen.getByRole("button", { name: "Delete seat price" }));
    expect(await screen.findByText("The price could not be deleted.")).toBeInTheDocument();
  });

  test("someone who can only read has no actions", async () => {
    renderIt({ canWrite: false, canDelete: false });
    await screen.findByText("2026-11-01");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });
});
