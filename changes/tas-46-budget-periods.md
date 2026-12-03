---
section: new
group: Budgets
---
### Weekly and daily budgets

App, LLM and team budgets can now renew every week or every day, not only every month (TAS-46). Set the **budget period** next to the budget in the admin UI, or `budget_period` (`monthly`, `weekly` or `daily`) in the API; the amount keeps its API name, `monthly_budget`, and is the limit for one period. Weekly budgets renew every seven days at 00:00 UTC from the budget start date's day, or on Mondays when there is none; daily budgets at 00:00 UTC. Monthly budgets, and every budget with no period set, work exactly as before. AI Studio and edge gateways enforce the same periods, and the UI shows the period and its dates. **Reset budget** moves a weekly budget's renewal day to the day of the reset. An App takes its team's period when it is created in the team, unless it has its own. Budget refusals (403) name a weekly or daily period, for example `app weekly budget exceeded`; monthly ones read as before. Budget alert emails (80% and 100%) name the period too, for example "reached 80% of its weekly budget", and an alert fires again each week or day. On edges, `mgw app` and `mgw llm` take `--period`. See [Budget Periods](docs/site/docs/budgeting.md#budget-periods).
