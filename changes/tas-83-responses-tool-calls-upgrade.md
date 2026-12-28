---
section: upgrade
group: Guardrails and filters
---
- **Check your guardrails with `tool_calls.scan`** (TAS-83). They read every Responses tool call the client acts on and, in every vendor format, the tool calls of an answer that repeats a JSON key. With the action `block`, an answer is refused if one of these calls is flagged.
