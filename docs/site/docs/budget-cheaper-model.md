# A Cheaper Model When a Budget Is Used Up (Enterprise)

By default, requests are refused once a budget is used up. You can let them go on with a cheaper model instead, up to a hard limit. People can keep working, and the budget still has an end.

It works for the budgets of Apps, model providers, teams, projects, project members, users and agent types, and for the [spend caps of coding sessions](./coding-agent-session-caps.md).

| Spend | What happens |
|---|---|
| Below the budget | Requests get the model they ask for |
| From the budget to the hard limit | Requests go on with the cheaper model |
| From the hard limit | Requests are refused until the next budget period. For a session cap, the user starts a new session |

## Before you turn it on

**Upgrade your Microgateways first, and use Enterprise builds.** Others can't switch models:

| Microgateway | What happens when a budget is used up |
|---|---|
| Community Edition, any version | **Nothing is refused or switched.** It enforces no budgets or session caps, so requests go on with the model they ask for, also past the hard limit |
| Enterprise Edition before 2.4.0 | Requests are refused, except that budgets of users and agent types, and session caps, are not enforced. Before 2.3, budgets of model providers are not enforced either |

The form names connected Microgateways that can't switch. AI Studio's own gateway can switch for budgets; session caps work on Microgateways only.

**Choose the cheaper model with care.** It must:

- be a model of the same model provider, and allowed there;
- have prices for both output and input tokens, above 0 ([Free models](#free-models));
- **be of the same generation as the models your clients use.** A client writes its requests for the model it asked for. An older model can refuse them as invalid, and coding sessions then stop as if the budget were blocked.

If the model isn't allowed or has no prices, requests are refused.

## Set it up

1. Open the budget: the App, the model provider, the team, the project's **Budget** tab, or **Identity budgets**. A new App, provider or identity budget has to be saved first.
2. For a team or project, choose the setting that blocks requests. With an alert-only budget nothing is refused or switched.
3. Under **When the budget is used up**, choose **Switch to a cheaper model**.
4. Enter the **Cheaper model** and the **Hard limit**. The hard limit must be higher than the budget.
5. Save. Microgateways get the change with the next budget sync, by default within 30 seconds.

For a project member's own budget, use the [API](#api).

## Which model a request gets

- **A request keeps its own model if that is cheaper.** Output prices are compared first, and input prices only if the output prices are the same. A model with a lower output price is kept even if its input price is much higher.
- A model without both prices always counts as more expensive, so it is switched.
- **If several budgets are used up,** the cheapest of their models is used. If one of them refuses, the request is refused.
- A model that the client may not use is refused, not switched.

The response names the model in `X-Tyk-Served-Model`. The analytics record the cheaper model, at its price.

### What can't switch

These requests are refused once the budget is used up:

- requests that don't generate text, such as embeddings, images, audio and batches. Requests that only count tokens can switch;
- Bedrock's and Google's own OpenAI-compatible paths;
- Azure's deployment paths (`/openai/deployments/{name}/...`). Azure's `/openai/v1` can switch.

### Plugins, filters and rate limits

Plugins that run before or during authentication see the model that the client asked for, and are not asked again. Everything after them sees the cheaper model: allowed models, post-auth plugins, filters, rate limits and budgets.

**If such a plugin decides which models may be used,** it doesn't check the cheaper model. Choose one that it would allow, or make the check in a post-auth plugin.

## If the cheaper model refuses the request

If the provider answers that a switched request is invalid (400, 413 or 422), the client gets the refusal of the budget, with status 403. The message names the budget and the cheaper model, says that it can't continue this request and, for a budget, when the next period starts.

**This also happens if the request itself was wrong,** and would have failed with the first model too. To find out, look at the event `budget.downgrade_refused` or the gateway's log: both have the provider's status, error type and error code, but not its message.

An error about the key or the account goes to the client as it is. So does an error inside a stream that has already begun.

## Free models

AI Studio reads a price of 0 as "no price". To use a free model, for example one that you host yourself, set a very small price for **both** output and input tokens, such as 0.01 per million. That is the smallest price the form accepts.

- **The hard limit is then practically never reached.** Requests with this model add almost nothing to the budget.
- If your server reports another model name than the one in the request, only the requested name needs the prices. If the reported name has a price of its own, calls are charged at that one.

## Follow what happens

AI Studio records the switches as [compliance events](./compliance-events.md), of these types:

| Event | Meaning |
|---|---|
| `budget.downgrade` | Requests went on with a cheaper model. Counted per budget and cheaper model. `from_model` is what the last of them asked for |
| `budget.downgrade_refused` | The cheaper model refused requests as invalid. Has `vendor_status`, `vendor_error_type` and `vendor_error_code` |

For a session cap, `session_cap` names the cap, such as `project:7` or `agent_type:codex:autonomous`.

## API

Set `on_exhaustion` in the [settings of the budget](./budgeting.md#budget-settings-in-the-api):

```json
PATCH /api/v1/apps/42/budget-settings

{
  "on_exhaustion": {
    "action": "downgrade",
    "model": "claude-haiku-5-5",
    "hard_limit": 150
  }
}
```

To refuse requests again, send `{"on_exhaustion": {"action": "block"}}`. For a project member's budget, use the path of the member: the one of their App gives 409. This needs `projects` write; being a Lead of the project is not enough.

## See also

- [Budget Control](./budgeting.md)
- [Spend Caps per Coding Session](./coding-agent-session-caps.md)
