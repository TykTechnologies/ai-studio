---
section: fixes
group: Guardrails and filters
---
- **The guardrail judge gives a verdict on Claude models that think by default** (TAS-76). Claude Sonnet 5 and 5.5, Opus 5 and 5.5, Haiku 5.5, Fable and Mythos count their thinking toward the output limit, so a judge on one of them (such as the new default `claude-sonnet-5-5`) could run out of tokens before answering, and an answer that came after a thinking block was read as empty. These models now get the judge's larger output limit, as OpenAI and Gemini reasoning models already did, and the judge reads the text answer.
- **Semantic routing reads the answer after a thinking block** (TAS-76). A Semantic Router that asks an LLM (on the gateway) and uses a Claude model that thinks by default read an empty answer whenever the model thought first; it now reads the text answer.
