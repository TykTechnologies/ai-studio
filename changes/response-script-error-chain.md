---
section: security
group: Guardrails and filters
---
- **A failing response script no longer switches off the guardrails after it.** When a response script filter failed (a runtime error, its time limit or a size limit), the filters after it on the same LLM did not run. An answer that a later guardrail would have blocked reached the client. The remaining filters now run, on every LLM route and in Studio chat. A script that fails still does not block the answer itself. Enterprise. See [Filters](docs/site/docs/filters.md#best-practices-for-response-filters).
