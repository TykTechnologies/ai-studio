---
section: security
group: Gateway
---
- **Streams cut short are charged** (TAS-93, C-M10). A streamed response blocked by a response filter, broken off by the vendor or abandoned by the client used to be recorded without usage, so it cost nothing against a budget although the vendor billed it. It is now charged from the events that arrived, with the tokens estimated when the vendor's usage event never came, and counted in `aistudio_llm_estimated_usage_total`. Embedded gateway and Microgateway. See [Streams cut short](docs/site/docs/budgeting.md#streams-cut-short).
