import React from "react";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { tryToDismissDialog } from "../../test-utils/oneTimeSecret";
import AppMCPAccess from "./AppMCPAccess";

jest.mock("../../admin/utils/pubClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn() },
}));

const pubClient = require("../../admin/utils/pubClient").default;

const weather = {
  id: 7,
  connection_id: 1,
  connection_name: "Prod",
  name: "Weather",
  slug: "weather",
  auth_mode: "auth_token",
  endpoint_url: "https://gw.example.com/weather/mcp",
  header_name: "Authorization",
  brokerable: true,
  grant_kind: "key",
  grant_open: true,
  governance: { mode: "studio" },
};

const oauthServer = {
  id: 8,
  connection_id: 1,
  connection_name: "Prod",
  name: "Tickets",
  slug: "tickets",
  auth_mode: "oauth21",
  endpoint_url: "https://gw.example.com/tickets/mcp",
  prm: { authorization_servers: ["https://auth.example.com"], scopes_supported: ["tickets:read"] },
  brokerable: false,
  grant_kind: "oauth",
  grant_open: true,
  governance: { mode: "idp", issuers: ["https://auth.example.com"] },
};

const summary = (overrides = {}) => ({
  data: {
    servers: [weather, oauthServer],
    credentials: [],
    connections: [{ connection_id: 1, connection_name: "Prod", can_mint: true }],
    ...overrides,
  },
});

describe("AppMCPAccess", () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it("mints a key and reveals it exactly once", async () => {
    pubClient.get.mockResolvedValue(summary());
    pubClient.post.mockResolvedValue({
      data: {
        key: "org1plaintextkey1",
        credential: { id: "cred-1", status: "active", connection_id: 1, expires_at: null },
        servers: [weather],
        skipped: [{ id: 8, name: "Tickets", reason: "not brokerable" }],
      },
    });
    render(<AppMCPAccess appId="1" credentialActive />);

    await screen.findByTestId("mcp-connection-1");
    // OAuth server shows its authorization server rather than a key control.
    expect(screen.getByTestId("mcp-access-server-8")).toHaveTextContent("https://auth.example.com");
    expect(screen.getByTestId("mcp-access-server-8")).toHaveTextContent("tickets:read");

    // After the mint the summary reports the live credential.
    pubClient.get.mockResolvedValue(
      summary({
        credentials: [{ id: "cred-1", status: "active", connection_id: 1, key_hint: "key1", minted_at: "2026-09-16T10:00:00Z" }],
        connections: [{ connection_id: 1, connection_name: "Prod", can_mint: false, credential_id: "cred-1" }],
      })
    );
    fireEvent.click(screen.getByTestId("mint-1"));

    const dialog = await screen.findByTestId("reveal-key-dialog");
    expect(pubClient.post).toHaveBeenCalledWith("/common/apps/1/mcp/credentials", { connection_id: 1 });
    expect(screen.getByTestId("revealed-key")).toHaveTextContent("org1plaintextkey1");
    expect(dialog).toHaveTextContent("mcp-remote");
    expect(screen.getByTestId("reveal-skipped")).toHaveTextContent("Tickets (not brokerable)");

    // Only its button closes it: the key cannot be shown again.
    tryToDismissDialog();
    await new Promise((r) => setTimeout(r, 300)); // longer than the closing transition
    expect(screen.getByTestId("revealed-key")).toHaveTextContent("org1plaintextkey1");
    fireEvent.click(screen.getByTestId("reveal-close"));
    await waitFor(() => expect(screen.queryByTestId("reveal-key-dialog")).not.toBeInTheDocument());
    // The key never reappears on the page.
    expect(screen.queryByText(/org1plaintextkey1/)).not.toBeInTheDocument();
    expect(await screen.findByTestId("credential-status-active")).toBeInTheDocument();
    expect(screen.getByTestId("rotate-1")).toBeInTheDocument();
    expect(screen.queryByTestId("mint-1")).not.toBeInTheDocument();
  });

  // znqr.46: each server says who governs access to it.
  it("shows who governs access to each server", async () => {
    pubClient.get.mockResolvedValue(summary());
    render(<AppMCPAccess appId="1" credentialActive />);
    const weatherRow = await screen.findByTestId("mcp-access-server-7");
    expect(within(weatherRow).getByTestId("governance-studio")).toHaveTextContent("Access managed by AI Studio");
    expect(within(screen.getByTestId("mcp-access-server-8")).getByTestId("governance-idp")).toHaveTextContent("Access managed by your identity provider");
  });

  it("explains why a key cannot be minted yet", async () => {
    pubClient.get.mockResolvedValue(
      summary({ connections: [{ connection_id: 1, connection_name: "Prod", can_mint: false, reason: "the App has not been approved yet" }] })
    );
    render(<AppMCPAccess appId="1" credentialActive={false} />);
    expect(await screen.findByTestId("mint-reason-1")).toHaveTextContent("not been approved");
    expect(screen.queryByTestId("mint-1")).not.toBeInTheDocument();
  });

  it("shows the error of a key next to its status", async () => {
    pubClient.get.mockResolvedValue(
      summary({ credentials: [{ id: "cred-1", status: "suspended", connection_id: 1, key_hint: "key1", last_error: "Tyk refused the change" }] })
    );
    render(<AppMCPAccess appId="1" credentialActive />);
    expect(await screen.findByTestId("credential-status-suspended")).toBeInTheDocument();
    expect(screen.getByTestId("key-error-1")).toHaveTextContent("Tyk refused the change");
  });

  it("revokes after confirmation and surfaces API errors", async () => {
    pubClient.get.mockResolvedValue(
      summary({
        credentials: [{ id: "cred-1", status: "active", connection_id: 1, key_hint: "key1", drift: "pending_widen" }],
        connections: [{ connection_id: 1, connection_name: "Prod", can_mint: false, credential_id: "cred-1" }],
      })
    );
    const refused = "the key still works: Tyk refused; set enable_update_key_by_hash";
    pubClient.post.mockRejectedValue({
      message: "Request failed with status code 502",
      response: { status: 502, data: { errors: [{ title: "Bad Gateway", detail: refused }] } },
    });
    render(<AppMCPAccess appId="1" credentialActive />);

    await screen.findByTestId("revoke-1");
    expect(screen.queryByTestId("key-error-1")).not.toBeInTheDocument();
    pubClient.get.mockResolvedValue(
      summary({ credentials: [{ id: "cred-1", status: "active", connection_id: 1, key_hint: "key1", last_error: refused }] })
    );
    expect(screen.getByText("Change pending")).toBeInTheDocument();
    fireEvent.click(screen.getByTestId("revoke-1"));
    fireEvent.click(await screen.findByTestId("confirm-action"));
    await waitFor(() => expect(pubClient.post).toHaveBeenCalledWith("/common/apps/1/mcp/credentials/cred-1/revoke", {}));
    expect(await screen.findByTestId("mcp-access-error")).toHaveTextContent(refused);
    // Also next to the key, without a reload of the page.
    expect(await screen.findByTestId("key-error-1")).toHaveTextContent(refused);
  });

  it("shows the error of the previous key next to the new one", async () => {
    pubClient.get.mockResolvedValue(
      summary({
        credentials: [
          { id: "cred-1", status: "rotating_out", connection_id: 1, key_hint: "old1", last_error: "The key may still work. Tyk refused the request." },
          { id: "cred-3", status: "rotating_out", connection_id: 1, tyk_key_hash: "c1a89448d2", last_error: "Tyk refused the request." },
          { id: "cred-0", status: "rotating_out", connection_id: 1, key_hint: "old0" },
          { id: "cred-9", status: "rotating_out", connection_id: 2, key_hint: "old9", last_error: "another connection" },
          { id: "cred-2", status: "active", connection_id: 1, key_hint: "key2" },
        ],
      })
    );
    render(<AppMCPAccess appId="7" credentialActive />);
    expect(await screen.findByTestId("replaced-key-error-cred-1")).toHaveTextContent("Previous key …old1: The key may still work. Tyk refused the request.");
    expect(screen.getByTestId("replaced-key-error-cred-3")).toHaveTextContent("Previous key c1a89448: Tyk refused the request.");
    expect(screen.queryByTestId("replaced-key-error-cred-0")).toBeNull();
    expect(screen.queryByTestId("replaced-key-error-cred-9")).toBeNull();
    expect(screen.getByTestId("credential-status-active")).toBeInTheDocument();
    fireEvent.click(screen.getByTestId("rotate-1"));
    expect(await screen.findByText(/the current one is revoked\. If Tyk refuses that, this page shows it/)).toBeInTheDocument();
  });

  it("keeps the refusal on the page when the reload fails too", async () => {
    pubClient.get.mockResolvedValueOnce(summary()).mockRejectedValue({ message: "Network Error" });
    pubClient.post.mockRejectedValue({ response: { status: 409, data: { errors: [{ detail: "the connection is not active" }] } } });
    render(<AppMCPAccess appId="1" credentialActive />);
    fireEvent.click(await screen.findByTestId("mint-1"));
    expect(await screen.findByTestId("mcp-access-error")).toHaveTextContent("the connection is not active");
    await waitFor(() => expect(pubClient.get).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.getByTestId("mint-1")).toBeEnabled());
    expect(screen.getByTestId("mcp-access-error")).toHaveTextContent("the connection is not active");
  });

  it("says as long as a revoked key may still be on at Tyk", async () => {
    pubClient.get.mockResolvedValue(
      summary({
        credentials: [
          { id: "cred-1", status: "revoked", connection_id: 1, key_hint: "key1", tyk_confirmed: false, last_error: "403" },
          { id: "cred-2", status: "revoked", connection_id: 1, key_hint: "key2", tyk_confirmed: true },
        ],
        connections: [{ connection_id: 1, connection_name: "Prod", can_mint: true }],
      })
    );
    render(<AppMCPAccess appId="1" credentialActive />);
    expect(await screen.findByTestId("key-may-be-on-cred-1")).toHaveTextContent("Your revoked key …key1 is not yet switched off at Tyk");
    expect(screen.queryByTestId("key-may-be-on-cred-2")).not.toBeInTheDocument();
  });
});
