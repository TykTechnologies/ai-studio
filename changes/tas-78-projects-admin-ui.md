---
section: new
group: Projects
---
### Projects in the admin UI

The admin UI has a **Projects** page (TAS-78, Enterprise) in the Workspace menu. It lists the Workspace's projects with search and a status filter. Community Edition shows an Enterprise notice instead. Project Leads and Coordinators see the entry and their own projects without holding the `projects` read permission.

**New project** opens a wizard in four steps:
- **Details:** name, budget code, Leads and Coordinators.
- **Assets:** privacy conflicts are checked live through the impact preview.
- **Budget**
- **Invite:** invites by user or by email address.

A project page has four tabs:
- **Details**
- **Assets:** edit the project's set. **Review change** shows how many member Apps the change updates and which edge gateways will show it as Pending. After **Apply**, a banner links to the pending push. Administrators and Leads can edit (a Lead picks only from assets they are entitled to themselves); Coordinators read.
- **Activity:** the project's audit records.
- **Settings:** rename, budget code, Leads and Coordinators, archive and unarchive, delete.

On the Apps pages, a member App shows that its project manages it, with a link, and its name, owner, Workspace, assets and budget are read-only. An ordinary App has a **Charge to project** field for users with `apps:publish` and `projects:read` in its Workspace, and App details show the project an App is charged to.
