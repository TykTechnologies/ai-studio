---
section: upgrade
group: Guardrails and filters
---
- **More answers can be refused with tool call scanning on** (TAS-83). A guardrail with `tool_calls.scan` now reads more types of Responses tool calls. In every vendor format it also reads the tool calls of an answer that repeats a JSON key. An answer that passed before can be refused if a call in it is flagged.
