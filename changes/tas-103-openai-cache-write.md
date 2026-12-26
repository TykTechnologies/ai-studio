---
section: fixes
group: Gateway
---
- **Tokens that OpenAI writes to its prompt cache are recorded and priced as cache writes on `/v1/responses` too** (TAS-103). They were recorded as normal input there, in background responses and batches, on endpoints such as `/v1/completions`, and in Studio chats. If you set a cache write price for a model, as for the GPT-5.6 models, the cost in usage records, budgets and the context ledger was too low, for example for Codex. New calls have the right cost, so it can go up. Earlier records keep theirs. Without a cache write price, these tokens still cost as much as normal input. See [Model prices](docs/site/docs/model-prices.md).
