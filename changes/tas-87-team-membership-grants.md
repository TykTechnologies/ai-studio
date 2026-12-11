---
section: security
group: Console and management API
---
- **Team membership no longer grants more than you hold** (Enterprise, TAS-87). With `groups:write` (or `users:write`, through a user's teams and roles) you could add anyone, yourself included, to a team holding Administrator or roles beyond your own, or remove a full administrator from such a team. Unless you are a full administrator, you can now add members only to teams whose roles you hold yourself, and only a full administrator can take a full administrator out of a team holding every permission, or delete such a team while a full administrator is a member. Refusals are `403 permission_denied` naming the missing permission. See [Roles and permissions](docs/site/docs/rbac.md#assigning-roles).
