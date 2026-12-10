import { unanchoredModelPatterns } from "./LLMForm";

describe("unanchoredModelPatterns", () => {
  it("lists the patterns not anchored at both ends", () => {
    expect(
      unanchoredModelPatterns(["^gpt-4.*$", "gpt-4.*", "^claude", "mini$", "^gpt-4o$"])
    ).toEqual(["gpt-4.*", "^claude", "mini$"]);
  });

  it("is empty for no patterns", () => {
    expect(unanchoredModelPatterns(undefined)).toEqual([]);
    expect(unanchoredModelPatterns([])).toEqual([]);
  });
});
