---
section: new
group: Console and management API
---
### LLM performance analytics

The provider and model pages now show how each LLM and model performs (TAS-135). The figures are time to first token, time to first answer token, output speed, end-to-end latency and error rates (with 429s and timeouts apart), at p50, p90, p95 or p99, compared with the previous period. A breakdown shows where the time goes: auth and plugins, request filters and guardrails, translation, the provider, and response filters. "Same model, other providers" compares providers serving one model on provider TTFT. Data is kept as hourly rollups for 35 days, recorded on the embedded gateway and on upgraded Microgateways. Anyone who can read an LLM sees its performance. A read API serves the same data under `/api/v1/llms/{id}/performance`, `/api/v1/performance/llms` and `/api/v1/performance/model-comparison`. See [LLM Performance](docs/site/docs/llm-performance.md).
