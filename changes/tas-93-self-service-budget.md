---
section: security
group: Console and management API
---
- **Portal users can no longer set their own App's budget** (TAS-93, C-M9). An App created in the AI Portal ignores `monthly_budget`, `budget_start_date` and `budget_period` in the request and gets the default budget (its owner's team allocation, `DEFAULT_APP_BUDGET` or no limit) on the default period. Only an administrator sets an App's budget. **Approve credentials** on the Apps list now shows the budget the App will run with before it is approved. See [Budget Control](docs/site/docs/budgeting.md#no-limit-versus-zero).
