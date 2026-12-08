---
section: new
group: Projects
---
### Personal keys for members of several projects

A member of two or more projects can hold one personal key instead of a key per project (TAS-79, Enterprise). Administrators turn personal keys on in the project settings (`personal_keys_enabled` on `PUT /api/v1/project-settings`). A user is eligible while the setting is on and they are an active member of at least two active projects. In the portal, an eligible user creates, rotates and revokes their personal key, and picks a default project from their projects. A request with the key names its project in the `X-Tyk-Project` header (the project's budget code). Without the header, it goes to the default project. Either way it runs as the user's member App for that project, with that project's assets and budget.

The key follows eligibility. It is suspended, and refused like a revoked key, when the setting is turned off or the user's active memberships drop below two. It works again by itself when both hold again. A default project the user leaves is cleared. Personal keys are not managed through the credentials API, which answers 409 `managed_by_project` for them.

In the API, for the user: `GET`, `POST` and `DELETE /common/personal-key`, `POST /common/personal-key/rotate` and `PUT /common/personal-key/default-project`. An ineligible user gets 403, and the Community Edition answers 402.
