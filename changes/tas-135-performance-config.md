---
section: config
group: Console and management API
---
- **LLM performance analytics settings** (TAS-135). `PERFORMANCE_ROLLUP_RETENTION_DAYS` (default `35`) sets how long hourly performance rollups are kept, `PERFORMANCE_MIN_TAIL_SAMPLES` (default `10`) sets the sample-size rule for percentiles, and `PERFORMANCE_MIN_OUTPUT_TOKENS` (default `10`) sets the minimum output tokens for output speed. See [Configuration](docs/site/docs/configuration.md#llm-performance-analytics).
