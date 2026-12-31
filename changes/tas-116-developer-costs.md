---
section: new
group: Console and management API
---
### What coding agents cost per developer, with seats

The new page **Coding agents > Developer costs** (TAS-116, Enterprise Edition) shows for each person and team what their coding agents cost: calls through your gateways, and what the vendors bill beside that. For Anthropic, ChatGPT workspaces and Grok Build, an administrator enters the price and the number of seats. Anthropic doesn't report who uses a seat, so the cost of Claude seats is shown without a user. For GitHub Copilot, AI Studio can read what GitHub bills and divide it among the users. This is off by default, because the token then needs a broad permission, and it has not yet been compared with real Copilot costs.

For each person you can see what was imported and what was calculated. Costs that belong to no AI Studio user are listed separately. The vendors' costs count against no budget, and currencies are never converted or added together.

The page needs `vendor-usage:read` and `analytics:read`. See [Developer Costs](docs/site/docs/coding-agent-developer-costs.md).
