---
section: upgrade
group: Plugins and marketplace
---
- **Plugins can't publish events under `budget.identity.`, `budget.project.` and `budget.team.` any more** (TAS-113). Only AI Studio raises budget alerts. If a plugin of yours uses one of these prefixes, choose another. Plugins can still subscribe to them. See [Plugin Service API](docs/site/docs/plugins-service-api.md#publish-event).
