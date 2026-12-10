import {
  DRIVER_LABELS,
  STATUS_LABELS,
  formatAmount,
  formatDeviation,
  formatScope,
  isOpen,
  label,
} from "./format";

describe("spend anomaly format helpers", () => {
  it("formats amounts by metric and currency", () => {
    expect(formatAmount("cost", "USD", 1234.5)).toBe("$1,234.50");
    expect(formatAmount("cost", "", 2)).toBe("$2.00");
    expect(formatAmount("cost", "EUR", 2)).toBe("EUR 2.00");
    expect(formatAmount("tokens", "USD", 51234.4)).toBe("51,234 tokens");
    expect(formatAmount("requests", "USD", 56)).toBe("56 requests");
    expect(formatAmount("cost", "USD", undefined)).toBe("—");
    expect(formatAmount("cost", "USD", NaN)).toBe("—");
  });

  it("shows new activity instead of a deviation for an idle scope", () => {
    expect(formatDeviation({ deviation_pct: 250.4, new_activity: false })).toBe("+250%");
    expect(formatDeviation({ deviation_pct: null, new_activity: true })).toBe("New activity");
    expect(formatDeviation({})).toBe("New activity");
    expect(formatDeviation(null)).toBe("New activity");
  });

  it("names the scope", () => {
    expect(formatScope({ scope_type: "app", scope_id: 3, scope_name: "Support bot" })).toBe("App: Support bot");
    expect(formatScope({ scope_type: "team", scope_id: 4, scope_name: "" })).toBe("Team: #4");
    expect(formatScope({ scope_type: "org", scope_id: 0 })).toBe("Organization");
    expect(formatScope(undefined)).toBe("—");
  });

  it("labels known values and passes unknown ones through", () => {
    expect(label(STATUS_LABELS, "acknowledged")).toBe("Acknowledged");
    expect(label(DRIVER_LABELS, "volume")).toBe("More requests");
    expect(label(DRIVER_LABELS, "other")).toBe("other");
    expect(label(DRIVER_LABELS, "")).toBe("—");
  });

  it("treats open and acknowledged as open", () => {
    expect(isOpen({ status: "open" })).toBe(true);
    expect(isOpen({ status: "acknowledged" })).toBe(true);
    expect(isOpen({ status: "expected" })).toBe(false);
    expect(isOpen(undefined)).toBe(false);
  });
});
