import { formatBudgetDisplay, budgetLabel, effectivePeriod, periodLabel } from "./budgetFormatter";

// Weekly and daily budgets (TAS-46): without the API's period the estimate
// follows services/budget.Period in UTC (weekly from a Monday, or from the
// budget start date's weekday; daily from midnight), and monthly is as
// before. 2026-12-02 is a Wednesday in the ISO week Nov 30 - Dec 6.
describe("budget period kinds", () => {
  afterEach(() => jest.useRealTimers());
  const at = (iso) => jest.useFakeTimers().setSystemTime(new Date(iso));
  const text = (item) => formatBudgetDisplay({ monthlyBudget: 10, currentUsage: 1, ...item }).replace(/^.* for /, "");

  it.each([
    ["weekly, ISO week", { budgetPeriod: "weekly" }, "2026-12-02T12:00:00Z", "Nov 30 - Dec 6"],
    ["weekly, last second of the week", { budget_period: "weekly" }, "2026-12-06T23:59:59Z", "Nov 30 - Dec 6"],
    ["weekly, Monday 00:00 starts the next", { budgetPeriod: "weekly" }, "2026-12-07T00:00:00Z", "Dec 7 - Dec 13"],
    ["weekly, anchored on a Thursday", { budgetPeriod: "weekly", budgetStartDate: "2026-11-05T15:30:00Z" }, "2026-12-02T12:00:00Z", "Nov 26 - Dec 2"],
    ["weekly, anchor in the future", { budgetPeriod: "weekly", budgetStartDate: "2026-12-10T00:00:00Z" }, "2026-12-02T12:00:00Z", "Nov 26 - Dec 2"],
    ["weekly, across the year end", { budgetPeriod: "weekly" }, "2027-01-01T08:00:00Z", "Dec 28 - Jan 3"],
    ["daily", { budgetPeriod: "daily" }, "2026-12-02T23:59:59Z", "Dec 2"],
    ["monthly unchanged", { budgetPeriod: "monthly", budgetStartDate: "2025-01-15T00:00:00Z" }, "2026-10-29T12:00:00Z", "Oct 15 - Nov 14"],
    ["unset is monthly", { budgetPeriod: "" }, "2026-12-02T12:00:00Z", "Dec 1 - Dec 31"],
  ])("%s", (_name, item, now, want) => {
    at(now);
    expect(text(item)).toBe(want);
  });

  it("prefers the API's period", () => {
    at("2026-12-02T12:00:00Z");
    expect(text({ budgetPeriod: "weekly", period_start: "2026-12-02T14:00:00Z", period_end: "2026-12-09T00:00:00Z" }))
      .toBe("Dec 2 - Dec 8");
    expect(text({ budgetPeriod: "daily", periodStart: "2026-12-02T00:00:00Z", periodEnd: "2026-12-03T00:00:00Z" }))
      .toBe("Dec 2");
  });

  it("names the period", () => {
    expect(effectivePeriod(undefined)).toBe("monthly");
    expect(effectivePeriod("bogus")).toBe("monthly");
    expect(periodLabel("weekly")).toBe("Weekly");
    expect(periodLabel("")).toBe("Monthly");
    expect(budgetLabel("daily")).toBe("Budget (daily)");
    expect(budgetLabel(null)).toBe("Budget (monthly)");
  });
});
