---
section: new
group: Console and management API
---
### Spend anomalies show the project and the agent type

After the top 3 contributors, a spend anomaly now shows the project and the agent type that grew the most (TAS-107). The admin list filters by both (`project_id` and `agent_type_id` in the API). Anomalies from before the upgrade don't have these contributors, but the project filter also finds those of the project's Apps. The `cost.anomaly` events do not include these two contributors.

See [Contributors and drivers](docs/site/docs/spend-anomalies.md#contributors-and-drivers).
