---
section: fixes
group: Gateway
---
- **Cached prompt tokens of Vertex are counted once.** Gemini's prompt token count includes the tokens read from the cache. Gateway usage records of Vertex now keep them apart from the prompt tokens, as those of Google AI do, so the total matches the one Vertex reports and cached tokens are billed only at the model's cache read price. Without a cache read price they are billed at the input price, as before. Token rate limits count the same as before.
