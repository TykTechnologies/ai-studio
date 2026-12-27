---
section: new
group: Console and management API
---
### Names that were not verified are marked

Proxy logs, agent sessions and spend anomalies now say when the user a call was made for was not verified, for example "(declared, not verified)" (TAS-119). A session or an anomaly shows "(verification not recorded)" when AI Studio doesn't know, for example for data from before the upgrade. A proxy log entry that doesn't record this has no mark. Proxy logs also show the acting agent and the agent type under separate labels. JSON exports of sessions have the new field `on_behalf_of_verification`, and `cost.anomaly` events have `verification` on contributors of the dimension `on_behalf_of`.

Agent sessions also mark names that only the client declared: the end user, and agent names in the list, the session page and the Markdown export. The list shows the acting agent first, with the declared names below it. The session API and JSON exports have the new field `end_user_verification`.

See [Sessions](docs/site/docs/agent-tracing.md#sessions).
