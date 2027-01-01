---
section: fixes
group: Gateway
---
- **Coding agents and SDKs show why a budget refused a request** (TAS-115). On the `/llm/...` addresses, the refusal now has the error format of the model provider. The message names the budget and, if it is known, when the next period starts. See [What the client gets](docs/site/docs/budgeting.md#what-the-client-gets).
