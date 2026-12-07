---
section: fixes
group: Gateway
---
- **OpenTelemetry export failures are rate-limited warnings in the configured log** (TAS-69). With an unreachable collector, every failed span batch was printed through Go's standard log, unformatted and without a limit. Span and metric export failures are now warnings through the configured logger on AI Studio and the Microgateway, at most once a minute with a count of the failures since the last one, plus a final count on shutdown. Other OpenTelemetry errors are logged the same way, at most once a minute with a count. URL credentials, query strings and OTLP header values are removed from these lines. An embedding host that supplies its own tracer or meter provider keeps its own error handler. See [Observability](docs/site/docs/observability.md#when-the-collector-is-unavailable).
