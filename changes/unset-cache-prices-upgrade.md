---
section: upgrade
group: Gateway
---
- **Enter the cache prices of your Anthropic and Bedrock models before you upgrade.** This affects models that have an input price but no cache read or cache write price.
  - **What changes:** a cache price of 0 now means "not set" for every vendor, and those tokens are charged at the input price. Until now, cached tokens of these models cost nothing. OpenAI, Google AI and Vertex models already work this way.
  - **Effect:** recorded spend rises for calls that use the prompt cache, and budgets fill sooner. For cache reads, the recorded cost can be well above what the vendor charges, until you enter the price.
  - **What to do:** enter the cache read, cache write and 1 hour cache write prices on the Model Prices page. A 1 hour price of 0 still means the cache write price, which now falls back to the input price.
  - **Past costs** don't change with the upgrade. If you recalculate a model's history afterwards, requests recorded before 2.3, or by an edge older than 2.3, can come out too low if they used the cache while it had no price. To correct such history, enter the prices and recalculate before you upgrade.
  - **Microgateways** calculate the cost themselves, so each one changes when you upgrade it.
