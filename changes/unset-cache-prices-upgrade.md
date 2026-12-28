---
section: upgrade
group: Gateway
---
- **Enter the cache prices of your Anthropic and Bedrock models before you upgrade.** This affects models that have an input price but no cache read or cache write price.
  - **What changes:** a cache price of 0 now means "not set" for every vendor, and those tokens are charged at the input price. Until now, cached tokens of these models cost nothing. OpenAI, Google AI and Vertex models already work this way.
  - **Effect:** recorded spend rises for calls that use the prompt cache, and budgets fill sooner. For cache reads, the recorded cost can be well above what the vendor charges, until you enter the price.
  - **What to do:** open each model on the Model Prices page and enter the cache read, cache write and 1 hour cache write prices. Before you save, decide whether to correct past costs too (see below). A 1 hour price of 0 still means the cache write price, which now falls back to the input price.
  - **Past costs** don't change with the upgrade. To charge past cached tokens too, do it **before you upgrade and in one step**: enter the prices on the model's edit page and choose **update and recalculate**. That reprices all past requests of the model at the prices you enter, so don't use it if the model's prices have changed over time. The order matters for requests recorded before 2.3, or by an edge older than 2.3:
    - If you save the prices first and recalculate later, these requests keep their old cost, and recalculating again doesn't correct it.
    - If you recalculate after the upgrade, these requests come out too low, even lower than before, if they used the cache while it had no price.

    Requests recorded by 2.3 or later come out right in any order.
  - **Microgateways** calculate the cost themselves, so each one changes when you upgrade it.
