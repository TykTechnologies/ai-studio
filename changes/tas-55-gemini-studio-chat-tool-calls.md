---
section: fixes
group: Chat
---
- **Tool calls failed in Studio Chat on Google AI and Gemini Platform (Vertex) LLMs** (TAS-55). Gemini returns tool calls without an ID, and Studio Chat skipped every call that had none, so the tool never ran and Gemini refused the next turn (`must include at least one parts field`). Gemini 3 models also need each tool call's thought signature back on the next turn, and Studio Chat dropped it (`missing thought_signature`). Studio Chat now gives every Gemini tool call an ID and sends Gemini 3's thought signatures back, so Gemini 3 tool loops in Studio Chat work on Google AI and Vertex LLMs. On `/ai/` and `/v1`, a Gemini tool call without a thought signature now gets an ID of the form `call_` followed by 16 hex characters, instead of `call_` followed by a UUID. Signed IDs (`call_gs1_...`) are unchanged. See [the OpenAI-compatible endpoint](docs/site/docs/proxy.md#3-openai-compatible-endpoint-aillmslugv1).
