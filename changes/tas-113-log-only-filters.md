---
section: new
group: Guardrails and filters
---
### Try a filter on real traffic before it enforces

Filters and guardrails have a new **log-only** mode (TAS-113). The filter runs on requests, responses, streams, chats and tool calls and records what it would have done as compliance events, but never blocks or changes anything. When you are happy with what it finds, switch it to **Enforce**.

Paid guardrail providers bill the calls of a log-only guardrail like any other. See [Log-only mode](docs/site/docs/filters.md#log-only-mode) for what is recorded and what is not checked.
