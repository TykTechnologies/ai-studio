// Shared helpers for the endpoint Token authentication tests (TAS-51):
// the API stubs and the section's controls. Test files mock apiClient
// themselves; this module uses that mock.
import { fireEvent, screen, within } from "@testing-library/react";
import apiClient from "../admin/utils/apiClient";

export const TOKEN_ISSUERS = [
  { id: 1, name: "Entra", slug: "entra", enabled: true },
  { id: 2, name: "Okta", slug: "okta", enabled: true },
];

/**
 * tokenAuthResponse answers the token-auth GETs for `resource`/`id`
 * (stored: the endpoint's value; issuers named from TOKEN_ISSUERS) and the
 * issuer options; null for any other URL, so callers fall through to
 * their own stubs.
 */
export const tokenAuthResponse = (url, stored) => {
  if (url === "/token-auth/issuer-options") return Promise.resolve({ data: { data: TOKEN_ISSUERS } });
  if (/\/token-auth$/.test(url)) {
    const issuers = TOKEN_ISSUERS.filter((i) => (stored.issuer_ids || []).includes(i.id));
    return Promise.resolve({ data: { data: { ...stored, issuers } } });
  }
  return null;
};

export const tokenSection = () => screen.getByTestId("token-auth-section");
export const tokenSwitch = () => within(tokenSection()).getByRole("checkbox", { name: "Accept access tokens" });
export const appKeysSwitch = () => within(tokenSection()).getByRole("checkbox", { name: "Accept App keys too" });

export const pickIssuer = async (name) => {
  fireEvent.mouseDown(within(tokenSection()).getByRole("combobox", { name: "Accepted issuers" }));
  fireEvent.click(await screen.findByRole("option", { name }));
};

/** The PUT bodies sent to url. */
export const tokenAuthPuts = (url) => apiClient.put.mock.calls.filter((c) => c[0] === url).map((c) => c[1]);
