---
section: new
group: Projects
---
### Governance views for projects in the admin UI

The admin UI shows who spent what across projects (TAS-78, Enterprise):
- **Projects page.** An overview above the list shows spend in projects against unattributed spend (unattributed spend for callers who can read every project), and how many projects are over budget or blocking. One row per project shows its current budget period (spend against the ceiling, a forecast to the period's end, allocated), active members, the range's spend, tokens and requests, a 30-day spend line and flags. The chargeback and record CSV exports are below.
- **Project page.** A new **Overview** tab shows the period's figures, spend over time stacked by model or by member, the token mix, API against chat spend, a members table that highlights members near (80%) or over their allocation, spend by model and the project's assets. Selecting a member opens their spend, tokens and models in the project.
- **User page.** A **Projects** section shows the user's spend in each of their projects for a date range of up to 366 days; spend outside projects is shown to callers who can read every project.

Amounts are shown per currency and never added together; a range that mixes currencies shows the split and a warning. Project Leads and Coordinators see the projects they hold a role on.
