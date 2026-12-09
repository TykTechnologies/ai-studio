import { anthropicSnippet, curlSnippet, gatewayBaseUrl, llmSlugs, openAISnippet } from "./projectSnippets";

jest.mock("../../../config", () => ({ getConfig: () => ({ proxyURL: "https://gw.example/" }) }));

describe("projectSnippets", () => {
  it("slugs the project's named model providers only", () => {
    expect(
      llmSlugs([
        { type: "llm", id: "1", name: "OpenAI Prod" },
        { type: "llm", id: "2", name: "" },
        { type: "tool", id: "3", name: "Weather" },
      ])
    ).toEqual([{ id: "1", name: "OpenAI Prod", slug: "openai-prod" }]);
  });

  it("trims the gateway URL", () => {
    expect(gatewayBaseUrl()).toBe("https://gw.example");
  });

  it("adds X-Tyk-Project only for a budget code", () => {
    expect(openAISnippet("https://gw", "a")).not.toContain("X-Tyk-Project");
    expect(openAISnippet("https://gw", "a", "APL-1")).toContain('default_headers={"X-Tyk-Project": "APL-1"}');
    expect(anthropicSnippet("https://gw", "a", "APL-1")).toContain('default_headers={"X-Tyk-Project": "APL-1"}');
    expect(curlSnippet("https://gw", "a", "APL-1")).toContain('-H "X-Tyk-Project: APL-1"');
    expect(curlSnippet("https://gw", "a")).toContain('-H "Authorization: Bearer $TYK_AI_KEY"');
  });
});
