---
section: fixes
group: Guardrails and filters
---
- **Every guardrail compliance event has the id of its request** (TAS-105). Events about a check that failed, was incomplete or could not read the content had none, so they could not be found by request. Two events about responses, a guardrail that failed and held tool calls that were not scanned, were stored without their App. They now count for that App on the compliance pages. Events from before the upgrade stay as they are.
