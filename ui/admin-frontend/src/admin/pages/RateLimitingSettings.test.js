import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../utils/testTheme";
import apiClient from "../utils/apiClient";
import RateLimitingSettings, { namespaceRows, fallbackWarning } from "./RateLimitingSettings";
import SecretPicker from "../components/common/SecretPicker";

jest.mock("../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), put: jest.fn(), delete: jest.fn() },
}));

const settingsResponse = (settings, llmNamespaces) => ({ data: { data: { settings, llm_namespaces: llmNamespaces } } });
const secretsResponse = { data: { data: [{ id: 1, attributes: { var_name: "REDIS_PW" } }, { id: 2, attributes: { var_name: "OTHER" } }] }, headers: {} };

const renderPage = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <RateLimitingSettings />
    </ThemeProvider>,
  );

const redisDefault = { namespace: "", backend: "redis", redis_url: "redis://r:6379/0", redis_password: "[redacted]", redis_password_set: true, fail_open: true };

describe("namespace detection and the fallback warning", () => {
  it("shows Default first, then every namespace with a row or an LLM", () => {
    const rows = namespaceRows([{ ...redisDefault }, { namespace: "us", backend: "memory", fail_open: true }], ["eu", "us"], ["apac"]);
    expect(rows.map((r) => [r.namespace, r.saved])).toEqual([
      ["", true],
      ["apac", false],
      ["eu", false],
      ["us", true],
    ]);
    expect(namespaceRows([], [])[0]).toMatchObject({ namespace: "", backend: "memory", saved: false });
  });

  it("warns about an LLM namespace without its own row", () => {
    const [def, eu] = namespaceRows([redisDefault], ["eu"]);
    expect(fallbackWarning(eu, def, ["eu"])).toMatch(/^LLMs use namespace "eu", so it stays listed\. .*use the Default settings/);
    const [memDef, eu2] = namespaceRows([], ["eu"]);
    expect(fallbackWarning(eu2, memDef, ["eu"])).toMatch(/each edge in it counts in memory/);
    expect(fallbackWarning(def, def, ["eu"])).toBeNull();
    const [, apac] = namespaceRows([], [], ["apac"]);
    expect(fallbackWarning(apac, memDef, [])).toBeNull();
  });
});

describe("RateLimitingSettings", () => {
  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockImplementation((url) =>
      url === "/secrets" ? Promise.resolve(secretsResponse) : Promise.resolve(settingsResponse([redisDefault], ["eu"])),
    );
    apiClient.put.mockImplementation((url, body) => Promise.resolve({ data: { data: { ...body } } }));
  });

  it("shows the address that Studio sees, and what to do if it is the proxy's", async () => {
    apiClient.get.mockImplementation((url) => Promise.resolve(url === "/secrets" ? secretsResponse : { data: { data: { settings: [], llm_namespaces: [], client_address: "203.0.113.9" } } }));
    renderPage();
    expect(await screen.findByText("203.0.113.9")).toBeInTheDocument();
    expect(screen.getByText(/set TRUSTED_PROXIES to the addresses of all your proxies that add the client.s address/i)).toBeInTheDocument();
    expect(screen.getByText(/set TRUSTED_PROXIES to none, also if its address is private/)).toBeInTheDocument();
  });

  it("shows a fieldset per namespace with the fallback warning, and never the stored password", async () => {
    renderPage();
    const def = await screen.findByTestId("rate-limit-ns-default");
    const eu = screen.getByTestId("rate-limit-ns-eu");
    expect(within(eu).getByText(/use the Default settings/)).toBeInTheDocument();
    expect(within(def).queryByRole("alert")).not.toBeInTheDocument();
    expect(within(def).getByText("A value is set (hidden).")).toBeInTheDocument();
    expect(screen.queryByDisplayValue("[redacted]")).not.toBeInTheDocument();
  });

  it("saves a secret chosen from the picker as $SECRET/<name>", async () => {
    renderPage();
    const def = await screen.findByTestId("rate-limit-ns-default");
    fireEvent.click(within(def).getByRole("button", { name: "Stored secret" }));
    const input = await within(def).findByRole("combobox", { name: "Secret" });
    fireEvent.mouseDown(input);
    fireEvent.click(await screen.findByRole("option", { name: "REDIS_PW" }));
    fireEvent.click(within(def).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(apiClient.put).toHaveBeenCalled());
    expect(apiClient.put).toHaveBeenCalledWith("/rate-limit-settings/default", {
      backend: "redis", redis_url: "redis://r:6379/0", fail_open: true, redis_password: "$SECRET/REDIS_PW",
    });
  });

  it("keeps the stored password when it is left alone, and requires a URL for Redis", async () => {
    renderPage();
    const eu = await screen.findByTestId("rate-limit-ns-eu");
    fireEvent.mouseDown(within(eu).getByRole("combobox", { name: /Counter storage/ }));
    fireEvent.click(await screen.findByRole("option", { name: /Redis \(shared/ }));
    fireEvent.click(within(eu).getByRole("button", { name: "Save" }));
    expect(await within(eu).findByText("A Redis URL is required for the Redis backend")).toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();

    const def = screen.getByTestId("rate-limit-ns-default");
    fireEvent.click(within(def).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(apiClient.put).toHaveBeenCalledWith("/rate-limit-settings/default", expect.objectContaining({ redis_password: "[redacted]" })));
  });

  it("keeps the stored password after toggling the picker back and forth, then saving", async () => {
    renderPage();
    const def = await screen.findByTestId("rate-limit-ns-default");
    fireEvent.click(within(def).getByRole("button", { name: "Stored secret" }));
    await within(def).findByRole("combobox", { name: "Secret" });
    fireEvent.click(within(def).getByRole("button", { name: "Value" }));
    expect(within(def).getByText("A value is set (hidden).")).toBeInTheDocument();
    fireEvent.click(within(def).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/rate-limit-settings/default", expect.objectContaining({ redis_password: "[redacted]" })),
    );
  });

  it("keeps a password saved in this session after a later toggle and save", async () => {
    const euSaved = { namespace: "eu", backend: "redis", redis_url: "redis://eu:6379/0", redis_password: "[redacted]", redis_password_set: true, fail_open: true, updated_at: "2026-12-02T10:00:00Z" };
    let saved = false;
    apiClient.get.mockImplementation((url) =>
      url === "/secrets"
        ? Promise.resolve(secretsResponse)
        : Promise.resolve(settingsResponse(saved ? [redisDefault, euSaved] : [redisDefault], ["eu"])),
    );
    apiClient.put.mockImplementation((url, body) => {
      saved = true;
      return Promise.resolve({ data: { data: { ...euSaved } } });
    });
    renderPage();
    let eu = await screen.findByTestId("rate-limit-ns-eu");
    fireEvent.mouseDown(within(eu).getByRole("combobox", { name: /Counter storage/ }));
    fireEvent.click(await screen.findByRole("option", { name: /Redis \(shared/ }));
    fireEvent.change(within(eu).getByLabelText("Redis URL"), { target: { value: "redis://eu:6379/0" } });
    fireEvent.change(within(eu).getByLabelText("Value"), { target: { value: "first-pw" } });
    fireEvent.click(within(eu).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(apiClient.put).toHaveBeenCalledTimes(1));
    expect(apiClient.put.mock.calls[0][1].redis_password).toBe("first-pw");

    eu = screen.getByTestId("rate-limit-ns-eu");
    await within(eu).findByText("A value is set (hidden).");
    expect(within(eu).getByText(/Saved\. Edges get it/)).toBeInTheDocument();
    fireEvent.click(within(eu).getByRole("button", { name: "Stored secret" }));
    await within(eu).findByRole("combobox", { name: "Secret" });
    fireEvent.click(within(eu).getByRole("button", { name: "Value" }));
    fireEvent.click(within(eu).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(apiClient.put).toHaveBeenCalledTimes(2));
    expect(apiClient.put.mock.calls[1][1].redis_password).toBe("[redacted]");
  });

  it("keeps unsaved edits while a namespace name is typed", async () => {
    renderPage();
    let def = await screen.findByTestId("rate-limit-ns-default");
    fireEvent.change(within(def).getByLabelText("Redis URL"), { target: { value: "redis://edited:6379/0" } });
    fireEvent.change(screen.getByLabelText("Namespace"), { target: { value: "ap" } });
    def = screen.getByTestId("rate-limit-ns-default");
    expect(within(def).getByLabelText("Redis URL")).toHaveValue("redis://edited:6379/0");
  });

  it("saves a memory row whose hidden password picker was left without a secret", async () => {
    renderPage();
    const def = await screen.findByTestId("rate-limit-ns-default");
    fireEvent.click(within(def).getByRole("button", { name: "Stored secret" }));
    await within(def).findByRole("combobox", { name: "Secret" });
    fireEvent.mouseDown(within(def).getByRole("combobox", { name: /Counter storage/ }));
    fireEvent.click(await screen.findByRole("option", { name: /Memory/ }));
    fireEvent.click(within(def).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/rate-limit-settings/default", { backend: "memory", redis_url: "redis://r:6379/0", fail_open: true }),
    );
  });

  it("requires a secret to be chosen, and shows a save failure from the API", async () => {
    apiClient.put.mockRejectedValue({ response: { data: { errors: [{ detail: "redis_url: bad scheme" }] } } });
    renderPage();
    const def = await screen.findByTestId("rate-limit-ns-default");
    fireEvent.click(within(def).getByRole("button", { name: "Stored secret" }));
    await within(def).findByRole("combobox", { name: "Secret" });
    fireEvent.click(within(def).getByRole("button", { name: "Save" }));
    expect(await within(def).findByText("Choose a secret")).toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();

    fireEvent.click(within(def).getByRole("button", { name: "Value" }));
    fireEvent.click(within(def).getByRole("button", { name: "Save" }));
    expect(await within(def).findByText("redis_url: bad scheme")).toBeInTheDocument();
  });

  it("adds a namespace and deletes a namespace's row", async () => {
    apiClient.get.mockResolvedValue(settingsResponse([redisDefault, { namespace: "us", backend: "memory", fail_open: true }], []));
    apiClient.delete.mockResolvedValue({});
    renderPage();
    await screen.findByTestId("rate-limit-ns-us");
    fireEvent.change(screen.getByLabelText("Namespace"), { target: { value: "apac" } });
    fireEvent.click(screen.getByRole("button", { name: "Add namespace" }));
    expect(screen.getByTestId("rate-limit-ns-apac")).toBeInTheDocument();
    expect(within(screen.getByTestId("rate-limit-ns-default")).queryByRole("button", { name: "Delete settings" })).not.toBeInTheDocument();

    fireEvent.click(within(screen.getByTestId("rate-limit-ns-us")).getByRole("button", { name: "Delete settings" }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/rate-limit-settings/us"));
  });

  it("removes an added namespace that was never saved, without calling the API", async () => {
    apiClient.get.mockResolvedValue(settingsResponse([redisDefault, { namespace: "us", backend: "memory", fail_open: true }], ["eu"]));
    renderPage();
    await screen.findByTestId("rate-limit-ns-us");
    fireEvent.change(screen.getByLabelText("Namespace"), { target: { value: "apac" } });
    fireEvent.click(screen.getByRole("button", { name: "Add namespace" }));
    const apac = screen.getByTestId("rate-limit-ns-apac");
    expect(within(apac).queryByRole("button", { name: "Delete settings" })).not.toBeInTheDocument();
    // Saved rows, rows LLMs use and the Default have no Remove.
    for (const ns of ["default", "us", "eu"]) {
      expect(within(screen.getByTestId(`rate-limit-ns-${ns}`)).queryByRole("button", { name: "Remove" })).not.toBeInTheDocument();
    }

    fireEvent.click(within(apac).getByRole("button", { name: "Remove" }));
    expect(screen.queryByTestId("rate-limit-ns-apac")).not.toBeInTheDocument();
    expect(apiClient.delete).not.toHaveBeenCalled();
    expect(apiClient.put).not.toHaveBeenCalled();
  });

  it("keeps a namespace LLMs use after its settings are deleted, and says why", async () => {
    const withEu = settingsResponse([redisDefault, { namespace: "eu", backend: "memory", fail_open: true, updated_at: "t1" }], ["eu"]);
    apiClient.get.mockResolvedValueOnce(withEu).mockResolvedValue(settingsResponse([redisDefault], ["eu"]));
    apiClient.delete.mockResolvedValue({});
    renderPage();
    const eu = await screen.findByTestId("rate-limit-ns-eu");
    expect(within(eu).queryByRole("alert")).not.toBeInTheDocument();

    fireEvent.click(within(eu).getByRole("button", { name: "Delete settings" }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/rate-limit-settings/eu"));
    await waitFor(() =>
      expect(within(screen.getByTestId("rate-limit-ns-eu")).queryByRole("button", { name: "Delete settings" })).not.toBeInTheDocument(),
    );
    const after = screen.getByTestId("rate-limit-ns-eu");
    expect(within(after).getByText(/Settings deleted/)).toBeInTheDocument();
    expect(
      within(after).getByText(/LLMs use namespace "eu", so it stays listed\. .*use the Default settings/),
    ).toBeInTheDocument();
    expect(within(after).queryByRole("button", { name: "Remove" })).not.toBeInTheDocument();
  });
});

describe("SecretPicker", () => {
  const renderPicker = (value, onChange = jest.fn()) => {
    render(
      <ThemeProvider theme={testTheme}>
        <SecretPicker label="Password" value={value} onChange={onChange} />
      </ThemeProvider>,
    );
    return onChange;
  };

  beforeEach(() => {
    jest.clearAllMocks();
    apiClient.get.mockResolvedValue(secretsResponse);
  });

  it("shows a reference as the chosen secret", async () => {
    renderPicker("$SECRET/OTHER");
    expect(await screen.findByDisplayValue("OTHER")).toBeInTheDocument();
    expect(apiClient.get).toHaveBeenCalledWith("/secrets", expect.anything());
  });

  it("masks a typed value and never shows a stored one", () => {
    const onChange = renderPicker("");
    const field = screen.getByLabelText("Value");
    expect(field).toHaveAttribute("type", "password");
    fireEvent.change(field, { target: { value: "hunter2" } });
    expect(onChange).toHaveBeenCalledWith("hunter2");
  });

  it("stays on Stored secret, with none chosen, when the choice is cleared", async () => {
    const onChange = renderPicker("$SECRET/OTHER");
    await screen.findByDisplayValue("OTHER");
    fireEvent.click(screen.getByTitle("Clear"));
    expect(onChange).toHaveBeenCalledWith("$SECRET/");
  });

  it("offers to replace a stored value without revealing it", () => {
    const onChange = renderPicker("[redacted]");
    expect(screen.getByText("A value is set (hidden).")).toBeInTheDocument();
    expect(screen.queryByDisplayValue("[redacted]")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Replace or clear" }));
    expect(onChange).toHaveBeenCalledWith("");
  });
});
