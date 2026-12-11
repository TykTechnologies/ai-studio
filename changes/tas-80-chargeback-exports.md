---
section: new
group: Projects
---
### Chargeback exports per budget code

Two CSV exports for finance, available in the Enterprise edition (TAS-80):
- `GET /api/v1/analytics/projects/export/chargeback` sums the spend charged to projects per period and budget code. The period is a month (the default), a week or a day (`period`). `by=member` splits each row per member.
- `GET /api/v1/analytics/projects/export/records` streams one row per spend record. Each row has the record id, the gateway request id, the time, the budget code as recorded, the project, the member, the App, the LLM, the model, tokens, cost, currency, the interaction (`api` or `chat`) and the source (`studio` or `edge`).

How the exports work:
- **Budget codes.** Rows use the budget code recorded with the spend, so a renamed code keeps its earlier rows under the old code.
- **Costs and currency.** Costs have 8 decimals. Each row has a currency column, and currencies are never added together.
- **Date range.** `start_date` and `end_date` are both inclusive, and the range is at most 366 days. With no dates, the exports cover the last 30 days. With only `end_date`, they cover the 30 days up to it.
- **Projects.** `project_id` limits an export to one project. Callers get the projects they can read: projects:read in their Workspace, or the Lead or Coordinator role on the project.
- **Spreadsheet safety.** Cells that a spreadsheet would read as formulas are neutralized.
