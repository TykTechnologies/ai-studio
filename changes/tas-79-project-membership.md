---
section: new
group: Projects
---
### Project membership and member Apps

Accepting a project invite makes you a member (TAS-79, Enterprise). Studio creates your member App for the project at once: it is approved, has the project's assets, and its key works straight away. Its budget is your allocation: your own if one was set for you, otherwise the project's default member allocation. Accepting the same invite again returns the same membership and makes no second App. If a license limit stops the App being created, the join is refused and the invite stays open.

In the portal, members see their projects under **Projects**. There they can show and rotate their key for each project, and leave a project. Member Apps are not listed among your own Apps. Leaving, or being removed, switches the key off and keeps the App and its spend history; accepting a new invite later switches the same App back on with the project's current assets. Administrators can list a project's members, suspend and reactivate them, set or clear their allocation, and remove them. A change to the project's default allocation reaches only the members who use the default, and a change of budget period reaches every member. Disabling or deleting a user ends their memberships.

A member App follows its project and membership. Changing its assets, project, owner, Workspace, budget, period or name, switching it or its key on or off, or deleting it through the Apps API, the portal or the credentials API answers 409 `managed_by_project`. An object hook cannot change a member App's project: such a change is put back. Binding a token-auth client to it is still allowed. Joining a project grants nothing in the admin views and does not depend on the member's Workspaces.

In the API: `GET /api/v1/projects/{id}/members`, `PATCH`/`DELETE /api/v1/projects/{id}/members/{user_id}`, and for the member `POST /common/project-invites/{id}/accept`, `GET /common/projects`, `GET /common/projects/{id}`, `POST /common/projects/{id}/leave`, `GET /common/projects/{id}/key` and `POST /common/projects/{id}/key/rotate`. The Community Edition answers 402.
