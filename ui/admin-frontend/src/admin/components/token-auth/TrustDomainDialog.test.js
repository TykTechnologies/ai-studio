import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import apiClient from "../../utils/apiClient";
import TrustDomainDialog, { trustDomainBody, trustDomainDraft, validateTrustDomain } from "./TrustDomainDialog";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), put: jest.fn(), post: jest.fn(), delete: jest.fn() },
}));

const ok = (data) => Promise.resolve({ data: { data }, headers: {} });
const fail = (status, detail) => Promise.reject({ response: { status, data: { errors: [{ detail }] } } });

const stored = {
  id: 7,
  name: "Prod mesh",
  trust_domain: "prod.example.org",
  audiences: ["ai-studio", "gateway"],
  bundle_source: "static",
  static_bundle: '{"keys":[]}',
  bundle_endpoint_url: "",
  ca_bundle: "",
  enabled: true,
};

let onClose;
let onSaved;
beforeEach(() => {
  jest.clearAllMocks();
  onClose = jest.fn();
  onSaved = jest.fn();
  apiClient.put.mockImplementation((url, body) => ok(body));
  apiClient.post.mockImplementation((url, body) => ok({ id: 99, ...body }));
});

const openDialog = (trustDomain = null) => {
  render(
    <ThemeProvider theme={testTheme}>
      <TrustDomainDialog trustDomain={trustDomain} onClose={onClose} onSaved={onSaved} />
    </ThemeProvider>,
  );
  return screen.getByRole("dialog");
};

// The bundle source select shows "Static bundle" too, so fields are found as textboxes.
const type = (dialog, label, value) => fireEvent.change(within(dialog).getByRole("textbox", { name: label }), { target: { value } });
const addAudience = (dialog, value) => {
  const input = within(dialog).getByRole("combobox", { name: "Audiences" });
  fireEvent.change(input, { target: { value } });
  fireEvent.keyDown(input, { key: "Enter" });
};
const chooseSource = async (dialog, name) => {
  fireEvent.mouseDown(within(dialog).getByRole("combobox", { name: "Bundle source" }));
  fireEvent.click(await screen.findByRole("option", { name }));
};
const save = (dialog) => fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

describe("trust domain helpers", () => {
  const valid = { ...trustDomainDraft(null), name: "x", trust_domain: "example.org", audiences: ["a"], static_bundle: "{}" };

  it("accepts a valid draft and defaults to a static, enabled trust domain", () => {
    expect(trustDomainDraft(null)).toMatchObject({ bundle_source: "static", enabled: true, audiences: [] });
    expect(validateTrustDomain(valid)).toEqual({});
  });

  it("requires a name, a trust domain and an audience", () => {
    const errors = validateTrustDomain({ ...valid, name: " ", trust_domain: "", audiences: [] });
    expect(Object.keys(errors).sort()).toEqual(["audiences", "name", "trust_domain"]);
  });

  it("refuses a spiffe:// prefix and a slash in the trust domain", () => {
    expect(validateTrustDomain({ ...valid, trust_domain: "spiffe://example.org" })).toHaveProperty("trust_domain", expect.stringMatching(/spiffe:\/\//));
    expect(validateTrustDomain({ ...valid, trust_domain: "example.org/ns" })).toHaveProperty("trust_domain", expect.stringMatching(/slash/));
  });

  it("checks the static bundle parses as JSON, and the endpoint is https", () => {
    expect(validateTrustDomain({ ...valid, static_bundle: "{keys" })).toEqual({ static_bundle: "The bundle is not valid JSON" });
    const web = { ...valid, bundle_source: "https_web", static_bundle: "{keys" };
    expect(validateTrustDomain({ ...web, bundle_endpoint_url: "http://spire" })).toHaveProperty("bundle_endpoint_url");
    expect(validateTrustDomain({ ...web, bundle_endpoint_url: "https://spire" })).toEqual({});
  });

  it("sends only the chosen bundle source's fields", () => {
    const d = { ...valid, static_bundle: "{}", bundle_endpoint_url: "https://spire", ca_bundle: "PEM" };
    expect(trustDomainBody(d)).toMatchObject({ static_bundle: "{}", bundle_endpoint_url: "", ca_bundle: "" });
    expect(trustDomainBody({ ...d, bundle_source: "https_web" })).toMatchObject({ static_bundle: "", bundle_endpoint_url: "https://spire", ca_bundle: "PEM" });
  });
});

describe("TrustDomainDialog", () => {
  it("creates a static trust domain", async () => {
    const dialog = openDialog();
    expect(within(dialog).getByText("Add trust domain")).toBeInTheDocument();
    type(dialog, "Name", "Prod mesh");
    type(dialog, "Trust domain", "prod.example.org");
    addAudience(dialog, "ai-studio");
    addAudience(dialog, "gateway");
    expect(within(dialog).queryByLabelText("Bundle endpoint URL")).not.toBeInTheDocument();
    type(dialog, "Static bundle", '{"keys":[{"kty":"EC","use":"jwt-svid"}]}');
    save(dialog);

    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(apiClient.post).toHaveBeenCalledWith("/token-auth/trust-domains", {
      name: "Prod mesh",
      trust_domain: "prod.example.org",
      audiences: ["ai-studio", "gateway"],
      bundle_source: "static",
      static_bundle: '{"keys":[{"kty":"EC","use":"jwt-svid"}]}',
      bundle_endpoint_url: "",
      ca_bundle: "",
      enabled: true,
    });
  });

  it("creates an https_web trust domain, leaving out a bundle typed before switching", async () => {
    const dialog = openDialog();
    type(dialog, "Name", "Partner");
    type(dialog, "Trust domain", "partner.example.com");
    addAudience(dialog, "ai-studio");
    type(dialog, "Static bundle", "not used");
    await chooseSource(dialog, "Bundle endpoint (https_web)");
    expect(within(dialog).queryByRole("textbox", { name: "Static bundle" })).not.toBeInTheDocument();
    type(dialog, "Bundle endpoint URL", "https://spire.partner.example.com/bundle");
    type(dialog, "CA bundle (PEM)", "-----BEGIN CERTIFICATE-----");
    fireEvent.click(within(dialog).getByLabelText("Enabled"));
    save(dialog);

    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(apiClient.post).toHaveBeenCalledWith("/token-auth/trust-domains", {
      name: "Partner",
      trust_domain: "partner.example.com",
      audiences: ["ai-studio"],
      bundle_source: "https_web",
      static_bundle: "",
      bundle_endpoint_url: "https://spire.partner.example.com/bundle",
      ca_bundle: "-----BEGIN CERTIFICATE-----",
      enabled: false,
    });
  });

  it("edits a stored trust domain with PUT to its id", async () => {
    const dialog = openDialog(stored);
    expect(within(dialog).getByText("Edit trust domain: Prod mesh")).toBeInTheDocument();
    expect(within(dialog).getByText("gateway")).toBeInTheDocument();
    type(dialog, "Name", "Production mesh");
    save(dialog);

    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(apiClient.put).toHaveBeenCalledWith(
      "/token-auth/trust-domains/7",
      expect.objectContaining({ name: "Production mesh", trust_domain: "prod.example.org", audiences: ["ai-studio", "gateway"] }),
    );
    expect(apiClient.post).not.toHaveBeenCalled();
  });

  it("blocks a save with no audience", async () => {
    const dialog = openDialog();
    type(dialog, "Name", "Prod mesh");
    type(dialog, "Trust domain", "prod.example.org");
    type(dialog, "Static bundle", "{}");
    save(dialog);
    expect(await within(dialog).findByText("Add at least one audience")).toBeInTheDocument();
    expect(apiClient.post).not.toHaveBeenCalled();
  });

  it("blocks a trust domain with the spiffe:// prefix", async () => {
    const dialog = openDialog({ ...stored, trust_domain: "" });
    type(dialog, "Trust domain", "spiffe://prod.example.org");
    save(dialog);
    expect(await within(dialog).findByText(/Leave out the spiffe:\/\/ prefix/)).toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();
  });

  it("blocks a static bundle that is not JSON", async () => {
    const dialog = openDialog(stored);
    type(dialog, "Static bundle", "{keys: [");
    save(dialog);
    expect(await within(dialog).findByText("The bundle is not valid JSON")).toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();
  });

  it("blocks a bundle endpoint that is not https", async () => {
    const dialog = openDialog(stored);
    await chooseSource(dialog, "Bundle endpoint (https_web)");
    type(dialog, "Bundle endpoint URL", "http://spire.example.org/bundle");
    save(dialog);
    expect(await within(dialog).findByText(/must start with https:\/\//)).toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();
  });

  it("shows the API's 400 message and stays open", async () => {
    apiClient.post.mockImplementation(() => fail(400, 'invalid: trust domain "prod.example.org" already exists'));
    const dialog = openDialog();
    type(dialog, "Name", "Prod mesh");
    type(dialog, "Trust domain", "prod.example.org");
    addAudience(dialog, "ai-studio");
    type(dialog, "Static bundle", "{}");
    save(dialog);

    expect(await within(dialog).findByText(/already exists/)).toBeInTheDocument();
    expect(onSaved).not.toHaveBeenCalled();
    expect(within(dialog).getByRole("button", { name: "Save" })).toBeEnabled();
  });

  it("closes a clean dialog at once on Cancel", () => {
    const dialog = openDialog(stored);
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(onClose).toHaveBeenCalled();
  });
});
