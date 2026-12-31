---
section: fixes
group: Observability
---
- **The OpenTelemetry export of agent traces sends whole turns** (TAS-156, Enterprise Edition). A turn was exported 30 seconds after it started, so later calls were missing. It is now exported once it has ended. Calls that join a turn after that are still not exported. See [When a turn is exported](docs/site/docs/agent-tracing.md#when-a-turn-is-exported).
