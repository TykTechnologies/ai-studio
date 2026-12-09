---
section: security
group: Guardrails and filters
---
- **Filter scripts can no longer build unbounded strings** (TAS-94). A string or byte value in a filter script is capped at 64 MiB (`FILTER_SCRIPT_MAX_STRING_BYTES`). A script that keeps doubling a string used to stay within the allocation limit while using gigabytes of memory. It now fails at the cap. See [Runtime Limits](docs/site/docs/filters.md#runtime-limits-and-outbound-calls-enterprise).
