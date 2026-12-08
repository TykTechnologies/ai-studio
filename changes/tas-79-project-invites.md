---
section: new
group: Projects
---
### Project invites

Administrators can invite people to a project, either a Studio user or an email address (TAS-79, Enterprise). A user gets an in-app notification; an email address gets an invite email with a link to Studio. Invites expire after 14 days. **Resend** sends the invite again and restarts the 14 days, and **Revoke** withdraws it. An invite to an email address reaches the account that signs in with that address, at first SSO sign-in or when an administrator creates the account. The address must be verified, and the account must be enabled and not a service account. Invitees see their open invites in the portal and can decline them; the project's Leads and Coordinators are notified when someone declines. An invite that has expired or been closed answers 409 with the reason. In the API: `GET`/`POST /api/v1/projects/{id}/invites`, `POST /api/v1/project-invites/{id}/resend`, `DELETE /api/v1/project-invites/{id}`, and for the invitee `GET /common/project-invites` and `POST /common/project-invites/{id}/decline`. The Community Edition answers 402.
