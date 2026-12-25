---
section: new
group: Observability
---
### Tool calls in the client's trace

Agent Call Tracing places a tool call by what asked for it, also when the client sends a `traceparent`, as an HTTP header or in the `_meta` of an MCP request (TAS-119). A call that runs a tool an LLM call asked for has that LLM call as its parent, and links to the client's span. An MCP call that no LLM call asked for continues the client's trace when its `_meta.traceparent` names a span of the client's own. Enterprise. See [Agent Call Tracing](docs/site/docs/agent-tracing.md#correlation-and-confidence).
