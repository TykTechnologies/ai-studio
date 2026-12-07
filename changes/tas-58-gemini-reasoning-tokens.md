---
section: fixes
group: Gateway
---
- **Gemini thinking tokens appear in the usage on `/ai/`, `/v1` and routers** (TAS-58). For Google AI and Gemini Platform (Vertex) LLMs, the OpenAI-shaped usage left out a thinking model's thinking tokens. For example, a Vertex call billed for 103 tokens reported `completion_tokens: 1` and `total_tokens: 8`. The usage now follows OpenAI's convention for reasoning models: `completion_tokens_details.reasoning_tokens` holds the thinking tokens, `completion_tokens` includes them, and `total_tokens` matches Gemini's own total. This applies to buffered responses and to the usage chunk of a stream. Analytics, budgets and rate limits already counted thinking tokens and are unchanged. See [How the translating endpoints reach the vendor](docs/site/docs/proxy.md#how-the-translating-endpoints-reach-the-vendor).
