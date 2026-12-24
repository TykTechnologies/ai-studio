import {
  DEFAULT_SORT,
  emptyFilters,
  filtersFromSearchParams,
  filtersToSearchParams,
  hasListFilters,
  toListParams,
} from "./anomalyFilters";

const sp = (q) => new URLSearchParams(q);

describe("anomaly page URL state", () => {
  it("round-trips every field", () => {
    const f = {
      tab: "anomalies",
      status: "open",
      severity: "critical",
      type: "early_signal",
      scopeType: "app",
      scopeId: "12",
      projectId: "8",
      agentTypeId: "claude_code",
      from: "2026-03-01",
      to: "2026-03-10",
      sort: "-excess",
      page: 3,
      anomaly: "42",
    };
    expect(filtersFromSearchParams(filtersToSearchParams(f))).toEqual(f);
  });

  it("leaves defaults out of the URL", () => {
    expect(filtersToSearchParams(emptyFilters()).toString()).toBe("");
    expect(filtersToSearchParams({ ...emptyFilters(), tab: "mutes" }).toString()).toBe("tab=mutes");
  });

  it("drops malformed values from a hand-edited link", () => {
    const f = filtersFromSearchParams(
      sp("tab=nope&status=gone&severity=x&type=y&scope_type=planet&scope_id=-1&project_id=0&agent_type_id=a%20b&from=yesterday&to=2026-3-1&sort=name&page=0&anomaly=abc"),
    );
    expect(f).toEqual(emptyFilters());
  });

  it("ignores a scope id without a scope type, and for the org", () => {
    expect(filtersFromSearchParams(sp("scope_id=5")).scopeId).toBe("");
    expect(filtersFromSearchParams(sp("scope_type=org&scope_id=5")).scopeId).toBe("");
  });

  it("drops a Team filter where Team scopes do not exist (Community Edition)", () => {
    const f = filtersFromSearchParams(sp("scope_type=team&scope_id=4"), { teamScope: false });
    expect(f.scopeType).toBe("");
    expect(f.scopeId).toBe("");
    expect(filtersFromSearchParams(sp("scope_type=team&scope_id=4")).scopeType).toBe("team");
  });

  it("knows whether a list filter is set", () => {
    expect(hasListFilters(emptyFilters())).toBe(false);
    expect(hasListFilters({ ...emptyFilters(), page: 4, anomaly: "1", sort: "-excess" })).toBe(false);
    expect(hasListFilters({ ...emptyFilters(), to: "2026-03-01" })).toBe(true);
    expect(hasListFilters({ ...emptyFilters(), projectId: "8" })).toBe(true);
    expect(hasListFilters({ ...emptyFilters(), agentTypeId: "codex" })).toBe(true);
  });
});

describe("toListParams", () => {
  it("sends the filters with whole UTC days", () => {
    const f = { ...emptyFilters(), status: "open", scopeType: "llm", scopeId: "3", projectId: "8", agentTypeId: "codex", from: "2026-03-01", to: "2026-03-31", page: 2 };
    expect(toListParams(f)).toEqual({
      sort: DEFAULT_SORT,
      page: 2,
      page_size: 25,
      status: "open",
      scope_type: "llm",
      scope_id: 3,
      project_id: 8,
      agent_type_id: "codex",
      from: "2026-03-01T00:00:00Z",
      to: "2026-04-01T00:00:00Z",
    });
  });
});
