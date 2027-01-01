---
section: security
group: Console and management API
---
- **Viewer and Editor cannot read tool decisions** (TAS-109). The new page **Agents > Tool decisions** is for data per developer: what tool rules decide about an agent's tool calls. Reading it needs `tool-decisions:read`. Of the built-in roles, only Owner, Administrator and Auditor have it. See [Roles and permissions](docs/site/docs/rbac.md).
