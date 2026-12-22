---
section: upgrade
group: Gateway
---
- **A Microgateway cut off from AI Studio stops serving tokens that act as their user** (TAS-84, Enterprise) once its credential list is older than `EDGE_CREDENTIAL_SYNC_MAX_AGE` (24 hours by default). It answers 503 with `Retry-After` until a sync succeeds. Before, it kept serving them.
- **Plugin endpoints on Microgateways say why they refuse a valid token** (TAS-84, Enterprise). A project or identity refusal now has its own status and code, as on the LLM routes: for example 403 `membership_suspended`, `project_not_allowed`, `agent_suspended` or `subject_not_provisioned`. They answered 401 `invalid credential` before. Update clients that react to the 401.
