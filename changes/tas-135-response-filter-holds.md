---
section: known-issues
group: Console and management API
---
- **Provider TTFT and output speed can read faster than they were when response filters hold a stream** (TAS-135). The gateway can't tell whether the provider was still working during a hold, so it takes the whole hold out of provider TTFT and generation time. When a hold overlaps the provider's own wait, provider TTFT can read close to 0. In "Same model, other providers", a provider whose response filters ran in the period shows **Fastest\*** with a tooltip instead of **Fastest**. The performance API's `metrics.response_filter_hold_average` gives each LLM's average response filter time in ms. The OpenTelemetry provider metrics still include the hold. See [LLM Performance](docs/site/docs/llm-performance.md#where-to-find-it).
