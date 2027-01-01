---
section: fixes
group: Console and management API
---
- **The trace export gets through a short outage of the collector** (TAS-138, Enterprise). AI Studio now repeats a failed export of agent traces for up to `retry.max_elapsed`, one minute by default. Before, `timeout` (10 seconds) also ended the retries. See [If the collector is down](docs/site/docs/agent-tracing.md#if-the-collector-is-down).
