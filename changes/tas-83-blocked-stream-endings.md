---
section: fixes
group: Guardrails and filters
---
- **Coding agents stop at a blocked answer** (TAS-83). When a response filter or guardrail blocked a streamed answer, many coding agents asked the model again, some without a limit, and each repeat was a paid call. A blocked stream now ends the way clients of its format take as final, with the block message: Responses, Chat Completions, Anthropic Messages and Google with server-sent events. If the upstream fails before the answer has shown anything, the client now gets that failure instead of a block. See [Guardrails](docs/site/docs/guardrails.md#streaming-responses).
