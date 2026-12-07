---
section: upgrade
group: Gateway
---
- **`completion_tokens` and `total_tokens` go up for Gemini thinking models on `/ai/`, `/v1` and routers** (TAS-58). For Google AI and Gemini Platform (Vertex) LLMs, both now include the thinking tokens, which `completion_tokens_details.reasoning_tokens` also reports. Clients that track cost or quota from this usage will see higher numbers that match what Google bills. Models that do not think are unchanged. See [How the translating endpoints reach the vendor](docs/site/docs/proxy.md#how-the-translating-endpoints-reach-the-vendor).
