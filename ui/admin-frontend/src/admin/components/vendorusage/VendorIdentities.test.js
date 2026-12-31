import React from "react";
import { act, render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import theme from "../../theme";
import apiClient from "../../utils/apiClient";
import VendorIdentities from "./VendorIdentities";

jest.mock("../../utils/apiClient", () => ({ get: jest.fn(), post: jest.fn(), put: jest.fn(), delete: jest.fn() }));

const path = "/vendor-identities/github_copilot";
const ana = { id: "1", name: "octo-ana", last_day: "2026-12-27", user: { id: 7, name: "Ana", email: "ana@example.com" } };
const ben = { id: "2", name: "octo-ben", last_day: null, user: null };

const respond = (data, total = data.length) => apiClient.get.mockResolvedValue({ data: { data, total, unmapped: 1 } });

const renderIt = (canWrite = true) =>
  render(
    <ThemeProvider theme={theme}>
      <VendorIdentities vendor={{ id: "github_copilot", name: "GitHub Copilot" }} canWrite={canWrite} />
    </ThemeProvider>,
  );

const lastParams = () => apiClient.get.mock.calls[apiClient.get.mock.calls.length - 1][1].params;

describe("VendorIdentities", () => {
  beforeEach(() => {
    respond([ana, ben]);
    apiClient.put.mockResolvedValue({});
    apiClient.delete.mockResolvedValue({});
  });
  afterEach(() => jest.resetAllMocks());

  test("lists the users, and sets and removes a Studio user", async () => {
    renderIt();
    expect(await screen.findByTestId("vendor-identity-1")).toHaveTextContent(/octo-ana.*2026-12-27.*Ana \(ana@example.com\)/);
    expect(screen.getByTestId("vendor-identity-2")).toHaveTextContent("Not set");
    expect(screen.getByLabelText("Only without a Studio user (1)")).not.toBeChecked();
    expect(screen.queryByLabelText("Remove the Studio user of octo-ben (ID 2)")).not.toBeInTheDocument();

    fireEvent.click(screen.getByLabelText("Set the Studio user of octo-ben (ID 2)"));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(within(dialog).getByText("Enter an email address.")).toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();
    fireEvent.change(within(dialog).getByLabelText("Email address"), { target: { value: " ben@example.com " } });
    apiClient.put.mockRejectedValueOnce({ response: { data: { errors: [{ detail: "no Studio user has this email address" }] } } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByText("no Studio user has this email address")).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(apiClient.put).toHaveBeenLastCalledWith(`${path}/2`, { email: "ben@example.com" });
    expect(apiClient.get).toHaveBeenCalledTimes(2);

    fireEvent.click(screen.getByLabelText("Remove the Studio user of octo-ana (ID 1)"));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith(`${path}/1`));
    await waitFor(() => expect(apiClient.get).toHaveBeenCalledTimes(3));
  });

  test("searches, filters and turns pages", async () => {
    respond([ana], 60);
    renderIt();
    await screen.findByTestId("vendor-identity-1");
    expect(lastParams()).toEqual({ search: "", unmapped: false, page: 1, page_size: 25 });
    fireEvent.click(screen.getByLabelText("Go to page 3"));
    await waitFor(() => expect(lastParams().page).toBe(3));
    fireEvent.click(screen.getByLabelText(/^Only without/));
    await waitFor(() => expect(lastParams()).toEqual({ search: "", unmapped: true, page: 1, page_size: 25 }));
    respond([]);
    fireEvent.change(screen.getByLabelText("Search users"), { target: { value: "cat " } });
    expect(await screen.findByText("No user matches.")).toBeInTheDocument();
    expect(lastParams().search).toBe("cat");
  });

  test("goes back when the last page is gone", async () => {
    respond([ana], 26);
    renderIt();
    await screen.findByTestId("vendor-identity-1");
    apiClient.get.mockImplementation((_, { params }) => Promise.resolve({ data: { data: params.page === 1 ? [ben] : [], total: 25, unmapped: 1 } }));
    fireEvent.click(screen.getByLabelText("Go to page 2"));
    expect(await screen.findByTestId("vendor-identity-2")).toBeInTheDocument();
    expect(lastParams().page).toBe(1);
  });

  test("a slow answer does not replace a newer one", async () => {
    let slow;
    apiClient.get.mockImplementationOnce(() => new Promise((resolve) => (slow = resolve)));
    renderIt();
    respond([ben]);
    fireEvent.click(screen.getByLabelText(/^Only without/));
    expect(await screen.findByTestId("vendor-identity-2")).toBeInTheDocument();
    await act(async () => slow({ data: { data: [ana], total: 1, unmapped: 0 } }));
    expect(screen.getByTestId("vendor-identity-2")).toBeInTheDocument();
    expect(screen.queryByTestId("vendor-identity-1")).not.toBeInTheDocument();
  });

  test("two accounts with the same name can be told apart", async () => {
    respond([ana, { ...ben, name: ana.name }]);
    renderIt();
    expect(await screen.findByTestId("vendor-identity-1")).toHaveTextContent("octo-ana (ID 1)");
    fireEvent.click(screen.getByLabelText("Set the Studio user of octo-ana (ID 2)"));
    expect(await screen.findByRole("dialog")).toHaveTextContent("Studio user of octo-ana (ID 2)");
  });

  test("an action that ends after a new search shows that search", async () => {
    let removed;
    apiClient.delete.mockImplementationOnce(() => new Promise((resolve) => (removed = resolve)));
    renderIt();
    fireEvent.click(await screen.findByLabelText("Remove the Studio user of octo-ana (ID 1)"));
    fireEvent.click(screen.getByLabelText(/^Only without/));
    await waitFor(() => expect(lastParams().unmapped).toBe(true));
    await act(async () => removed({}));
    await waitFor(() => expect(apiClient.get).toHaveBeenCalledTimes(3));
    expect(lastParams().unmapped).toBe(true);
  });

  test("imports a CSV file and names the lines that were left out", async () => {
    renderIt();
    await screen.findByTestId("vendor-identity-1");
    apiClient.post.mockResolvedValue({ data: { mapped: 2, unchanged: 1, refused: [{ line: 5, reason: "no Studio user has this email address" }] } });
    const text = "username,email\nocto-ben,ben@example.com";
    const file = new File([text], "users.csv", { type: "text/csv" });
    file.text = () => Promise.resolve(text);
    fireEvent.change(screen.getByLabelText("CSV file for GitHub Copilot"), { target: { files: [file] } });
    expect(await screen.findByText(/^2 set, 1 already as in the file, 1 left out/)).toBeInTheDocument();
    expect(screen.getByText("Line 5: no Studio user has this email address")).toBeInTheDocument();
    expect(apiClient.post).toHaveBeenCalledWith(`${path}/import`, { csv: text });
    await waitFor(() => expect(apiClient.get).toHaveBeenCalledTimes(2));
  });

  test("shows the first of many lines that were left out", async () => {
    renderIt();
    await screen.findByTestId("vendor-identity-1");
    const refused = Array.from({ length: 150 }, (_, i) => ({ line: i + 2, reason: "no" }));
    apiClient.post.mockResolvedValue({ data: { mapped: 0, unchanged: 0, refused } });
    const file = new File(["x"], "users.csv", { type: "text/csv" });
    file.text = () => Promise.resolve("x");
    fireEvent.change(screen.getByLabelText("CSV file for GitHub Copilot"), { target: { files: [file] } });
    expect(await screen.findByText("Line 101: no")).toBeInTheDocument();
    expect(screen.queryByText("Line 102: no")).not.toBeInTheDocument();
    expect(screen.getByText("and 50 more")).toBeInTheDocument();
  });

  test("someone who can only read cannot change anything", async () => {
    renderIt(false);
    await screen.findByTestId("vendor-identity-1");
    expect(screen.queryByText("Import CSV")).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/Studio user of/)).not.toBeInTheDocument();
  });
});
