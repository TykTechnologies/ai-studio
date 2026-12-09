---
section: new
group: Edges and control plane
---
### Projects on Microgateways

Microgateways now resolve projects the way the embedded gateway does (TAS-79, Enterprise). Each App reaches its edges with its project's ID, budget code and archived state. The credential sync sends personal keys to the edges that serve at least one of the user's project Apps, with the user and their default project. On an edge, `X-Tyk-Project` resolves as it does in AI Studio. A personal key continues as the user's member App in the named project, or in the default project when there is no header. A member App's key or a pinned App's key may name only its own project. The refusals are the same: `project_not_allowed`, `project_mismatch`, `project_not_applicable`, `project_archived`, `membership_suspended` and `project_required`. The header is never sent to the vendor, and the response names the project in `X-Tyk-Project`. With `require_project` on, an edge refuses an LLM request from an App that is not charged to a project with 400 `project_required`, as AI Studio does. A personal key that is revoked or suspended in AI Studio is refused on a connected edge after the next credential sync. Archiving a project or changing its budget code also reaches edges with the credential sync. An edge refuses a member App of an archived project with 403 `project_archived`, as AI Studio does, even before the switched-off key reaches it; other Apps pinned to an archived project keep working.

Personal keys need full credential sync (`EDGE_CREDENTIAL_SYNC=full`). An edge that checks keys on demand (the default) refuses personal keys, and so does an edge whose synced list has gone stale. AI Studio's on-demand check knows no App for a personal key and says so, so the edge refuses the request with 403 `personal_keys_unavailable` and a message naming the setting, not with a generic 401.

Edges report a `projects_v1` capability when they register, and `personal_keys_v1` too when they run full credential sync. Edges serving project Apps that refuse personal keys are listed for administrators:

- `GET /api/v1/project-settings/older-edges` lists the edges serving any App charged to a project that did not report `projects_v1`. It needs global projects read access.
- `GET /api/v1/projects/{id}/older-edges` lists them for one project's Apps. Project Leads and Coordinators can read it for their own projects. Any other project answers 404.

Both answer `data`, the edges without `projects_v1`, and `without_personal_keys`, the edges with `projects_v1` but without `personal_keys_v1`. Each entry has `edge_id`, `namespace`, `version` and `status`. Disconnected edges are left out. A global App counts for every edge, and a namespaced App for the edges in its namespace.
