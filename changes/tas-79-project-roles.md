---
section: new
group: Projects
---
### Project Leads and Project Coordinators

Administrators can make a user a **Project Lead** or **Project Coordinator** of a project, on the project's page (TAS-79, Enterprise). These are two built-in roles that apply only to the projects they are assigned on. On that project:
- A Coordinator can see the project, its members, invites and budget, invite people and resend or revoke invites, and suspend, reactivate or remove members.
- A Lead can do the same, and can also change the project's assets, its default member allocation and members' own allocations.

A Lead can add only assets they could use themselves in the portal. An asset outside that set is refused with 403 `project_role_limit`, and the refusal names the asset. Removing assets is not restricted. The privacy check applies to every change. A Coordinator can invite only at the project's default allocation: an invite that sets its own allocation is refused with 403 `project_role_limit`. Only administrators can change a project's budget ceiling, period, enforcement, name, budget code or Workspace, archive it, or assign Leads and Coordinators.

A project role adds to the user's other permissions and never restricts them. It makes the assigned project visible to the user even outside their Workspaces, but shows nothing else in those Workspaces. Any other action on that project answers 403, and other projects answer 404. Removing the role, or disabling or deleting the user, ends the access at once on every replica.

The Roles page lists both roles read-only, with exactly what they allow (`project_role: true` and `project_actions` on `GET /api/v1/rbac/roles`). They cannot be edited, cloned, deleted or bound through role bindings (409 `project_role_fixed`). A user's effective permissions list "Project Lead of <project>" and "Project Coordinator of <project>" next to their role bindings. Assign roles with `GET`/`PUT /api/v1/projects/{id}/roles`. The Community Edition answers 402.
