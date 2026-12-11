---
section: security
group: Guardrails and filters
---
- **The legacy completions endpoint is screened, logged and charged, and response guardrails fail closed on more unreadable answers** (TAS-94). `POST /ai/{llm}/v1/completions` called the vendor directly, so no request or response filter ran, and the call was neither logged nor charged to a budget. That was true in AI Studio and on edge gateways. It now goes through the gateway like a chat completion, failover included. A buffered answer of a known shape that shows no text field, tool call or image (an answer in a field the gateway does not read, a content block of an unknown type) is now an extraction failure that the guardrail's fail mode decides, as for a stream. Model reasoning and the answer are screened with a line break between them, so a secret at the end of the reasoning is still found. See [Guardrails](/docs/guardrails) and [Proxy](/docs/proxy).
