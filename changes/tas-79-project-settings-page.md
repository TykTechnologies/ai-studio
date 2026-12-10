---
section: new
group: Projects
---
### Settings > Projects

A new **Settings > Projects** page in the admin UI turns personal keys and **Require a project** on and off (TAS-79, Enterprise; `GET`/`PUT /api/v1/project-settings`). These settings apply to every project and every edge gateway, so the page needs the projects read permission granted globally (projects write to change them); a Workspace grant or a project role doesn't open it.

Above the settings, the page warns about edge gateways serving project Apps that refuse personal keys (`GET /api/v1/project-settings/older-edges`): edges released before project support, which need an upgrade, and edges that support projects but run without full credential sync, which need `EDGE_CREDENTIAL_SYNC=full`. Each warning lists the edge's ID, namespace and version, and none shows when every edge is ready.

The Roles page now shows the Project Lead and Project Coordinator roles read-only with their project actions, role pickers no longer offer them, and a user's effective permissions list their project roles with a link to each project.
