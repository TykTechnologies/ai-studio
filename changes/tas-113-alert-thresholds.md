---
section: new
group: Console and management API
---
### Choose when a budget alerts

Each budget can have its own alert percentages instead of 80 and 100 (TAS-113, Enterprise). Set them under **Send alerts at (%)** next to the budget. Budgets per user and per agent type now alert as well, by notification and with the webhook event `budget.identity.threshold`. See [Alerts](docs/site/docs/budgeting.md#alerts).
