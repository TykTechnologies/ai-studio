---
section: new
group: Console and management API
---
### Spend anomaly detection

AI Studio now flags spend that runs well above a scope's usual level, before a budget is reached and for scopes with no budget at all (TAS-64). Every App, LLM and the organization as a whole is checked, and Teams too in the Enterprise Edition with a valid license. Each scope's hourly and daily spend is compared with the same hour or weekday over the previous four weeks, and an anomaly is raised only when spend is at least double the usual level, statistically unusual at the chosen sensitivity (low, medium or high), and above a minimum amount that scales with the organization's spend. An early signal projects the day in progress every 15 minutes, and a new scope that spends the daily minimum within its first 24 hours is flagged once. Each anomaly names its driver (more requests, larger requests or a pricier model mix) and its top three contributors, such as the model, App or user. Detection is on by default: an administrator can switch it off in its settings, and `SPEND_ANOMALIES_ENABLED=false` switches the whole feature off. See [Spend Anomaly Detection](docs/site/docs/spend-anomalies.md).
