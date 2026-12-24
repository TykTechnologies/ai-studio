import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { UnsavedChangesProvider } from "../../components/unsaved-changes";
import testTheme from "../utils/testTheme";
import apiClient from "../utils/apiClient";
import Taxonomies from "./Taxonomies";
import TaxonomyDetail from "./TaxonomyDetail";

jest.mock("../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));

const answer = (data) => Promise.resolve({ data: { data } });
const refuse = (detail) => Promise.reject({ response: { data: { errors: [{ detail }] } } });

const starter = [
  { id: 20, key: "user_input", name: "User input", description: "What the user wrote.", parent: "" },
  { id: 21, key: "user_input.attachment", name: "Attachments", description: "", parent: "user_input" },
  { id: 61, key: "answer", name: "Answers", description: "Text the model wrote.", parent: "" },
  { id: 90, key: "unclassified", name: "Unclassified", description: "", parent: "" },
];
const legal = { id: 1000, key: "legal", name: "Legal", description: "", parent: "user_input" };
const contracts = { id: 1001, key: "legal.contracts", name: "Contracts", description: "", parent: "legal" };
const published = { id: 1, version: 1, published_at: "2026-12-01T00:00:00Z", updated_at: "t0" };
const draft = { id: 2, version: 1, published_at: null, updated_at: "t1" };

let ours;
let categories;
const coding = { id: 1, slug: "coding", name: "Coding", description: "", builtin: true, current_version_id: 1, versions: [published] };

const renderAt = (path) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[`/admin/context-ledger/taxonomies${path}`]}>
        <UnsavedChangesProvider>
          <Routes>
            <Route path="/admin/context-ledger/taxonomies" element={<Taxonomies />} />
            <Route path="/admin/context-ledger/taxonomies/:id" element={<TaxonomyDetail />} />
          </Routes>
        </UnsavedChangesProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );

const button = (name) => screen.getByRole("button", { name });
const fill = (label, value) => fireEvent.change(screen.getByLabelText(new RegExp(`^${label}`)), { target: { value } });
const partOf = async (name) => {
  fireEvent.mouseDown(screen.getByRole("combobox", { name: "Part of" }));
  fireEvent.click(await screen.findByRole("option", { name }));
};
const rowMenu = async (name, item) => {
  fireEvent.click(button(`Actions for ${name}`));
  return screen.findByRole("menuitem", { name: item });
};

beforeEach(() => {
  jest.clearAllMocks();
  ours = { id: 2, slug: "ours", name: "Ours", description: "", builtin: false, current_version_id: null, versions: [draft] };
  categories = [...starter, legal, contracts];
  apiClient.get.mockImplementation((url) => {
    if (url === "/taxonomies") return answer([coding, ours]);
    if (url === "/ledger-settings") return answer({ taxonomy_version_id: 0 });
    if (url === "/taxonomies/1/versions/1") return answer({ ...published, categories: starter });
    if (url === "/taxonomies/2/versions/1") return answer({ ...draft, categories });
    return refuse(`unexpected ${url}`);
  });
  apiClient.put.mockImplementation((_, body) => answer({ ...draft, updated_at: "t2", categories: body.categories }));
});

test("lists the taxonomies and forks one", async () => {
  apiClient.post.mockReturnValue(answer(ours));
  renderAt("");
  const row = await screen.findByRole("row", { name: /^Coding/ });
  expect(within(row).getByText("Version 1")).toBeInTheDocument();
  expect(within(screen.getByRole("row", { name: /^Ours/ })).getByText("Not published")).toBeInTheDocument();
  fireEvent.click(await rowMenu("Coding", "Fork the current version"));
  fill("Name", " Ours ");
  fill("Slug", "ours");
  fireEvent.click(button("Fork"));
  expect(await screen.findByRole("heading", { name: "Ours" })).toBeInTheDocument();
  expect(apiClient.post).toHaveBeenCalledWith("/taxonomies", { from_version_id: 1, slug: "ours", name: "Ours", description: "" });
});

test("the built-in taxonomy can only be forked", async () => {
  renderAt("/1");
  await screen.findByText("What the user wrote.");
  expect(button("Fork this version")).toBeInTheDocument();
  ["Edit details", "Start a new version", "Add category", "Publish"].forEach((name) =>
    expect(screen.queryByRole("button", { name })).not.toBeInTheDocument(),
  );
});

test("adds a category and saves the draft, then publishes it", async () => {
  renderAt("/2");
  await screen.findByText("Legal");
  expect(button("Save draft")).toBeDisabled();
  fireEvent.click(button("Add category"));
  fill("Name", "Code review!");
  expect(screen.getByText(/^Only a classifier model fills an added category/)).toBeInTheDocument();
  await partOf("Answers");
  expect(screen.getByText("The classifier never gets content of “Answers”, so this category is never filled.")).toBeInTheDocument();
  await partOf("User input");
  expect(screen.getByLabelText(/^Key/)).toHaveValue("user_input.code_review");
  fireEvent.click(button("Add"));
  await waitFor(() => expect(button("Publish")).toBeDisabled());
  fireEvent.click(button("Save draft"));
  await screen.findByText("The draft is saved.");
  const [url, body] = apiClient.put.mock.calls[0];
  expect(url).toBe("/taxonomies/2/draft");
  expect(body.updated_at).toBe("t1");
  expect(body.categories).toHaveLength(7);
  expect(body.categories[6]).toEqual({ key: "user_input.code_review", name: "Code review!", description: "", parent: "user_input" });

  apiClient.post.mockReturnValue(answer({ ...draft, published_at: "2026-12-24T00:00:00Z", categories }));
  fireEvent.click(button("Publish"));
  fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Publish" }));
  expect(await screen.findByText(/^Version 1 is published.*Past sessions keep their version/)).toBeInTheDocument();
  expect(apiClient.post).toHaveBeenCalledWith("/taxonomies/2/publish", { updated_at: "t2" });
  expect(screen.queryByRole("button", { name: "Add category" })).not.toBeInTheDocument();
});

test("a starter category cannot be removed; one below a removed one moves up", async () => {
  renderAt("/2");
  await screen.findByText("Legal");
  expect(await rowMenu("Answers", "Remove")).toHaveAttribute("aria-disabled", "true");
  fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" });
  await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());
  fireEvent.click(await rowMenu("Legal", "Remove"));
  await waitFor(() => expect(screen.queryByText("Legal")).not.toBeInTheDocument());
  fireEvent.click(button("Save draft"));
  await screen.findByText("The draft is saved.");
  expect(apiClient.put.mock.calls[0][1].categories.at(-1)).toMatchObject({ key: "legal.contracts", parent: "user_input" });
});

test("a category cannot be part of itself, of one below it, or of the unclassified ones", async () => {
  renderAt("/2");
  await screen.findByText("Legal");
  fireEvent.click(await rowMenu("Legal", "Edit"));
  fireEvent.mouseDown(await screen.findByRole("combobox", { name: "Part of" }));
  const options = await screen.findAllByRole("option");
  expect(options.map((o) => o.textContent)).toEqual(["Nothing", "User input", "Attachments", "Answers"]);
});

test("a refused save keeps the changes until the stored draft is loaded", async () => {
  renderAt("/2");
  await screen.findByText("Legal");
  apiClient.put.mockImplementation(() => refuse("the draft was changed since it was read; read it again"));
  fireEvent.click(await rowMenu("Contracts", "Remove"));
  await waitFor(() => expect(screen.queryByText("Contracts")).not.toBeInTheDocument());
  fireEvent.click(button("Save draft"));
  expect(await screen.findByText(/read it again/)).toBeInTheDocument();
  expect(screen.queryByText("Contracts")).not.toBeInTheDocument();
  fireEvent.click(button("Load the stored draft"));
  expect(await screen.findByText("Contracts")).toBeInTheDocument();
  expect(screen.queryByText(/read it again/)).not.toBeInTheDocument();
});

test("discarding the only draft leads back to the list", async () => {
  apiClient.delete.mockResolvedValue({});
  renderAt("/2");
  await screen.findByText("Legal");
  fireEvent.click(button("Discard draft"));
  const dialog = await screen.findByRole("dialog");
  expect(dialog).toHaveTextContent("never published, so it is removed");
  fireEvent.click(within(dialog).getByRole("button", { name: "Discard" }));
  expect(await screen.findByRole("heading", { name: "Taxonomies" })).toBeInTheDocument();
  expect(apiClient.delete).toHaveBeenCalledWith("/taxonomies/2/draft", { params: { updated_at: "t1" } });
});

test("renames a taxonomy", async () => {
  renderAt("/2");
  await screen.findByText("Legal");
  fireEvent.click(button("Edit details"));
  fill("Name", "Our own");
  apiClient.put.mockImplementation(() => {
    ours = { ...ours, name: "Our own" };
    return answer(ours);
  });
  fireEvent.click(button("Save"));
  expect(await screen.findByRole("heading", { name: "Our own" })).toBeInTheDocument();
  expect(apiClient.put).toHaveBeenCalledWith("/taxonomies/2", { name: "Our own", description: "" });
});
