---
section: fixes
group: Gateway
---
- **Usage of a model with no price is counted and reported** (TAS-93, E-L7). Such usage is recorded at zero cost and never reaches a budget. It is now counted in `aistudio_llm_unpriced_usage_total`, and the first time it happens on an LLM or App with a budget, AI Studio's gateway sends the administrators one notification linking to **Model Prices**. See [Models without a price](docs/site/docs/budgeting.md#models-without-a-price).
