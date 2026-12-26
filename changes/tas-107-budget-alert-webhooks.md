---
section: fixes
group: Console and management API
---
- **Webhooks say what a budget alert is about** (TAS-107). The `standard`, `slack` and `minimal` presets now name the team or project, the threshold, what was spent and the limit for `budget.team.*` and `budget.project.*` events, and the member for an allocation. Before, their object was empty. A webhook for `*` or `budget.*` no longer gets the internal `budget.sync` event. See [Webhooks](docs/site/docs/webhooks.md#payloads).
