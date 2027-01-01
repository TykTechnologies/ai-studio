---
section: upgrade
group: Guardrails and filters
---
- **Existing guardrails on tool calls can reach other verdicts**. The goal of a tool call is now the user's message on both OpenAI APIs. On Chat Completions, `developer` messages now belong to the system prompt when a tool call is judged, as on the Responses API. This is only about the goal: for the messages to inspect, `developer` messages count as user text on both APIs. This affects guardrails that [scan tool calls](docs/site/docs/guardrails.md#tool-calls) with an HTTP classifier, which can judge the same call differently. If an application has its instructions only in a `developer` message and sends no user message, its tool calls now have no goal: turn on **Include the system prompt in the call's context** (`tool_calls.include_system`) in the guardrail. The classifier then gets the system prompt and the `developer` messages with each tool call, so only turn it on if it may see them. Edge gateways need this release too.
