---
section: upgrade
group: Observability
---
- **Agent traces reach your OpenTelemetry backend later** (TAS-156, Enterprise Edition). A turn is exported after it has ended. If nothing else ends it, that is about `AGENT_TRACING_TURN_IDLE_TIMEOUT` (5 minutes by default) after its last call. `AGENT_TRACING_EXPORT_MAX_DELAY` has no effect any more, and a value other than `30s` logs a warning at start.
