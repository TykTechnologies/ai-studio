---
section: security
group: Guardrails and filters
---
- **Script filters no longer miss messages because of another field.** On `/llm/`, a request with, for example, `"reasoning_effort": 50` or an extra `"Messages": []` reached filter scripts with an empty `input.messages`, so a script could not block or redact its content. A field of an unexpected type no longer matters, and a message key in another letter case is refused, in decision requests too. Requests whose messages can't be read are also refused with a policy error when the LLM has an enforcing request filter. That includes a content part without a `type` and a plain string in the content list, which some OpenAI-compatible servers accept. Guardrails and scripts that read `input.raw_input` were not affected. `input.messages` is still not a complete view of every request; see [What `input.messages` holds](docs/site/docs/filters.md#input-messages).
