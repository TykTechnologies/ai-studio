---
section: security
group: Console and management API
---
- **Viewer and Editor cannot read tool decisions** (TAS-109). The new page **Coding agents > Tool decisions** is for data per developer: what tool rules decide about an agent's tool calls. Tool rules are not applied on developers' machines yet, so the page stays empty for now. Reading it needs `tool-decisions:read`. Of the built-in roles, only Owner, Administrator and Auditor have it. See [Roles and permissions](docs/site/docs/rbac.md).
