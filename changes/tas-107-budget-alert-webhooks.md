---
section: fixes
group: Console and management API
---
- **Webhooks say what a budget alert is about** (TAS-107). The `standard`, `slack` and `minimal` presets now name the team or project, the threshold, what was spent and the limit for `budget.team.*` and `budget.project.*` events, and the member for an allocation. For an over-allocation they give the sum of the allocations and the budget. The team budget events of 2.3 (`budget.team.threshold` and `budget.team.over_allocated`) had an empty object type, action, object ID and object in these presets. These fields now carry the team and the event's figures, and `minimal` has a new `budget` field. Fields that already had a value are unchanged. See [Webhooks](docs/site/docs/webhooks.md#payloads).
- **`budget.sync` no longer reaches webhooks** (TAS-107). AI Studio sends this internal event to its Microgateways. In 2.3, webhooks subscribed to `*` or `budget.*` received it too.
