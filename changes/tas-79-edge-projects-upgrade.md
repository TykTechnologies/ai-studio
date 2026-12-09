---
section: upgrade
group: Edges and control plane
---
- **Upgrade the Microgateways that serve project Apps before handing out personal keys** (TAS-79). A Microgateway released before this change does not know personal keys. It refuses them, because a personal key has no App of its own. It does not read `X-Tyk-Project` either: it ignores the header, does not check it against the App's project, and passes it on to the vendor with the rest of the request. App keys of member and pinned Apps keep working on it and are charged to their App's project. `GET /api/v1/project-settings/older-edges` lists these edges.
- **Personal keys work only on edges with the credential sync.** An edge that checks keys on demand refuses them (fail closed).
- **The projects settings are in the configuration snapshot only while one is on.** With `require_project` and `personal_keys_enabled` both off (the default), the snapshot and its checksum are unchanged, so edges do not show as Pending after the upgrade. Turning a setting on changes the checksum: push the configuration to apply it. An App's project travels with the App, which is outside the checksum.
- **The edge database gains columns.** `apps` gets `project_id`, `project_code`, `project_archived` and `managed_by_project`, and `synced_credentials` gets `kind`, `user_id` and `default_project_id`. The change is additive.
