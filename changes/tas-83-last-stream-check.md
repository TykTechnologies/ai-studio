---
section: fixes
group: Guardrails and filters
---
- **The last guardrail check of a stream is finished when the client has already left** (TAS-83). Many clients close the connection as soon as they have the last event. The check was canceled with it, so a clean answer could be recorded as blocked and a detection could be missing from the compliance events. Checks now go on for up to 30 seconds after the client has left. A script filter that can't run in the last check of a stream records a new compliance event, `filter.error`. See [Guardrails](docs/site/docs/guardrails.md#streaming-responses).
