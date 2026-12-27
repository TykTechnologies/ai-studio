import React from "react";
import { render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import SessionUser from "./SessionUser";

const PSEUDONYM = "0123456789abcdef0123456789abcdef";

describe("SessionUser", () => {
  it("never shows the App owner", () => {
    const owner = { user_name: "Ada", user_id: 3 };
    const { container, rerender } = render(<SessionUser session={owner} masked={false} />);
    expect(container).toHaveTextContent(/^—$/);
    rerender(<SessionUser session={{ ...owner, on_behalf_of: "jane", on_behalf_of_verification: "verified" }} masked={false} />);
    expect(container).toHaveTextContent(/^jane ?$/);
    rerender(<SessionUser session={{ ...owner, end_user: "alice" }} masked={false} />);
    expect(container).toHaveTextContent(/^alice \(declared, not verified\)$/);
    rerender(<SessionUser session={{}} masked />);
    expect(container).toHaveTextContent(/^—$/);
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

  it("shows the on-behalf-of subject before the end user, masked like the end user", () => {
    const { rerender } = render(<SessionUser session={{ on_behalf_of: "jane@example.com", user_id: 3 }} masked={false} />);
    expect(screen.getByText("jane@example.com")).toBeInTheDocument();
    rerender(<SessionUser session={{ on_behalf_of: PSEUDONYM }} masked />);
    expect(screen.getByTestId("end-user-pseudonym")).toHaveTextContent(`${PSEUDONYM} (pseudonym)`);
    rerender(<SessionUser session={{ end_user: "alice@example.com", on_behalf_of: "jane@example.com" }} masked={false} />);
    expect(screen.getByText("jane@example.com")).toBeInTheDocument();
    expect(screen.queryByText("alice@example.com")).not.toBeInTheDocument();
  });

  it("marks an unverified on-behalf-of subject", () => {
    const { container, rerender } = render(
      <SessionUser session={{ on_behalf_of: "jane", on_behalf_of_verification: "declared" }} masked={false} />,
    );
    expect(container).toHaveTextContent("jane (declared, not verified)");
    rerender(<SessionUser session={{ on_behalf_of: PSEUDONYM, on_behalf_of_verification: "asserted" }} masked />);
    expect(container).toHaveTextContent(`${PSEUDONYM} (pseudonym) (asserted by the agent)`);
    rerender(<SessionUser session={{ on_behalf_of: "jane", on_behalf_of_verification: "verified" }} masked={false} />);
    expect(container).toHaveTextContent(/^jane ?$/);
  });

  it.each([[undefined], ["declared"]])("marks an end user the client declared, also as a pseudonym: %s", (verification) => {
    const { container, rerender } = render(
      <SessionUser session={{ end_user: "alice", end_user_verification: verification }} masked={false} />,
    );
    expect(container).toHaveTextContent(/^alice \(declared, not verified\)$/);
    rerender(<SessionUser session={{ end_user: PSEUDONYM, end_user_verification: verification }} masked />);
    expect(container).toHaveTextContent(new RegExp(`^${PSEUDONYM} \\(pseudonym\\) \\(declared, not verified\\)$`));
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
});
