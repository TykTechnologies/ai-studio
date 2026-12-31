---
section: new
group: Observability
---
### Match agent traces with proxy logs and other systems

Every model call in an agent trace now has the gateway's request ID, also in the OpenTelemetry export (TAS-138, Enterprise Edition). The proxy log API returns the call's `trace_id` and `trace_span_id`; the trace ID can take a minute or two to appear. See [Request IDs](docs/site/docs/proxy.md#request-ids).
