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

const LUNA = { id: 7, name: "Luna", vendor: "openai", model: "gpt-6-luna", privacy_score: 50, blocks: 2000, cost: 0.5, currency: "USD" };
const report = (over = {}) => ({
  days: 7,
  recorded_blocks: 9000,
  llms: [LUNA],
  unscored_llms: [],
  classifier_calls: 0,
  usage: [],
  privacy_blocks: 0,
  not_attempted_blocks: 0,
  ...over,
});

const settings = (over = {}) => ({
  enabled: true,
  retention_days: 7,
  max_retention_days: 30,
  database: "postgres",
  updated_at: null,
  taxonomy_version_id: 0,
  classifier_llm_id: 0,
  classifier_sample: 0,
  ...over,
});

const renderPage = async (stored, classifier = report()) => {
  const answers = { "/taxonomies": taxonomies, "/ledger-settings": stored, "/ledger-classifier": classifier };
  apiClient.get.mockImplementation((url) => Promise.resolve({ data: { data: answers[url] } }));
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

  const chooseLuna = async () => {
    fireEvent.mouseDown(screen.getByRole("combobox", { name: "Model provider" }));
    fireEvent.click(await screen.findByRole("option", { name: "Luna (gpt-6-luna), privacy score 50" }));
  };

  test("a classifier is chosen with an estimate and what it gets", async () => {
    await renderPage(settings(), report({ unscored_llms: ["Claude EU", "Old"] }));
    expect(screen.queryByLabelText("Sample (%)")).not.toBeInTheDocument();
    expect(screen.queryByTestId("classifier-usage")).not.toBeInTheDocument();
    await chooseLuna();
    expect(screen.getByText(/including what developers write, is sent to this provider/)).toBeInTheDocument();
    expect(screen.getByText(/may go to any classifier: Claude EU, Old\./)).toBeInTheDocument();
    expect(screen.getByTestId("classifier-estimate")).toHaveTextContent(/^Estimate: at most about \$0\.50 for 7 days\. .* 2,000 blocks/);
    fireEvent.change(screen.getByLabelText("Sample (%)"), { target: { value: "0" } });
    expect(saveButton()).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Sample (%)"), { target: { value: "10" } });
    expect(screen.getByTestId("classifier-estimate")).toHaveTextContent(/about \$0\.05 for 7 days\. .* 200 blocks/);
    fireEvent.click(saveButton());
    expect(await screen.findByText(/^Saved\. Edges get/)).toBeInTheDocument();
    expect(apiClient.put).toHaveBeenCalledWith("/ledger-settings", {
      enabled: true,
      retention_days: 7,
      classifier_llm_id: 7,
      classifier_sample: 0.1,
    });
    expect(screen.getByTestId("classifier-usage")).toHaveTextContent("It was not called.");
  });

  test.each([
    ["no traffic", { recorded_blocks: 0 }, /^No estimate: the context ledger recorded nothing/],
    ["nothing to ask about", { llms: [{ ...LUNA, blocks: 0, cost: 0 }] }, /nothing in the last 7 days that this model would be asked about/],
    ["no price", { llms: [{ ...LUNA, cost: null, currency: "" }] }, /^No estimate: gpt-6-luna has no model price\. There were at most 2,000 blocks/],
  ])("with %s it says so instead of a cost of 0", async (_, over, text) => {
    await renderPage(settings(), report(over));
    await chooseLuna();
    expect(screen.getByTestId("classifier-estimate")).toHaveTextContent(text);
    expect(screen.getByTestId("classifier-estimate")).not.toHaveTextContent("$");
  });

  test("the estimate says that it counts the calls of a classifier that ran", async () => {
    await renderPage(settings(), report({ classifier_calls: 1200 }));
    await chooseLuna();
    expect(screen.getByTestId("classifier-estimate")).toHaveTextContent(
      /^Estimate: at most about .* counts the 1,200 calls to classifiers in that time, so some content can be in it twice\.$/,
    );
  });

  test("shows what the classifier did, and switches it off", async () => {
    await renderPage(
      settings({ classifier_llm_id: 7, classifier_sample: 0.07 }),
      report({
        usage: [{ currency: "EUR", calls: 1200, cost: 1.5 }, { currency: "USD", calls: 1, cost: 2 }],
        privacy_blocks: 1,
        not_attempted_blocks: 30,
      }),
    );
    expect(screen.getByLabelText("Sample (%)")).toHaveValue(7);
    expect(saveButton()).toBeDisabled();
    const usage = await screen.findByTestId("classifier-usage");
    expect(usage).toHaveTextContent("1,201 calls, estimated cost €1.50 + $2.00.");
    expect(usage).toHaveTextContent("sampling: 30 blocks. As its privacy score is too low: 1 block.");
    fireEvent.mouseDown(screen.getByRole("combobox", { name: "Model provider" }));
    fireEvent.click(await screen.findByRole("option", { name: "None" }));
    expect(screen.queryByTestId("classifier-usage")).not.toBeInTheDocument();
    fireEvent.click(saveButton());
    await screen.findByText(/^Saved\. Edges get/);
    expect(apiClient.put).toHaveBeenCalledWith("/ledger-settings", { enabled: true, retention_days: 7, classifier_llm_id: 0 });
  });

  test("names a classifier that cannot be used any more", async () => {
    await renderPage(settings({ classifier_llm_id: 9, classifier_sample: 1 }));
    expect(await screen.findByText("Provider 9, which cannot be used now")).toBeInTheDocument();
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
