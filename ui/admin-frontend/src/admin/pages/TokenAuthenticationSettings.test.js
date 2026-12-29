import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../utils/testTheme";
import apiClient from "../utils/apiClient";
import TokenAuthenticationSettings, { issuerStatus } from "./TokenAuthenticationSettings";
import { issuerBody, issuerDraft, validateIssuer } from "../components/token-auth/IssuerDialog";

jest.mock("../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), put: jest.fn(), post: jest.fn(), delete: jest.fn() },
}));

const storedIssuer = {
  id: 4,
  name: "Entra",
  slug: "entra",
  issuer_url: "https://login.example.com/t1/v2.0",
  jwks_uri: "",
  audience: "api://billing",
  tenant_claim: "tid",
  client_id_claim: "azp",
  subject_claim: "sub",
  permissions_claim: "roles",
  additional_claims: {},
  request_headers: { "X-Api-Key": "[redacted]" },
  ca_bundle: "",
  enabled: true,
  status: { used_by: ["App Billing", "LLM gpt-4o"] },
};
const brokenIssuer = { ...storedIssuer, id: 5, name: "Okta", slug: "okta", status: { used_by: [], problem: "request header \"X\" cannot be resolved or decrypted" } };
const defaultSettings = {
  jwks_cache_ttl_seconds: 3600,
  jwks_max_stale_seconds: 86400,
  token_leeway_seconds: 30,
  auto_provision_enabled: false,
  require_approval: false,
  system_user_id: null,
  provision_timeout_seconds: 10,
};
const staticDomain = {
  id: 11,
  name: "Prod mesh",
  trust_domain: "prod.example.org",
  audiences: ["ai-studio"],
  bundle_source: "static",
  static_bundle: '{"keys":[]}',
  bundle_endpoint_url: "",
  ca_bundle: "",
  enabled: true,
};
const webDomain = { ...staticDomain, id: 12, name: "Partner", trust_domain: "partner.example.com", bundle_source: "https_web", static_bundle: "", bundle_endpoint_url: "https://spire.partner.example.com/bundle", enabled: false };
const mapping = { id: 9, permission_tag: "billing.read", template_app_id: 2, description: "Billing", require_approval: null };

let state;
const ok = (data) => Promise.resolve({ data: { data }, headers: {} });
const fail = (status, detail) => Promise.reject({ response: { status, data: { errors: [{ detail }] } } });

beforeEach(() => {
  jest.clearAllMocks();
  state = { issuers: [storedIssuer, brokenIssuer], settings: { ...defaultSettings }, mappings: [mapping], trustDomains: [staticDomain, webDomain] };
  apiClient.get.mockImplementation((url) => {
    if (url === "/token-auth/issuers") return ok(state.issuers);
    if (url === "/token-auth/settings") return ok(state.settings);
    if (url === "/token-auth/template-mappings") return ok(state.mappings);
    if (url === "/token-auth/trust-domains") return ok(state.trustDomains);
    if (url === "/users") return ok([{ id: "3", attributes: { name: "Provisioner", email: "probe-sys@tyk.io" } }]);
    if (url === "/apps") return ok([{ id: "2", attributes: { name: "Billing template" } }, { id: "6", attributes: { name: "Reports template" } }]);
    if (url === "/secrets") return ok([{ id: 1, attributes: { var_name: "IDP_KEY" } }]);
    if (url === "/groups") return ok([{ id: 7, attributes: { name: "Engineering" } }, { id: 8, attributes: { name: "Everyone" } }]);
    return ok([]);
  });
  apiClient.put.mockImplementation((url, body) => ok(body));
  apiClient.post.mockImplementation((url, body) => ok({ id: 99, ...body }));
  apiClient.delete.mockImplementation(() => Promise.resolve({ status: 204 }));
});

const renderPage = () =>
  render(
    <ThemeProvider theme={testTheme}>
      <TokenAuthenticationSettings />
    </ThemeProvider>,
  );

const issuersSection = async () => screen.findByTestId("token-auth-issuers");

describe("issuer helpers", () => {
  it("round-trips an issuer and keeps a stored header as [redacted]", () => {
    const body = issuerBody(issuerDraft(storedIssuer));
    expect(body.request_headers).toEqual({ "X-Api-Key": "[redacted]" });
    expect(body.additional_claims).toEqual({});
    expect(body.slug).toBe("entra");
  });

  it("defaults the identity adapter and subject mode, and keeps stored ones", () => {
    const fresh = issuerBody(issuerDraft(null));
    expect(fresh.adapter).toBe("generic");
    expect(fresh.subject_mode).toBe("auto");
    const kept = issuerBody(issuerDraft({ ...storedIssuer, subject_mode: "never" }));
    expect(kept.subject_mode).toBe("never");
  });

  it("keeps the ID-JAG flag, off unless set (znqr.39)", () => {
    expect(issuerBody(issuerDraft(null)).accept_id_jag).toBe(false);
    expect(issuerBody(issuerDraft(storedIssuer)).accept_id_jag).toBe(false);
    expect(issuerBody(issuerDraft({ ...storedIssuer, accept_id_jag: true })).accept_id_jag).toBe(true);
  });

  it("keeps the Workload Authorization Grant settings, off unless set", () => {
    expect(issuerBody(issuerDraft(null))).toMatchObject({ accept_wag: false, wag_token_ttl_seconds: 600 });
    expect(issuerBody(issuerDraft(storedIssuer))).toMatchObject({ accept_wag: false, wag_token_ttl_seconds: 600, client_id_claim: "azp" });
    expect(issuerBody(issuerDraft({ ...storedIssuer, accept_wag: true, wag_token_ttl_seconds: 900 }))).toMatchObject({ accept_wag: true, wag_token_ttl_seconds: 900 });
  });

  it("validates the lifetime of grants' tokens while they are accepted", () => {
    const d = { ...issuerDraft(storedIssuer), accept_wag: true };
    ["60", "3600", " 900 "].forEach((v) => expect(validateIssuer({ ...d, wag_token_ttl_seconds: v })).toEqual({}));
    ["", "59", "3601", "1.5", "1e3", "ten"].forEach((v) =>
      expect(validateIssuer({ ...d, wag_token_ttl_seconds: v })).toEqual({ wag_token_ttl_seconds: "A whole number of seconds from 60 to 3600" }),
    );
    const off = { ...d, accept_wag: false, wag_token_ttl_seconds: "ten" };
    expect(validateIssuer(off)).toEqual({});
    expect(issuerBody(off).wag_token_ttl_seconds).toBe(600);
  });

  it("validates the slug, header names and unchosen secrets", () => {
    const d = { ...issuerDraft(null), name: "x", slug: "Bad Slug", issuer_url: "https://i", audience: "api://gw", request_headers: [{ name: "", value: "v" }, { name: "A", value: "$SECRET/" }] };
    expect(Object.keys(validateIssuer(d)).sort()).toEqual(["header_0", "header_1", "slug"]);
  });

  it("refuses an additional claim named twice", () => {
    const d = { ...issuerDraft(null), name: "x", slug: "x", issuer_url: "https://i", audience: "api://gw", additional_claims: [{ name: "ver", value: "1" }, { name: " ver ", value: "2" }, { name: "tid", value: "t" }] };
    expect(validateIssuer(d)).toEqual({ claim_1: "This claim is already set" });
  });

  it("needs an audience unless any audience is accepted", () => {
    const d = { ...issuerDraft(null), name: "x", slug: "x", issuer_url: "https://i" };
    expect(Object.keys(validateIssuer(d))).toEqual(["audience"]);
    expect(validateIssuer({ ...d, audience: "  " })).toHaveProperty("audience");
    expect(validateIssuer({ ...d, allow_any_audience: true })).toEqual({});
    expect(issuerDraft({ ...storedIssuer, audience: "", allow_any_audience: true }).allow_any_audience).toBe(true);
    expect(issuerBody(issuerDraft(storedIssuer)).allow_any_audience).toBe(false);
  });

  it("gives every row its own key, which the API body leaves out", () => {
    const d = issuerDraft({ ...storedIssuer, additional_claims: { ver: "1", app: "x" } });
    const keys = [...d.additional_claims, ...d.request_headers].map((r) => r.key);
    expect(new Set(keys).size).toBe(3);
    expect(issuerBody(d).additional_claims).toEqual({ ver: "1", app: "x" });
  });

  it("round-trips the user resolution settings, off by default", () => {
    const fresh = issuerBody(issuerDraft(null));
    expect(fresh).toMatchObject({ jit_provisioning: false, groups_claim: "", group_mapping: {}, default_group_id: null });
    const stored = { ...storedIssuer, jit_provisioning: true, email_claim: "upn", groups_claim: "groups", group_mapping: { "idp-eng": 7 }, default_group_id: 8 };
    expect(issuerBody(issuerDraft(stored))).toMatchObject({
      jit_provisioning: true,
      email_claim: "upn",
      groups_claim: "groups",
      group_mapping: { "idp-eng": 7 },
      default_group_id: 8,
    });
  });

  it("validates the group mapping", () => {
    const base = { ...issuerDraft(null), name: "x", slug: "x", issuer_url: "https://i", audience: "api://gw" };
    const rows = [
      { key: "a", name: "eng", value: "7" },
      { key: "b", name: " eng ", value: "8" },
      { key: "c", name: "", value: "7" },
      { key: "d", name: "ops", value: "" },
    ];
    expect(validateIssuer({ ...base, groups_claim: "groups", group_mapping: rows })).toEqual({
      group_1: "This value is already mapped",
      group_2: "A claim value is required",
      group_3: "Choose a team",
    });
    expect(validateIssuer({ ...base, default_group_id: "8" })).toHaveProperty("groups_claim");
    expect(validateIssuer({ ...base, groups_claim: "groups", default_group_id: "8" })).toEqual({});
  });

  it("reports an issuer edges cannot use", () => {
    expect(issuerStatus(brokenIssuer)).toMatchObject({ label: "Unusable", color: "error" });
    expect(issuerStatus({ ...storedIssuer, enabled: false })).toMatchObject({ label: "Disabled" });
  });
});

describe("Issuers", () => {
  it("lists issuers with status and used-by count", async () => {
    renderPage();
    const section = await issuersSection();
    const entra = within(section).getByRole("row", { name: /Entra/ });
    expect(within(entra).getByText("Enabled")).toBeInTheDocument();
    expect(within(entra).getByText("2")).toBeInTheDocument();
    const okta = within(section).getByRole("row", { name: /Okta/ });
    expect(within(okta).getByText("Unusable")).toBeInTheDocument();
    expect(within(okta).getByText(/cannot be resolved or decrypted/)).toBeInTheDocument();
  });

  it("creates an issuer with a header taken from a stored secret", async () => {
    renderPage();
    const section = await issuersSection();
    fireEvent.click(within(section).getByRole("button", { name: "Add issuer" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "My IdP" } });
    expect(within(dialog).getByLabelText("Slug")).toHaveValue("my-idp");
    fireEvent.change(within(dialog).getByLabelText("Issuer URL"), { target: { value: "https://idp.example.com" } });
    fireEvent.change(within(dialog).getByLabelText("Audience"), { target: { value: "api://gw" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Add header" }));
    fireEvent.change(within(dialog).getByLabelText("Header"), { target: { value: "X-Api-Key" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Stored secret" }));
    const input = await within(dialog).findByRole("combobox", { name: "Secret" });
    fireEvent.mouseDown(input);
    fireEvent.click(await screen.findByRole("option", { name: "IDP_KEY" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(apiClient.post).toHaveBeenCalled());
    expect(apiClient.post).toHaveBeenCalledWith(
      "/token-auth/issuers",
      expect.objectContaining({ name: "My IdP", slug: "my-idp", issuer_url: "https://idp.example.com", audience: "api://gw", allow_any_audience: false, adapter: "generic", subject_mode: "auto", request_headers: { "X-Api-Key": "$SECRET/IDP_KEY" }, enabled: true }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("explains the selected subject mode below the field", async () => {
    renderPage();
    fireEvent.click(within(await issuersSection()).getByRole("button", { name: "Add issuer" }));
    const dialog = await screen.findByRole("dialog");
    const mode = within(dialog).getByRole("combobox", { name: "Subject mode" });
    expect(mode).toHaveTextContent(/^Automatic$/);
    expect(mode).toHaveAccessibleDescription(/service token of Keycloak, Auth0 or Entra.*check the sub claim of a service client's token/);
    fireEvent.mouseDown(mode);
    fireEvent.click(await screen.findByRole("option", { name: "Never a person" }));
    expect(mode).toHaveTextContent(/^Never a person$/);
    expect(mode).toHaveAccessibleDescription(/^For tokens without an act claim\. The client acts for itself/);
    // The Entra adapter never reads the mode; the choice is kept.
    fireEvent.mouseDown(within(dialog).getByRole("combobox", { name: "Identity adapter" }));
    fireEvent.click(await screen.findByRole("option", { name: "Microsoft Entra ID (with Agent ID)" }));
    expect(mode).toHaveAttribute("aria-disabled", "true");
    expect(mode).toHaveTextContent(/^Never a person$/);
    expect(mode).toHaveAccessibleDescription(/^Not used with the Entra adapter/);
  });

  it("creates an issuer that provisions users and maps their groups to teams", async () => {
    renderPage();
    fireEvent.click(within(await issuersSection()).getByRole("button", { name: "Add issuer" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Okta" } });
    fireEvent.change(within(dialog).getByLabelText("Issuer URL"), { target: { value: "https://acme.okta.com" } });
    fireEvent.change(within(dialog).getByLabelText("Audience"), { target: { value: "api://gw" } });
    const users = within(dialog).getByTestId("issuer-user-resolution");
    fireEvent.click(within(users).getByLabelText("Create a user on first request (just-in-time provisioning)"));
    fireEvent.change(within(users).getByLabelText("Groups claim"), { target: { value: "groups" } });
    fireEvent.click(within(users).getByRole("button", { name: "Add mapping" }));
    fireEvent.change(within(users).getByLabelText("Claim value"), { target: { value: "idp-eng" } });
    fireEvent.mouseDown(within(users).getByRole("combobox", { name: "Team" }));
    fireEvent.click(await screen.findByRole("option", { name: "Engineering" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(apiClient.post).toHaveBeenCalled());
    expect(apiClient.post).toHaveBeenCalledWith(
      "/token-auth/issuers",
      expect.objectContaining({ slug: "okta", jit_provisioning: true, groups_claim: "groups", group_mapping: { "idp-eng": 7 }, default_group_id: null }),
    );
  });

  it("does not send an issuer with an additional claim named twice", async () => {
    renderPage();
    const section = await issuersSection();
    fireEvent.click(within(section).getByRole("button", { name: "Add issuer" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "My IdP" } });
    fireEvent.change(within(dialog).getByLabelText("Issuer URL"), { target: { value: "https://idp.example.com" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Add claim" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Add claim" }));
    const [first, second] = within(dialog).getAllByLabelText("Claim");
    fireEvent.change(first, { target: { value: "ver" } });
    fireEvent.change(second, { target: { value: "ver" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    expect(await within(dialog).findByText("This claim is already set")).toBeInTheDocument();
    expect(apiClient.post).not.toHaveBeenCalled();
  });

  it("edits an issuer: a stored header shows as set and is kept on save", async () => {
    renderPage();
    const section = await issuersSection();
    const row = within(section).getByRole("row", { name: /Entra/ });
    fireEvent.click(within(row).getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("A value is set (hidden).")).toBeInTheDocument();
    expect(screen.queryByDisplayValue("[redacted]")).not.toBeInTheDocument();
    fireEvent.change(within(dialog).getByLabelText("Audience"), { target: { value: "api://reports" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(apiClient.put).toHaveBeenCalled());
    expect(apiClient.put).toHaveBeenCalledWith(
      "/token-auth/issuers/4",
      expect.objectContaining({ audience: "api://reports", request_headers: { "X-Api-Key": "[redacted]" } }),
    );
  });

  describe("Workload Authorization Grants", () => {
    const WAG_SWITCH = "Accept Workload Authorization Grants (preview)";
    const openEdit = async (issuer) => {
      state.issuers = [issuer];
      renderPage();
      fireEvent.click(within(await issuersSection()).getByRole("button", { name: /Edit/ }));
      return screen.findByRole("dialog");
    };

    it("switching them on shows the lifetime and the notes, and sets the client ID claim to sub", async () => {
      const dialog = await openEdit(storedIssuer);
      expect(within(dialog).queryByLabelText("Token lifetime (seconds)")).not.toBeInTheDocument();
      fireEvent.click(within(dialog).getByLabelText(WAG_SWITCH));
      expect(within(dialog).getByLabelText("Token lifetime (seconds)")).toHaveValue("600");
      expect(within(dialog).getByLabelText("Client ID claim")).toHaveValue("sub");
      expect(within(dialog).getByLabelText("Client ID claim")).toBeDisabled();
      expect(within(dialog).getByText(/Agents already approved for this issuer can use grants at once/)).toBeInTheDocument();
      expect(within(dialog).getByText(/set the tenant claim to iss/)).toHaveTextContent("add the tenant claim (tid) with your tenant's value");

      fireEvent.change(within(dialog).getByLabelText("Token lifetime (seconds)"), { target: { value: "900" } });
      fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
      await waitFor(() =>
        expect(apiClient.put).toHaveBeenCalledWith(
          "/token-auth/issuers/4",
          expect.objectContaining({ accept_wag: true, wag_token_ttl_seconds: 900, client_id_claim: "sub" }),
        ),
      );
    });

    it("switching them off again brings the client ID claim back", async () => {
      const dialog = await openEdit(storedIssuer);
      fireEvent.click(within(dialog).getByLabelText(WAG_SWITCH));
      fireEvent.click(within(dialog).getByLabelText(WAG_SWITCH));
      expect(within(dialog).getByLabelText("Client ID claim")).toHaveValue("azp");
      expect(within(dialog).getByLabelText("Client ID claim")).toBeEnabled();
      expect(within(dialog).queryByLabelText("Token lifetime (seconds)")).not.toBeInTheDocument();
    });

    it("editing only the name keeps them", async () => {
      const dialog = await openEdit({ ...storedIssuer, client_id_claim: "sub", tenant_claim: "iss", accept_wag: true, wag_token_ttl_seconds: 1200 });
      fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Entra ID" } });
      fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
      await waitFor(() =>
        expect(apiClient.put).toHaveBeenCalledWith(
          "/token-auth/issuers/4",
          expect.objectContaining({ name: "Entra ID", accept_wag: true, wag_token_ttl_seconds: 1200, client_id_claim: "sub", tenant_claim: "iss" }),
        ),
      );
    });

    it("shows the server's refusal to change the claims while clients are bound", async () => {
      const refusal = "the issuer URL, tenant claim and client id claim of an issuer that accepts Workload Authorization Grants cannot change while clients are bound to it (2): remove their App bindings first";
      apiClient.put.mockImplementation(() => fail(400, refusal));
      const scroll = jest.fn();
      window.HTMLElement.prototype.scrollIntoView = scroll;
      try {
        const dialog = await openEdit(storedIssuer);
        fireEvent.click(within(dialog).getByLabelText(WAG_SWITCH));
        fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
        expect(await within(dialog).findByText(refusal)).toBeInTheDocument();
        expect(scroll).toHaveBeenCalled();
      } finally {
        delete window.HTMLElement.prototype.scrollIntoView;
      }
    });
  });

  it("shows the API's error inline in the dialog", async () => {
    apiClient.post.mockImplementation(() => fail(400, "invalid: slug \"entra\" is already used by another issuer"));
    renderPage();
    fireEvent.click(within(await issuersSection()).getByRole("button", { name: "Add issuer" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Entra" } });
    fireEvent.change(within(dialog).getByLabelText("Issuer URL"), { target: { value: "https://idp.example.com" } });
    fireEvent.change(within(dialog).getByLabelText("Audience"), { target: { value: "api://gw" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByText(/already used by another issuer/)).toBeInTheDocument();
  });

  it("asks for an audience, or the switch that accepts any audience, before saving", async () => {
    renderPage();
    fireEvent.click(within(await issuersSection()).getByRole("button", { name: "Add issuer" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Any" } });
    fireEvent.change(within(dialog).getByLabelText("Issuer URL"), { target: { value: "https://idp.example.com" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByText(/An audience is required/)).toBeInTheDocument();
    expect(apiClient.post).not.toHaveBeenCalled();

    fireEvent.click(within(dialog).getByLabelText("Accept tokens for any audience"));
    expect(within(dialog).getByText(/issued for any other service is accepted too/)).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(apiClient.post).toHaveBeenCalled());
    expect(apiClient.post).toHaveBeenCalledWith("/token-auth/issuers", expect.objectContaining({ audience: "", allow_any_audience: true }));
  });

  it("names the optional claims that Entra agents need, with the Entra adapter only", async () => {
    renderPage();
    const section = await issuersSection();
    fireEvent.click(within(section).getByRole("button", { name: "Add issuer" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByText(/Required for Entra agents/)).not.toBeInTheDocument();
    fireEvent.mouseDown(within(dialog).getByLabelText("Identity adapter"));
    fireEvent.click(await screen.findByRole("option", { name: /Microsoft Entra ID/ }));
    const note = await within(dialog).findByText(/Required for Entra agents/);
    for (const claim of ["idtyp", "xms_act_fct", "xms_sub_fct", "xms_par_app_azp"]) expect(note).toHaveTextContent(claim);
    expect(note).toHaveTextContent("When an agent has an Entra agent ID binding, the gateway refuses its tokens for a user when they lack the claims that identify the agent.");
  });

  it("asks before Escape or Cancel drops a dialog's edits; closes a clean one at once", async () => {
    renderPage();
    const addIssuer = async () => {
      fireEvent.click(within(await issuersSection()).getByRole("button", { name: "Add issuer" }));
      return screen.findByRole("dialog");
    };
    let dialog = await addIssuer();
    fireEvent.keyDown(dialog, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

    dialog = await addIssuer();
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Entra" } });
    fireEvent.keyDown(dialog, { key: "Escape" });
    fireEvent.click(await screen.findByRole("button", { name: "Stay" }));
    await waitFor(() => expect(screen.queryByText("Discard unsaved changes?")).not.toBeInTheDocument());
    expect(within(dialog).getByLabelText("Name")).toHaveValue("Entra");

    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    fireEvent.click(await screen.findByRole("button", { name: "Leave without saving" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(apiClient.post).not.toHaveBeenCalled();
  });

  it("deletes an issuer, and shows who still uses it when refused", async () => {
    apiClient.delete.mockImplementationOnce(() => fail(409, "the issuer is still used by App Billing, LLM gpt-4o"));
    renderPage();
    const section = await issuersSection();
    fireEvent.click(within(within(section).getByRole("row", { name: /Entra/ })).getByRole("button", { name: "Delete" }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete", hidden: false }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/token-auth/issuers/4"));
    expect(await within(section).findByText(/still used by App Billing, LLM gpt-4o/)).toBeInTheDocument();

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    state.issuers = [brokenIssuer];
    fireEvent.click(within(within(section).getByRole("row", { name: /Entra/ })).getByRole("button", { name: "Delete" }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete", hidden: false }));
    await waitFor(() => expect(within(section).queryByText("Entra")).not.toBeInTheDocument());
  });

  it("tests the connection: key count or the error", async () => {
    apiClient.post.mockImplementationOnce(() => ok({ key_count: 2 }));
    renderPage();
    const section = await issuersSection();
    const row = () => within(section).getByRole("row", { name: /Entra/ });
    fireEvent.click(within(row()).getByRole("button", { name: "Test connection" }));
    expect(await within(section).findByText("Entra: connected, 2 signing keys.")).toBeInTheDocument();
    expect(apiClient.post).toHaveBeenCalledWith("/token-auth/issuers/4/test");

    apiClient.post.mockImplementationOnce(() => ok({ key_count: 0, error: "JWKS fetch from https://login.example.com failed: 503" }));
    fireEvent.click(within(row()).getByRole("button", { name: "Test connection" }));
    expect(await within(section).findByText(/Entra: JWKS fetch from https:\/\/login.example.com failed: 503/)).toBeInTheDocument();
  });
});

describe("Settings", () => {
  it("saves the validation defaults", async () => {
    renderPage();
    const section = await screen.findByTestId("token-auth-validation");
    fireEvent.change(within(section).getByLabelText("Clock leeway (seconds)"), { target: { value: "0" } });
    fireEvent.click(within(section).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(apiClient.put).toHaveBeenCalled());
    expect(apiClient.put).toHaveBeenCalledWith("/token-auth/settings", expect.objectContaining({ token_leeway_seconds: 0, jwks_cache_ttl_seconds: 3600 }));
  });

  it("asks for a number instead of sending an emptied field", async () => {
    renderPage();
    const section = await screen.findByTestId("token-auth-validation");
    fireEvent.change(within(section).getByLabelText("Clock leeway (seconds)"), { target: { value: "" } });
    expect(within(section).getByText("Enter a number.")).toBeInTheDocument();
    fireEvent.click(within(section).getByRole("button", { name: "Save" }));
    expect(await within(section).findByText("Enter a number in every field.")).toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();
  });

  it("shows the API error inline when auto-provisioning lacks a system user or mapping", async () => {
    apiClient.put.mockImplementation(() => fail(400, "invalid: auto-provisioning needs at least one template mapping"));
    renderPage();
    const section = await screen.findByTestId("token-auth-provisioning");
    fireEvent.click(within(section).getByLabelText("Provision Apps for unknown clients"));
    const user = within(section).getByRole("combobox", { name: "System user" });
    fireEvent.mouseDown(user);
    fireEvent.click(await screen.findByRole("option", { name: "Provisioner (probe-sys@tyk.io)" }));
    fireEvent.click(within(section).getByRole("button", { name: "Save" }));

    expect(await within(section).findByText(/needs at least one template mapping/)).toBeInTheDocument();
    expect(apiClient.put).toHaveBeenCalledWith(
      "/token-auth/settings",
      expect.objectContaining({ auto_provision_enabled: true, system_user_id: 3, jwks_cache_ttl_seconds: 3600 }),
    );
  });
});

describe("Auto-provisioning options", () => {
  it("shows only the switch while auto-provisioning is off, with a note on kept mappings", async () => {
    renderPage();
    const section = await screen.findByTestId("token-auth-provisioning");
    expect(within(section).getByLabelText("Provision Apps for unknown clients")).not.toBeChecked();
    expect(within(section).queryByLabelText(/Require approval/)).not.toBeInTheDocument();
    expect(within(section).queryByRole("combobox", { name: "System user" })).not.toBeInTheDocument();
    expect(within(section).queryByLabelText("Provisioning timeout (seconds)")).not.toBeInTheDocument();
    expect(screen.queryByTestId("token-auth-mappings")).not.toBeInTheDocument();
    expect(within(section).getByTestId("token-auth-mappings-kept")).toHaveTextContent("1 template mapping is kept");
  });

  it("reveals the options and the template mappings when the switch is turned on, before saving", async () => {
    renderPage();
    const section = await screen.findByTestId("token-auth-provisioning");
    fireEvent.click(within(section).getByLabelText("Provision Apps for unknown clients"));
    expect(within(section).getByLabelText(/Require approval/)).toBeInTheDocument();
    expect(within(section).getByRole("combobox", { name: "System user" })).toBeInTheDocument();
    expect(within(section).getByLabelText("Provisioning timeout (seconds)")).toBeInTheDocument();
    const mappings = within(section).getByTestId("token-auth-mappings");
    expect(within(mappings).getByRole("row", { name: /billing\.read/ })).toBeInTheDocument();
    expect(within(section).queryByTestId("token-auth-mappings-kept")).not.toBeInTheDocument();
    expect(apiClient.put).not.toHaveBeenCalled();
  });

  it("shows no kept-mappings note when there are no mappings", async () => {
    state.mappings = [];
    renderPage();
    const section = await screen.findByTestId("token-auth-provisioning");
    expect(within(section).queryByTestId("token-auth-mappings-kept")).not.toBeInTheDocument();
  });
});

describe("Template mappings", () => {
  beforeEach(() => {
    state.settings = { ...defaultSettings, auto_provision_enabled: true, system_user_id: 3 };
  });

  it("explains what a mapping does, on the page and in the dialog", async () => {
    renderPage();
    const section = await screen.findByTestId("token-auth-mappings");
    expect(within(section).getByText(/Decide which App a client gets/)).toBeInTheDocument();
    expect(within(section).getByText(/A client that matches no mapping gets no App and is refused/)).toBeInTheDocument();

    fireEvent.click(within(section).getByRole("button", { name: "Add mapping" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/gets a new App copied from the template App/)).toBeInTheDocument();
    expect(within(dialog).getByText(/If any matching mapping requires approval, the App waits/)).toBeInTheDocument();
  });

  it("adds, edits and removes mappings with the approval override", async () => {
    renderPage();
    const section = await screen.findByTestId("token-auth-mappings");
    const row = within(section).getByRole("row", { name: /billing\.read/ });
    expect(within(row).getByText("Billing template")).toBeInTheDocument();
    expect(within(row).getByText("Default")).toBeInTheDocument();

    // Add
    fireEvent.click(within(section).getByRole("button", { name: "Add mapping" }));
    let dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Permission"), { target: { value: "reports.read" } });
    fireEvent.mouseDown(within(dialog).getByRole("combobox", { name: "Template App" }));
    fireEvent.click(await screen.findByRole("option", { name: "Reports template" }));
    fireEvent.mouseDown(within(dialog).getByRole("combobox", { name: "Approval" }));
    fireEvent.click(await screen.findByRole("option", { name: "Required" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.post).toHaveBeenCalledWith("/token-auth/template-mappings", {
        permission_tag: "reports.read", template_app_id: 6, description: "", require_approval: true, project_id: null,
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

    // Edit
    fireEvent.click(within(within(section).getByRole("row", { name: /billing\.read/ })).getByRole("button", { name: "Edit" }));
    dialog = await screen.findByRole("dialog");
    fireEvent.mouseDown(within(dialog).getByRole("combobox", { name: "Approval" }));
    fireEvent.click(await screen.findByRole("option", { name: "Not required" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/token-auth/template-mappings/9", {
        permission_tag: "billing.read", template_app_id: 2, description: "Billing", require_approval: false, project_id: null,
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

    // Remove
    fireEvent.click(within(within(section).getByRole("row", { name: /billing\.read/ })).getByRole("button", { name: "Remove" }));
    fireEvent.click(await screen.findByRole("button", { name: "Remove", hidden: false }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/token-auth/template-mappings/9"));
  });

  it("offers no project choice without projects (Community Edition)", async () => {
    renderPage();
    const section = await screen.findByTestId("token-auth-mappings");
    fireEvent.click(within(section).getByRole("button", { name: "Add mapping" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByRole("combobox", { name: "Project" })).not.toBeInTheDocument();
  });

  it("adds a mapping's agents to a project, explains the two-project rule, and clears it again", async () => {
    state.mappings = [{ ...mapping, project_id: 12 }];
    const base = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, opts) => {
      if (url === "/projects") return ok([{ id: "12", attributes: { name: "Payments" } }, { id: "13", attributes: { name: "Risk" } }]);
      return base(url, opts);
    });
    renderPage();
    const section = await screen.findByTestId("token-auth-mappings");

    // Add, with a project.
    fireEvent.click(within(section).getByRole("button", { name: "Add mapping" }));
    let dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/two different projects, it is refused/)).toBeInTheDocument();
    expect(within(dialog).getByText(/joins this project as an agent member and waits for an approver/)).toBeInTheDocument();
    fireEvent.change(within(dialog).getByLabelText("Permission"), { target: { value: "risk.read" } });
    fireEvent.mouseDown(within(dialog).getByRole("combobox", { name: "Template App" }));
    fireEvent.click(await screen.findByRole("option", { name: "Reports template" }));
    fireEvent.mouseDown(within(dialog).getByRole("combobox", { name: "Project" }));
    fireEvent.click(await screen.findByRole("option", { name: "Risk" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.post).toHaveBeenCalledWith("/token-auth/template-mappings", {
        permission_tag: "risk.read", template_app_id: 6, description: "", require_approval: null, project_id: 13,
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

    // Edit: the stored project shows, and choosing no project clears it.
    fireEvent.click(within(within(section).getByRole("row", { name: /billing\.read/ })).getByRole("button", { name: "Edit" }));
    dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByRole("combobox", { name: "Project" })).toHaveTextContent("Payments");
    fireEvent.mouseDown(within(dialog).getByRole("combobox", { name: "Project" }));
    fireEvent.click(await screen.findByRole("option", { name: "No project" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith("/token-auth/template-mappings/9", {
        permission_tag: "billing.read", template_app_id: 2, description: "Billing", require_approval: null, project_id: null,
      }),
    );
  });

  it("asks for the permission and the template App instead of sending an empty mapping", async () => {
    renderPage();
    const section = await screen.findByTestId("token-auth-mappings");
    fireEvent.click(within(section).getByRole("button", { name: "Add mapping" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Permission"), { target: { value: "   " } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    expect(await within(dialog).findByText("A permission is required")).toBeInTheDocument();
    expect(within(dialog).getByText("Choose the template App")).toBeInTheDocument();
    expect(apiClient.post).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog")).toBeInTheDocument();
  });

  it("keeps the dialog open with the API's error when a mapping is refused", async () => {
    apiClient.post.mockImplementation(() => fail(409, "a mapping for permission billing.read already exists"));
    renderPage();
    const section = await screen.findByTestId("token-auth-mappings");
    fireEvent.click(within(section).getByRole("button", { name: "Add mapping" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Permission"), { target: { value: "billing.read" } });
    fireEvent.mouseDown(within(dialog).getByRole("combobox", { name: "Template App" }));
    fireEvent.click(await screen.findByRole("option", { name: "Reports template" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    expect(await within(dialog).findByText(/already exists/)).toBeInTheDocument();
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Save" })).toBeEnabled();
    expect(within(dialog).getByLabelText("Permission")).toHaveValue("billing.read");
  });
});

describe("SPIFFE trust domains", () => {
  const trustDomainsSection = () => screen.findByTestId("token-auth-trust-domains");

  it("says trust domains are not in this build, and keeps the rest of the page", async () => {
    const get = apiClient.get.getMockImplementation();
    apiClient.get.mockImplementation((url, ...rest) =>
      url === "/token-auth/trust-domains"
        ? Promise.reject({
            response: { status: 503, data: { errors: [{ title: "Service Unavailable", detail: "SPIFFE trust domains are not available in this build" }] } },
          })
        : get(url, ...rest),
    );
    renderPage();
    const section = await trustDomainsSection();
    expect(within(section).getByText("SPIFFE trust domains are not available in this build")).toBeInTheDocument();
    expect(within(section).queryByText(/SPIFFE SVID/)).not.toBeInTheDocument();
    expect(within(section).queryByRole("button", { name: "Add trust domain" })).not.toBeInTheDocument();
    expect(screen.getByTestId("token-auth-validation")).toBeInTheDocument();
  });

  it("lists trust domains with their bundle source and state", async () => {
    renderPage();
    const section = await trustDomainsSection();
    expect(within(section).getByText(/Workloads present a SPIFFE SVID from one of these trust domains/)).toBeInTheDocument();
    const prod = within(section).getByRole("row", { name: /Prod mesh/ });
    expect(within(prod).getByText("prod.example.org")).toBeInTheDocument();
    expect(within(prod).getByText("Static bundle")).toBeInTheDocument();
    expect(within(prod).getByText("Enabled")).toBeInTheDocument();
    const partner = within(section).getByRole("row", { name: /Partner/ });
    expect(within(partner).getByText("Bundle endpoint (https_web)")).toBeInTheDocument();
    expect(within(partner).getByText("Disabled")).toBeInTheDocument();
  });

  it("shows the empty state", async () => {
    state.trustDomains = [];
    renderPage();
    const section = await trustDomainsSection();
    expect(within(section).getByText("No trust domains yet.")).toBeInTheDocument();
    expect(within(section).queryByRole("table")).not.toBeInTheDocument();
  });

  it("adds a trust domain and reloads the list", async () => {
    renderPage();
    const section = await trustDomainsSection();
    fireEvent.click(within(section).getByRole("button", { name: "Add trust domain" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "Dev mesh" } });
    fireEvent.change(within(dialog).getByLabelText("Trust domain"), { target: { value: "dev.example.org" } });
    const audiences = within(dialog).getByRole("combobox", { name: "Audiences" });
    fireEvent.change(audiences, { target: { value: "ai-studio" } });
    fireEvent.keyDown(audiences, { key: "Enter" });
    fireEvent.change(within(dialog).getByRole("textbox", { name: "Static bundle" }), { target: { value: '{"keys":[]}' } });
    state.trustDomains = [...state.trustDomains, { ...staticDomain, id: 13, name: "Dev mesh", trust_domain: "dev.example.org" }];
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() =>
      expect(apiClient.post).toHaveBeenCalledWith("/token-auth/trust-domains", {
        name: "Dev mesh",
        trust_domain: "dev.example.org",
        audiences: ["ai-studio"],
        bundle_source: "static",
        static_bundle: '{"keys":[]}',
        bundle_endpoint_url: "",
        ca_bundle: "",
        enabled: true,
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(await within(section).findByRole("row", { name: /Dev mesh/ })).toBeInTheDocument();
  });

  it("edits a trust domain with PUT to its id", async () => {
    renderPage();
    const section = await trustDomainsSection();
    fireEvent.click(within(within(section).getByRole("row", { name: /Partner/ })).getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Bundle endpoint URL")).toHaveValue("https://spire.partner.example.com/bundle");
    fireEvent.click(within(dialog).getByLabelText("Enabled"));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() =>
      expect(apiClient.put).toHaveBeenCalledWith(
        "/token-auth/trust-domains/12",
        expect.objectContaining({ name: "Partner", bundle_source: "https_web", bundle_endpoint_url: "https://spire.partner.example.com/bundle", enabled: true }),
      ),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("deletes a trust domain after confirmation and reloads the list", async () => {
    renderPage();
    const section = await trustDomainsSection();
    fireEvent.click(within(within(section).getByRole("row", { name: /Prod mesh/ })).getByRole("button", { name: "Delete" }));
    expect(await screen.findByText(/Delete the trust domain "Prod mesh"\?/)).toBeInTheDocument();
    expect(apiClient.delete).not.toHaveBeenCalled();
    state.trustDomains = [webDomain];
    fireEvent.click(await screen.findByRole("button", { name: "Delete", hidden: false }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/token-auth/trust-domains/11"));
    await waitFor(() => expect(within(section).queryByText("Prod mesh")).not.toBeInTheDocument());
  });

  it("keeps a trust domain when the delete is cancelled", async () => {
    renderPage();
    const section = await trustDomainsSection();
    fireEvent.click(within(within(section).getByRole("row", { name: /Prod mesh/ })).getByRole("button", { name: "Delete" }));
    fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByText(/Delete the trust domain/)).not.toBeInTheDocument());
    expect(apiClient.delete).not.toHaveBeenCalled();
  });

  it("shows a refused delete in the section", async () => {
    apiClient.delete.mockImplementationOnce(() => fail(400, "invalid: the trust domain cannot be deleted"));
    renderPage();
    const section = await trustDomainsSection();
    fireEvent.click(within(within(section).getByRole("row", { name: /Prod mesh/ })).getByRole("button", { name: "Delete" }));
    fireEvent.click(await screen.findByRole("button", { name: "Delete", hidden: false }));
    expect(await within(section).findByText(/the trust domain cannot be deleted/)).toBeInTheDocument();
  });
});
