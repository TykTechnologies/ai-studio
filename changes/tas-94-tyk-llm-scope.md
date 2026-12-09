---
section: security
group: Guardrails and filters
---
- **`tyk.llm` in filter scripts only calls LLMs the filter may use** (TAS-94). A script used to be able to call any LLM by ID, with that LLM's credentials. It can now call only an active LLM that is in the filter's Workspace or the Default Workspace, and whose privacy score is at least that of the data being screened: the request's or chat's LLM, or, for a tool filter, the tool. Any other ID gets one generic refusal. On edge gateways, a script can still call any active LLM pushed to that edge, because edges don't receive the Workspace and privacy score. See [Filters](docs/site/docs/filters.md).
