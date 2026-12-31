---
section: upgrade
group: Edges and control plane
---
- **Apps no longer count as waiting for a push.** The configuration checksum no longer covers which Apps hold a tool or data source, so edge gateways may show **Pending** once after the upgrade. It clears when the edge reconnects to an upgraded AI Studio, or when you push. `GET /api/v1/sync/pending-changes` no longer returns changes of type `app`, and has the new type `app_guardrails`. Guardrail changes made before the upgrade, or by an older replica, are not listed and do not stop a Workspace-limited push. AI Studio does not show a Microgateway older than 2.4 as Pending for an App edit: upgrade it, or push after you edit an App. Older Microgateways need a push to lose a plugin resource or get new tracing settings.
