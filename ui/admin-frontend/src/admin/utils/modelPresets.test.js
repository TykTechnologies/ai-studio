import modelPresets from "./modelPresets";

// 0 is not sent (models/llm_settings.go), so a new call setting leaves
// sampling to the vendor: Claude Sonnet 5 and later reject temperature and
// top_p with a 400.
test("the default call settings send no temperature or top_p", () => {
  expect(modelPresets.default.temperature).toBe(0);
  expect(modelPresets.default.top_p).toBe(0);
});

// TAS-76: the Claude Sonnet 5.5 preset sends no sampling parameter (the
// model rejects any non-default value).
test("the Claude Sonnet 5.5 preset sends no temperature, top_p or top_k", () => {
  const preset = modelPresets["Anthropic Claude Sonnet 5.5"];
  expect(preset.model_name).toBe("claude-sonnet-5-5");
  expect(preset.temperature).toBe(0);
  expect(preset.top_p).toBe(0);
  expect(preset.top_k).toBe(0);
});
