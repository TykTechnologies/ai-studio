---
section: security
group: Console and management API
---
- **`roles:write` no longer lets you grant more than you hold** (Enterprise, TAS-87). Unless you are a full administrator, roles you create, edit, clone or assign can hold only permissions you hold yourself (in the Workspace, for a Workspace assignment), and only a full administrator assigns or removes the Administrator role or any other role holding every permission. Before, a `roles:write` holder could assign Administrator to themselves. Refusals are `403 permission_denied` naming the missing permissions. See [Roles and permissions](docs/site/docs/rbac.md#things-to-know).
