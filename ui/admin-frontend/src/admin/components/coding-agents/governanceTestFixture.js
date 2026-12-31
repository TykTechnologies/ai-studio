// A coding session as codingSessionService.get answers it, and what its page and
// the header of its trace must both show of the rules it ran under.
export const governedSession = ({ governance, ...over } = {}) => ({
  id: 5,
  agent_type: "claude_code",
  agent_type_version: "2.1.0",
  app_id: 7,
  started_at: "2026-12-22T10:00:00Z",
  usage: [{ currency: "USD", calls: 3, cost: 1.5 }],
  ...over,
  governance: {
    agent_type_sources: ["declared"],
    version_flags: ["below_min"],
    agent_type_mismatches: ["unexpected"],
    policies: [
      { id: "acme-base", version: "3", verification: "verified", calls: 2 },
      { id: "acme-lab", version: "", verification: "declared", calls: 1 },
    ],
    more_policies: false,
    calls_without_policy: 0,
    repositories: ["https://git.example.com/shop"],
    more_repositories: false,
    session_cap: { amount: 5 },
    ...governance,
  },
});

export const GOVERNED_FACTS = {
  "Coding agent": "Claude Code 2.1.0 (declared, not verified)Version too oldNot expected by the project",
  Policy: "acme-base v3 (verified)acme-lab (declared, not verified)",
  Repository: "https://git.example.com/shop(declared, not verified)",
  "Session cap": "$1.50 of $5.00",
};

const LABELS = Object.keys(GOVERNED_FACTS);

/** The texts of those facts in a container, by label. */
export const factsIn = (container) =>
  Object.fromEntries(
    [...container.querySelectorAll(".MuiTypography-caption")]
      .filter((e) => LABELS.includes(e.textContent))
      .map((e) => [e.textContent, e.nextElementSibling.textContent]),
  );
