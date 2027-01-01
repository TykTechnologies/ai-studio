---
section: upgrade
group: Guardrails and filters
---
- **Existing guardrails on tool calls can reach other verdicts**. The goal of a tool call is now the user's message on both OpenAI APIs. On Chat Completions, `developer` messages now belong to the system prompt, as on the Responses API. This affects guardrails that [scan tool calls](docs/site/docs/guardrails.md#tool-calls) with an HTTP classifier, which can judge the same call differently. If an application has its instructions only in a `developer` message and sends no user message, its tool calls now have no goal: turn on `include_system` to send those instructions to the classifier. Stored verdicts for the calls concerned are not used again, so the classifier is asked once more for each. Edge gateways need this release too.
