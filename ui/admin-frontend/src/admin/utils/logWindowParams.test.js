import { formatLogWindow, logWindowFromSearchParams } from "./logWindowParams";

const sp = (q) => new URLSearchParams(q);

describe("logWindowFromSearchParams", () => {
  it("turns an hourly window into its day", () => {
    const w = logWindowFromSearchParams(sp("logs_from=2026-03-10T13:00:00Z&logs_to=2026-03-10T14:00:00Z"));
    expect(w).toEqual(expect.objectContaining({ startDate: "2026-03-10", endDate: "2026-03-10" }));
    expect(formatLogWindow(w)).toBe(
      "Spend anomaly window: 2026-03-10 13:00 to 14:00 UTC. The logs below cover the whole of those days.",
    );
  });

  it("ends a daily window on its own day, logs_to being exclusive", () => {
    const w = logWindowFromSearchParams(sp("logs_from=2026-03-10T00:00:00Z&logs_to=2026-03-11T00:00:00Z"));
    expect(w).toEqual(expect.objectContaining({ startDate: "2026-03-10", endDate: "2026-03-10" }));
    expect(formatLogWindow(w)).toContain("2026-03-10 00:00 to 2026-03-11 00:00 UTC");
  });

  it.each([
    ["missing", ""],
    ["one side only", "logs_from=2026-03-10T13:00:00Z"],
    ["malformed", "logs_from=yesterday&logs_to=today"],
    ["backwards", "logs_from=2026-03-10T14:00:00Z&logs_to=2026-03-10T13:00:00Z"],
  ])("ignores a %s window", (_, q) => {
    expect(logWindowFromSearchParams(sp(q))).toBeNull();
  });
});
