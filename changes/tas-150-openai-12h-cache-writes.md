---
section: fixes
group: Gateway
---
- **OpenAI's 12-hour cache writes have their own price** (TAS-150). A client can ask OpenAI's Responses API to keep the prompt cache for 12 hours, which costs twice as much as the default of 30 minutes. The gateway billed both at the cache write price, so usage records, budgets and the context ledger showed at most half the cost for the 12-hour part. **To get the right cost, set "Cost per Million Cache Write Tokens, 12 Hours" for the OpenAI models you use**; it is 2.5 times the input price. Without it, the 12-hour part still costs as much as a 30-minute write. Results of Anthropic Message Batches now also use the 1-hour price for 1-hour cache writes. See [Model prices](docs/site/docs/model-prices.md).
