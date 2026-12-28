---
section: upgrade
group: Gateway
---
- **Enter the cache prices of your Anthropic and Bedrock models before you upgrade.** This affects models that have an input price but no cache read or cache write price.
  - **What changes:** a cache price of 0 now means "not set" for every vendor, and those tokens are charged at the input price. Until now, cached tokens of Anthropic and Bedrock models cost nothing. Without a cache price, cached tokens of OpenAI, Google AI, Vertex, Ollama and System One models were already charged at the input price.
  - **Effect:** recorded spend rises for calls that use the prompt cache, and budgets fill sooner. For cache reads, the recorded cost can be well above what the vendor charges, until you enter the price.
  - **What to do:** open each model on the Model Prices page and enter the cache read and cache write prices. Before you save, decide whether to correct past costs too (see below).
  - **1 hour cache writes** get their own price in this release, so you can enter it only after the upgrade. Until then they are charged at the cache write price, as before, or at the input price if that is not set either. Requests from before the upgrade don't say which writes were kept for 1 hour, so recalculating can't correct those.
  - **Past costs** don't change with the upgrade. To charge past cached tokens too, do it **before you upgrade and in one step**: enter the prices on the model's edit page and choose **update and recalculate**. That reprices all past requests of the model at the prices you enter, so don't use it if the model's prices have changed over time. The order matters for requests recorded before 2.3, or by an edge older than 2.3:
    - If you save the prices first and recalculate later, these requests keep their old cost, and recalculating again doesn't correct it.
    - If you recalculate after the upgrade, these requests come out too low, sometimes even lower than before, if they used the cache while it had no price.

    Anthropic and Bedrock requests recorded by 2.3 or later come out right in any order.
  - **Ollama, System One and Vertex:** after the upgrade, don't recalculate or backfill these models over requests from before the upgrade of Studio and all Microgateways. The input tokens of those requests still include the cached ones, which would be charged twice. Enter cache prices for these models only after that upgrade, and save them without recalculating. Before it, a cache price is charged on top of the input price for the same tokens.
  - **Microgateways** calculate the cost themselves, so each one changes when you upgrade it.
