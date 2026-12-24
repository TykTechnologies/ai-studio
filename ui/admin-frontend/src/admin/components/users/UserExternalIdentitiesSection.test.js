import React from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import apiClient from "../../utils/apiClient";
import UserExternalIdentitiesSection from "./UserExternalIdentitiesSection";

jest.mock("../../utils/apiClient", () => ({
  __esModule: true,
  default: { get: jest.fn(), post: jest.fn(), delete: jest.fn() },
}));

const ok = (data) => Promise.resolve({ data: { data } });
let links;

beforeEach(() => {
  jest.clearAllMocks();
  links = [{ id: 3, issuer_id: 1, issuer_name: "Okta", subject: "00u-alice", source: "jit" }];
  apiClient.get.mockImplementation((url) => {
    if (url === "/users/8/external-identities") return ok(links);
    if (url === "/token-auth/issuers") return ok([{ id: 1, name: "Okta" }, { id: 2, name: "Entra" }]);
    return ok([]);
  });
  apiClient.post.mockImplementation((url, body) => {
    links = [...links, { id: 4, issuer_id: body.issuer_id, issuer_name: "Entra", subject: body.subject, source: "admin" }];
    return ok(links[links.length - 1]);
  });
  apiClient.delete.mockImplementation(() => {
    links = [];
    return Promise.resolve({ status: 204 });
  });
});

describe("UserExternalIdentitiesSection", () => {
  it("lists, links and unlinks the user's token subjects", async () => {
    render(<UserExternalIdentitiesSection userId="8" />);
    const row = await screen.findByTestId("external-identity-3");
    expect(row).toHaveTextContent("Okta");
    expect(row).toHaveTextContent("00u-alice");
    expect(row).toHaveTextContent("Created on first request");

    const section = screen.getByTestId("user-external-identities");
    const link = within(section).getByRole("button", { name: "Link" });
    expect(link).toBeDisabled();
    fireEvent.mouseDown(within(section).getByRole("combobox", { name: "Identity provider" }));
    fireEvent.click(await screen.findByRole("option", { name: "Entra" }));
    fireEvent.change(within(section).getByLabelText("Subject"), { target: { value: " oid-alice " } });
    fireEvent.click(link);
    await waitFor(() =>
      expect(apiClient.post).toHaveBeenCalledWith("/users/8/external-identities", { issuer_id: 2, subject: "oid-alice" }),
    );
    expect(await screen.findByTestId("external-identity-4")).toHaveTextContent("Linked by an administrator");

    fireEvent.click(screen.getByRole("button", { name: "Unlink 00u-alice" }));
    await waitFor(() => expect(apiClient.delete).toHaveBeenCalledWith("/users/8/external-identities/3"));
    expect(await screen.findByText("No external identities")).toBeInTheDocument();
  });

  it("shows the API's refusal, such as a subject linked to another user", async () => {
    apiClient.post.mockRejectedValue({ response: { status: 409, data: { errors: [{ detail: "the subject is already linked to another user" }] } } });
    render(<UserExternalIdentitiesSection userId="8" />);
    const section = await screen.findByTestId("user-external-identities");
    fireEvent.mouseDown(within(section).getByRole("combobox", { name: "Identity provider" }));
    fireEvent.click(await screen.findByRole("option", { name: "Okta" }));
    fireEvent.change(within(section).getByLabelText("Subject"), { target: { value: "00u-bob" } });
    fireEvent.click(within(section).getByRole("button", { name: "Link" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("already linked to another user");
  });

  it.each([
    ["Community Edition", 402],
    ["not a full administrator", 403],
  ])("is hidden: %s", async (_, status) => {
    apiClient.get.mockImplementation(() => Promise.reject({ response: { status, data: { errors: [{ detail: "no" }] } } }));
    const { container } = render(<UserExternalIdentitiesSection userId="8" />);
    await waitFor(() => expect(apiClient.get).toHaveBeenCalled());
    await waitFor(() => expect(container).toBeEmptyDOMElement());
  });
});
