---
section: config
group: Projects
---
- **Projects add two settings and no environment variables** (TAS-79, Enterprise). **Personal keys** (`personal_keys_enabled`) and **Require a project** (`require_project`) are both off by default and set on **Settings > Projects** or with `PUT /api/v1/project-settings`. They need projects access across the whole installation. On Microgateways, personal project keys need full credential sync (`EDGE_CREDENTIAL_SYNC=full`, Enterprise); an edge that validates keys on demand, the default, refuses them with 403 `personal_keys_unavailable`. See [Projects for Administrators](docs/site/docs/projects-admin.md#settings-projects).
