---
section: new
group: Projects
---
### Token-auth clients and projects

A token-auth client can be charged to a project (TAS-78, Enterprise). A project member's App can carry token bindings, so its edge traffic is recorded against the project and its budget code. Renaming or deleting that App is still refused with 409 `managed_by_project`.

When **Require project** is on, a token-auth client's App is not activated automatically. Provisioning creates the App unpinned and inactive, as it does for a self-service request, and never auto-approves it, even when approval is otherwise off. The administrator notice says that a project is required. Until an administrator pins the App to a project and approves it, the client gets the usual "pending approval" refusal. Approving an App that has no project is refused with `project_required`. When **Require project** is off, provisioning works as before.
