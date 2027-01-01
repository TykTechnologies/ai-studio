import React from "react";
import { render } from "@testing-library/react";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import { governanceFacts } from "./governanceFacts";
import { governedSession } from "./governanceTestFixture";

const texts = (governance, over) => {
  const session = governedSession({ ...over, governance });
  return Object.fromEntries(
    governanceFacts(session, []).map(([label, content]) => [label, render(<ThemeProvider theme={testTheme}>{content}</ThemeProvider>).container.textContent]),
  );
};
const noFlags = { version_flags: [], agent_type_mismatches: [] };

describe("governanceFacts", () => {
  it.each([
    [["registry"], "claude_code 2.1.0 (verified)"],
    [["registry", "token"], "claude_code 2.1.0 (verified)"],
    [["declared"], "claude_code 2.1.0 (declared, not verified)"],
    [["detected"], "claude_code 2.1.0 (not verified)"],
    [["declared", "token"], "claude_code 2.1.0 (not verified)"],
    [[], "claude_code 2.1.0 (verification not recorded)"],
  ])("says how far an agent type from %j is verified", (sources, want) => {
    expect(texts({ ...noFlags, agent_type_sources: sources })["Coding agent"]).toBe(want);
  });

  it("does not say that an unknown agent is verified", () => {
    expect(texts({ ...noFlags, agent_type_sources: [] }, { agent_type: "", agent_type_version: "" })["Coding agent"].trim()).toBe("Unknown");
  });

  it("says that there is no policy, or that some calls had none, or that there are more", () => {
    expect(texts({ policies: [], calls_without_policy: 3 }).Policy).toBe("None named");
    expect(texts({ policies: [], calls_without_policy: 0 }).Policy).toBe("–"); // its calls are deleted
    const policies = [{ id: "acme", version: "3", verification: "", calls: 1 }];
    expect(texts({ policies, calls_without_policy: 2, more_policies: true }).Policy).toBe(
      "acme v3 (verification not recorded)And othersCalls that named none: 2",
    );
  });

  it("leaves out a cap that is not there, and shows a dash without a repository", () => {
    const got = texts({ repositories: [], session_cap: undefined });
    expect(got.Repository).toBe("–");
    expect(got).not.toHaveProperty("Session cap");
  });

  it.each([
    [["projects:read", "agent-types:read"], "Needs permission to read projects and agent types"],
    [["agent-types:read"], "Needs permission to read agent types"],
  ])("says that seeing a cap needs %j", (needs, want) => {
    expect(texts({ session_cap: undefined, session_cap_needs: needs })["Session cap"]).toBe(want);
  });

  it("says when the cap is the one for autonomous sessions", () => {
    expect(texts({ session_cap: { amount: 2, autonomy_class: "autonomous" } })["Session cap"]).toBe("$1.50 of $2.00For autonomous sessions");
    const on = { action: "downgrade", model: "small", hard_limit: 9 };
    expect(texts({ session_cap: { amount: 2, on_exhaustion: on } })["Session cap"]).toBe("$1.50 of $2.00Then a cheaper model, small");
  });

  it("gives no amount used once calls of the session are deleted", () => {
    for (const usage of [[], [{ currency: "USD", cost: 1 }]]) {
      expect(texts({}, { usage, incomplete: true })["Session cap"]).toBe("$5.00Used: no longer known, because old calls are deleted");
    }
  });

  it("lists what was used of the cap by currency", () => {
    const usage = [{ currency: "USD", cost: 1 }, { currency: "EUR", cost: 2 }];
    expect(texts({}, { usage })["Session cap"]).toBe("$1.00 + €2.00 of $5.00");
  });
});
