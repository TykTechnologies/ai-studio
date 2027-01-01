---
section: fixes
group: Gateway
---
- **OTLP/gRPC exports work again soon after the collector is back** (TAS-138). After an outage of a few minutes, exports of traces and metrics could keep failing for up to about 2 minutes although the collector was back, and spans were lost. AI Studio and the Microgateway now try to connect about every 5 seconds. OTLP/HTTP was not affected. See [If the collector is down](docs/site/docs/agent-tracing.md#if-the-collector-is-down).
