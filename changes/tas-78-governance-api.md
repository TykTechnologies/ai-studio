---
section: new
group: Projects
---
### Project governance API

Four read endpoints give the figures for project governance (TAS-78, Enterprise):
- `GET /api/v1/analytics/projects/overview` is the organisation overview. For each project you can read, it gives the budget code, the Workspace, the range's spend, tokens and requests with a daily series, and the current budget period. The period figures are the spend the ceiling check uses, the ceiling, the forecast, the allocations, active and total members, and the `over_budget`, `blocking` and `over_allocated` flags. It also counts the projects that are over budget or blocking, and `pending_pushes`: the projects with an App change that no edge has yet, waiting for an administrator's push (each project's pending-push view lists the Apps). Callers who can read every project also get the spend charged to no project (`unattributed`) and the `total`, where `in_projects` + `unattributed` = `total`. `workspace_id` limits the overview to one Workspace.
- `GET /api/v1/analytics/projects/{id}/overview` is one project's Overview. It has the budget report and the forecast, the cost per active member, and the range's spend split into API and chat. It also has the token mix (prompt, response, cache read and cache write), the daily series stacked by model and by member (the top 5, then "other"), and the members table. Each member row has the member's allocation, period use, range figures and share of the project's spend. The endpoint also gives spend by model and LLM with the average cost per request, and the access snapshot: the assets with their privacy score, how many active members hold them, and since when.
- `GET /api/v1/analytics/projects/{id}/members/{user_id}` is one member's drill-down. It gives their member App's spend, tokens and models over the range, with their allocation and this period's use. A removed member keeps their history.
- `GET /api/v1/analytics/users/{id}/projects` gives a user's spend in each of their projects. Callers who can read every project also get the user's spend outside projects.

How the figures work:
- **Currencies.** Amounts are given by currency and never added across currencies. A period in several currencies shows the split and no forecast.
- **Forecast.** The forecast is the spend so far divided by the elapsed fraction of the period. It is an estimate, and it is shown only after the first 48 hours of the period.
- **Same figure as enforcement.** Period figures come from the same spend tracker as the ceiling check, so the tiles match what enforcement refuses on.
- **Same totals as the exports.** The range figures match the chargeback export's totals for the same range.
- **Date range.** `start_date` and `end_date` are inclusive. The range is at most 366 days, and the default is the last 30 days.
- **Access.** Callers need projects:read in the project's Workspace, or the Lead or Coordinator role on the project. A Lead or Coordinator sees only their own projects. A project, member or user outside what you can read answers 404.
