---
section: security
group: Guardrails and filters
---
- **The redaction helpers no longer leave text in place.** `tyk.redact_pattern` and `tyk.redact` could return a Google or Vertex request with the original text still in it, and dropped images and tool calls on other vendors. They now rewrite the request in place for every vendor, including tool call arguments and tool results. A request is refused if text to redact is somewhere it can't be rewritten, such as an object key or a tool name. Signed thinking and encrypted content are not redacted; see the [Filters page](docs/site/docs/filters.md#available-helper-functions).
