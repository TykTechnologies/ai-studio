import React from "react";
import { render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import SessionUser from "./SessionUser";

const PSEUDONYM = "0123456789abcdef0123456789abcdef";

describe("SessionUser", () => {
  it("prefers the Studio user's name", () => {
    render(<SessionUser session={{ user_name: "Ada", end_user: PSEUDONYM, user_id: 3 }} masked />);
    expect(screen.getByText("Ada")).toBeInTheDocument();
    expect(screen.queryByTestId("end-user-pseudonym")).not.toBeInTheDocument();
  });

  it("shows the end user as sent when the viewer can read content", () => {
    render(<SessionUser session={{ end_user: "alice@example.com" }} masked={false} />);
    expect(screen.getByText("alice@example.com")).toBeInTheDocument();
  });

  it("labels the end user as a pseudonym when the viewer cannot read content", () => {
    render(<SessionUser session={{ end_user: PSEUDONYM }} masked />);
    expect(screen.getByTestId("end-user-pseudonym")).toHaveTextContent(`${PSEUDONYM} (pseudonym)`);
    expect(screen.getByLabelText(/your role sees end users as stable pseudonyms/)).toBeInTheDocument();
  });

  it("falls back to the on-behalf-of subject, masked like the end user", () => {
    const { rerender } = render(<SessionUser session={{ on_behalf_of: "jane@example.com", user_id: 3 }} masked={false} />);
    expect(screen.getByText("jane@example.com")).toBeInTheDocument();
    rerender(<SessionUser session={{ on_behalf_of: PSEUDONYM }} masked />);
    expect(screen.getByTestId("end-user-pseudonym")).toHaveTextContent(`${PSEUDONYM} (pseudonym)`);
    rerender(<SessionUser session={{ end_user: "alice@example.com", on_behalf_of: "jane@example.com" }} masked={false} />);
    expect(screen.getByText("alice@example.com")).toBeInTheDocument();
  });

  it("marks an unverified on-behalf-of subject, not the end user the client declared", () => {
    const { container, rerender } = render(
      <SessionUser session={{ on_behalf_of: "jane", on_behalf_of_verification: "declared" }} masked={false} />,
    );
    expect(container).toHaveTextContent("jane (declared, not verified)");
    rerender(<SessionUser session={{ on_behalf_of: PSEUDONYM, on_behalf_of_verification: "asserted" }} masked />);
    expect(container).toHaveTextContent(`${PSEUDONYM} (pseudonym) (asserted by the agent)`);
    rerender(<SessionUser session={{ on_behalf_of: "jane", on_behalf_of_verification: "verified" }} masked={false} />);
    expect(container).toHaveTextContent(/^jane ?$/);
    rerender(<SessionUser session={{ end_user: "alice", on_behalf_of: "jane", on_behalf_of_verification: "declared" }} masked={false} />);
    expect(container).toHaveTextContent(/^alice ?$/);
  });

  it.each([
    ["verified", ""],
    [undefined, "(verification not recorded)"],
    ["none", "(not verified)"],
    ["declared", "(declared, not verified)"],
    ["asserted", "(asserted by the agent)"],
  ])("marks an end user who is also the on-behalf-of subject: %s", (verification, mark) => {
    // The whole text.
    const text = (t) => new RegExp(`^${t.trim().replace(/[()]/g, "\\$&")} ?$`);
    const { container, rerender } = render(
      <SessionUser session={{ end_user: "alice", on_behalf_of: "alice", on_behalf_of_verification: verification }} masked={false} />,
    );
    expect(container).toHaveTextContent(text(`alice ${mark}`));
    rerender(<SessionUser session={{ end_user: PSEUDONYM, on_behalf_of: PSEUDONYM, on_behalf_of_verification: verification }} masked />);
    expect(container).toHaveTextContent(text(`${PSEUDONYM} (pseudonym) ${mark}`));
  });

  it("falls back to the Studio user id, then a dash", () => {
    const { rerender } = render(<SessionUser session={{ user_id: 3 }} masked />);
    expect(screen.getByText("User 3")).toBeInTheDocument();
    rerender(<SessionUser session={{}} masked />);
    expect(screen.getByText("—")).toBeInTheDocument();
  });
});
