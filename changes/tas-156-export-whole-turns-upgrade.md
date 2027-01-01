---
section: upgrade
group: Observability
---
- **Agent traces reach your OpenTelemetry backend later** (TAS-156, Enterprise Edition). A turn now usually arrives a little over 5 minutes after its last call. `AGENT_TRACING_TURN_IDLE_TIMEOUT` sets this time, and also when AI Studio closes a turn that is still waiting. See [When a turn is exported](docs/site/docs/agent-tracing.md#when-a-turn-is-exported). `AGENT_TRACING_EXPORT_MAX_DELAY` has no effect any more, and a value other than `30s` logs a warning at start.
