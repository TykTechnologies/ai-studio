# Budget Control

Tyk AI Studio provides a Budget Control system to help organizations manage and limit spending on Large Language Model (LLM) usage.

## Purpose

The primary goals of the Budget Control system are:

*   **Prevent Overspending:** Set hard limits on costs associated with LLM API calls.
*   **Cost Allocation:** Track and enforce spending limits at different granularities (e.g., per organization, per specific LLM configuration).
*   **Predictability:** Provide better predictability for AI operational costs, month by month, week by week or day by day.

## Scope & Configuration

Budgets are typically configured by administrators and applied at specific levels:

*   **Organization Level:** A global budget limit for all LLM usage within the organization.
*   **LLM Configuration Level:** A specific budget limit tied to a particular LLM setup (e.g., a dedicated budget for a high-cost `gpt-4` configuration).
*   **(Potentially) Application/User Level:** Granular budgets might be assignable to specific applications or user groups (depending on implementation specifics).

**Configuration Parameters:**

*   **Limit Amount:** The maximum monetary value allowed (e.g., $500).
*   **Currency:** The currency the budget is defined in (e.g., USD).
*   **Time Period:** How often the budget renews: monthly (the default), weekly or daily. See [Budget Periods](#budget-periods).
*   **Scope:** Which entity the budget applies to (Organization, specific LLM Configuration ID, etc.).

Administrators configure these budgets via the Tyk AI Studio UI or API.

## No Limit Versus Zero

A budget can be empty or a number, and the two mean different things:

*   **No limit** (empty; `null` in the API): spending is not capped.
*   **$0**: nothing may be spent. Requests are refused with HTTP 403.
*   **Any other amount**: requests are refused once that much has been spent in the current period.

In the UI the budget field is an explicit choice between "No limit" and "Fixed amount". On a new App the first choice is "Default": the App's team's allocation when the team has a budget pool, otherwise the platform default (`DEFAULT_APP_BUDGET`), otherwise no limit.

> **Upgrading from earlier versions:** a budget of 0 used to mean "no limit". When the new version first starts, stored App and LLM budgets of 0 are changed to "no limit" automatically, so nothing starts blocking. Scripts and integrations that send `monthly_budget: 0` to mean "no limit" must send `null` (or leave the field out) instead.

**Self-service Apps.** Only an administrator sets an App's budget. An App a user creates in the AI Portal (`POST /common/apps`) gets the default above (its owner's team allocation, otherwise `DEFAULT_APP_BUDGET`, otherwise no limit) on the default period. From 2.4, `monthly_budget`, `budget_start_date` and `budget_period` in that request are ignored; before 2.4 a portal user could give their own App any budget and period. The admin API is unchanged. On the Apps list, **Approve credentials** opens a confirmation that shows the budget the App will run with, so an administrator sees it before the App can make calls, and the Budget column names each budget's period.

## Budget Periods

App, LLM and team budgets each have a **budget period**: how often the money renews. Set it with the budget, in the UI or as `budget_period` in the API (`"monthly"`, `"weekly"` or `"daily"`). The amount keeps its API name, `monthly_budget`, whatever the period; it is the limit for one period.

| Period | When it renews |
|---|---|
| Monthly (the default; `budget_period` empty) | On the day of the month of the budget start date, at midnight in the server's time zone, or on the 1st when there is no start date. A start date on the 29th to 31st renews on the last day of shorter months. This is unchanged from earlier versions. |
| Weekly | Every seven days at 00:00 **UTC**, from the budget start date's day, or on Mondays (ISO weeks) when there is no start date. |
| Daily | Every day at 00:00 **UTC**. |

Weekly and daily periods are computed in UTC on AI Studio and on every gateway, so they all agree on when a period starts, and the UI shows the same dates.

**Resetting a budget.** **Reset budget** on an App (`POST /api/v1/apps/{id}/reset-budget`) sets its budget start date to the moment of the reset, so the spend before it no longer counts. For a weekly budget the reset day becomes the day its weeks start: a weekly App reset on a Wednesday renews every Wednesday at 00:00 UTC from then on. Gateways count from the moment of the reset, AI Studio's own gateway from 00:00 UTC of the reset day (as for monthly budgets, where it counts from midnight of the reset day in the server's time zone).

**Teams.** A team budget has a period too (Enterprise). An App takes its team's period when it is created in the team, unless the App has a period of its own, in the same way as it takes the team's start date: the period is copied onto the App. Changing a team's period later does not change its existing Apps; set theirs if they should follow.

> **Upgrading:** weekly and daily periods need **AI Studio 2.4 on every replica and 2.4 on every gateway**. Upgrade them all before switching any budget to weekly or daily. Until then, older replicas and gateways enforce those budgets as monthly.

## Enforcement

> **Note:** Budget *enforcement* (blocking requests when limits are exceeded) is an **Enterprise Edition** feature. In Community Edition, budgets are tracked and recorded for reporting purposes, but requests are not blocked when limits are exceeded.

Budget enforcement primarily occurs at the **[Proxy & API Gateway](./proxy.md)**:

Most deployments serve traffic through [Microgateways](./edge-gateways.md); Studio's embedded gateway applies the same rules. On the embedded gateway, a request's cost counts against its App and LLM budgets as soon as the request is recorded, so the next request is checked against it; spend recorded by other Studio instances and by Microgateways is picked up within a few seconds of reaching Studio's database. Only requests running at the same moment can take an App over its budget.

1.  **Request Received:** The Proxy receives a request destined for an LLM.
2.  **Cost Estimation:** Before forwarding the request, the Proxy might estimate the potential maximum cost (or rely on post-request cost calculation).
3.  **Budget Check:** The Proxy checks the current spending against all applicable budgets (e.g., the specific LLM config budget AND the overall organization budget) for the current time period.
4.  **Allow or Deny (Enterprise Edition):**
    *   If the current spending plus the estimated/actual cost of the request does *not* exceed the limit(s), the request is allowed to proceed.
    *   If the request *would* cause a budget limit to be exceeded, the request is refused with HTTP 403. The error says which budget is used up ([What the client gets](#what-the-client-gets)).

In the Enterprise Edition you can also let requests go on with a [cheaper model](./budget-cheaper-model.md) up to a hard limit, and stop single coding sessions that run away with a [spend cap per session](./coding-agent-session-caps.md).

### What the client gets

| Status | Code (OpenAI's format only) | Why |
|---|---|---|
| 403 | `budget_exceeded` | The budget is used up |
| 403 | `app_inactive` | The App has been deactivated |
| 503 | `budget_check_unavailable` | The gateway could not read the budget. Retry shortly |

The message of a used-up budget names the budget and, if the gateway knows it, when the next period starts:

```
Budget limit exceeded: app weekly budget: current=5.00, estimated=0.00, limit=5.00. The next budget period starts 2027-01-04 00:00 UTC
```

The text after `Budget limit exceeded` differs between budgets, and between AI Studio and Microgateways. Don't parse it.

The error has the format of the API that the client calls, so that SDKs and coding agents show the reason. On `/ai/...` and `/v1/...` that is OpenAI's, and on `/anthropic/...` Anthropic's. On the `/llm/...` addresses, it depends on the model provider:

| Model provider | Body |
|---|---|
| OpenAI, Ollama and all others not listed here | `status`, `message`, and `error` with `message`, `type` (`permission_error` for a 403) and `code` |
| Anthropic | `type: "error"`, `status`, and `error` with `type` (`permission_error`, or `api_error` for a 503) and `message`. No code |
| Google AI, Vertex AI | `status`, `message`, and `error` with `code` (the HTTP status), `message` and `status` (`PERMISSION_DENIED` or `UNAVAILABLE`) |
| Amazon Bedrock | `status`, `message`, and for a used-up budget `error` as text. Otherwise there is no `error`. The header `X-Amzn-ErrorType` is `AccessDeniedException` or `ServiceUnavailableException` |

For example, from an OpenAI provider's address under `/llm/rest/`:

```json
{
  "status": 403,
  "message": "Budget limit exceeded",
  "error": {
    "message": "Budget limit exceeded: app monthly budget is 0",
    "type": "permission_error",
    "code": "budget_exceeded"
  }
}
```

There is no `Retry-After` header. Coding agents may retry before they show the message:

- **Codex** (0.180.0) retries for about 7 seconds.
- **Claude Code** (2.1.358) retries for about 3 minutes after a 503. After a 403, it depends on how it gets its token:
  - With the [gateway sign-in](./coding-agent-sign-in.md), it shows the message after about 3 seconds.
  - With the `tyk-ai token` helper, for example [in CI or on a server](./coding-agent-policies.md#use-a-token-helper-instead), it repeats the request and shows the message only after about 4 minutes. Allow for that in the time limit of a CI job.
  - With a token in `ANTHROPIC_AUTH_TOKEN`, it can try other models first.

### Streams cut short

A streamed response's usage normally arrives in the vendor's last event. When the gateway stops reading a stream before that event, because a response filter blocked it, the vendor broke off the connection or closed it before the stream's end event, or the client hung up, the vendor has still billed what it generated. From 2.4 such a stream is charged anyway:

*   The events that arrived whole are read as a complete stream would be, so a usage event that did arrive is used as is.
*   When no usage arrived, the tokens are estimated: the prompt's from the request's text (inline images, audio and files are left out) and the completion's from the text streamed so far, with the `cl100k_base` tokenizer (about four bytes per token if the tokenizer cannot be loaded). Estimated usage is charged at list price.
*   The gateway never keeps reading from the vendor to wait for the usage event.

A stream counts as ended only once the vendor sent the event that ends it: `[DONE]` or a `finish_reason` (OpenAI chat), `transcript.text.done`, `image_generation.completed` or `image_edit.completed` (OpenAI transcription and image streams), `message_stop` (Anthropic), `response.completed`, `response.incomplete` or `response.failed` (Responses), a candidate's `finishReason` (Gemini), `"done": true` (Ollama), `messageStop` or `metadata` (Bedrock Converse), or an error event. A stream the vendor closes cleanly before that event is charged as one broken off: it is logged with status 502 and never cached. An Anthropic stream's completion count comes only from `message_delta`: the `output_tokens` in `message_start` is a placeholder, so a stream cut before `message_delta` has its completion estimated.

A stream that did end but whose vendor reported no usage is charged from the same estimate. An OpenAI stream sends its usage only when the client asks for it with `stream_options.include_usage`, so a client that leaves it out would otherwise stream at no cost.

Each estimate is counted in the `aistudio_llm_estimated_usage_total` metric, labelled with the vendor and the reason (`blocked`, `upstream_error`, `timeout`, `client_gone`, `too_large` or `no_usage`). See [Observability](./observability.md#governance-metrics). Before 2.4 these streams were recorded without usage, so they cost nothing against a budget.

### Large answers and early disconnects

From 2.4 these rules decide what a call costs when its answer is large or the client does not wait for the end:

*   **A JSON answer within the [size limit](./proxy.md#large-answers)** is charged from the vendor's usage once it has arrived whole, whether or not the client then takes it. If the client disconnects before that, it has received nothing. The call is then usually not charged, although the vendor may still bill it. The exception is a chat or completions call on `/ai/`, `/v1` or `/anthropic/` to a vendor other than Bedrock: it is charged from an estimate if the vendor had started to answer.
*   **An answer that goes out as it arrives** (a stream, audio, or a JSON answer over the size limit) is charged from the vendor's usage if it had arrived whole. If the client disconnects before that, the charge may be an estimate, as for [streams cut short](#streams-cut-short).
*   **An answer refused with `response_too_large`** is charged from the vendor's usage, or from an estimate if the gateway could not read it.
*   **A stream is charged as a stream on every route**, except Hugging Face, whose answers are counted whole. This includes Bedrock's `converse-stream` and `invoke-with-response-stream` on `/llm/rest/`. If a response plugin changes the stream, the charge still comes from what the vendor sent.

An estimate can't include hidden reasoning, images or audio, so it can differ from the vendor's bill.

### Concurrent requests can overshoot

A request is checked against the budget when it arrives, and its cost is counted when it ends. Requests that run at the same moment are all checked against the spend before any of them, so together they can take an App or LLM over its budget by up to their combined cost; across several gateways, also by what was spent since the last [budget pulse](#distributed-budget-control-multi-gateway). AI Studio does not reserve budget for a request in flight. To bound the overshoot on Microgateways, add a `concurrent` [rate limit](./rate-limiting.md) rule to the LLM: with at most N requests in flight, the overshoot is at most the cost of N requests. (AI Studio's embedded gateway does not apply rate limit rules.)

### Models without a price

A request is charged from the [model prices](./llm-management.md#model-pricing). A model with no price is recorded at zero cost, so its usage never counts toward a budget. From 2.4 every such exchange is counted in `aistudio_llm_unpriced_usage_total` (labelled with the vendor and the LLM's name), and the first time a model with no price is used on an LLM or App that has a budget, AI Studio sends the administrators one notification naming the LLM and the model, with a link to **Model Prices**. It is sent once per LLM and model, across replicas and restarts. The notification is raised by AI Studio's own gateway; a Microgateway counts the metric only, so watch the metric for edge traffic.

## Alerts

Budget alerts need the Enterprise Edition. AI Studio sends an alert when spend reaches 80% and 100% of a budget, once per threshold and budget period. If you change the amount, the new one can alert again. Alerts go to administrators, and also to the owner of an App, and to the Leads and Coordinators of a project.

You can choose the percentages for each budget, under **Send alerts at (%)**:

- Enter whole percentages from 1 to 100, separated by commas, at most 10. Empty means 80 and 100.
- **Without 100, no alert says that the budget is used up.**
- The field is in the forms of Apps, model providers, teams, projects and [identity budgets](#budgets-per-user-and-per-agent-type-enterprise), once the budget is saved. For a project member, use the [API](#budget-settings-in-the-api).

Alerts on team, project and identity budgets are also events for [webhooks](./webhooks.md).

**Limits of the alerts on identity budgets:**

- **Spend that arrives late raises no alert.** If a Microgateway reports spend after the budget period has ended, the alert for that period isn't sent any more. This matters most for daily budgets with a Microgateway that was offline.
- **The event can repeat.** If no administrator receives notifications, a restart of AI Studio can raise the event for the same threshold again.

### Budget settings in the API

Each budget has settings beside its amount and period (Enterprise). `GET` needs the permission to read the budget's object, and `PATCH` the one to change its budget.

| Budget of | Path under `/api/v1` |
|---|---|
| An App, a model provider or a team | `/apps/{id}/budget-settings`, `/llms/{id}/budget-settings`, `/groups/{id}/budget-settings` |
| A project | `/projects/{id}/budget-settings` |
| A project member | `/projects/{id}/members/{user_id}/budget-settings`. A Lead of the project can set its alerts |
| An agent in a project | `/projects/{id}/members/agents/{app_id}/budget-settings` |
| A user or an agent type | `/identity-budget-settings/user/{id}`, `/identity-budget-settings/agent_type/{id}` |

```json
PATCH /api/v1/apps/42/budget-settings

{ "alert_thresholds": [50, 90, 100] }
```

- **`alert_thresholds`** are the percentages for alerts. An empty list returns to the default.
- **`on_exhaustion`** is an object that says what happens once the budget is used up. Its `action` is `block` to refuse requests, or `downgrade` to go on with a cheaper model. `downgrade` also needs `model` and `hard_limit`: see the [example](./budget-cheaper-model.md#api).
- **`mode`** is `enforce`, or `log_only` to let requests over the budget go on and only count them. Team and project budgets have no `mode`: they have an enforcement setting of their own.

**Not every installation can use `log_only` and `downgrade`.** If AI Studio can't, `PATCH` answers 409. To check first, look at `mode_available` and `downgrade_available` in the answer to `GET`.

**Enterprise Microgateways from before 2.4** don't know `log_only`. For the budget of an App, a model provider or a project member, they go on refusing requests until they get their configuration again, so [push it](./edge-gateways.md#pushing-configuration) after the change. The same goes for the way back: after you switch to `enforce`, they let requests over the budget go on until then. They don't count the requests that were over the budget. `some_edges_without_log_only_budgets` says whether one is connected. It is left out if `mode_available` is `false` or AI Studio could not check it, so a missing value doesn't mean `false`. For `downgrade`, see [Before you turn it on](./budget-cheaper-model.md#before-you-turn-it-on).

`PATCH` keeps the settings that you don't send, but replaces `on_exhaustion` as a whole. `applied: false` in an answer means that AI Studio stores the settings but doesn't use them.

## Distributed Budget Control (Multi-Gateway)

When running multiple Microgateways in a hub-and-spoke architecture, budget tracking faces a split-brain challenge — each gateway only has local visibility into its own spend. Tyk AI Studio solves this with a **budget pulse** mechanism:

1. **Analytics batching:** All Microgateways send analytics records (including cost data) back to AI Studio in regular batches. This gives AI Studio a **complete view** of token spend across the entire estate.

2. **Budget pulse:** AI Studio periodically sends a budget pulse to each gateway containing the **total spend** for each access token across all gateways.

3. **Local update:** Each gateway updates its local spend counter if Studio's reported number is higher than what it has locally.

4. **Blocks:** the same pulse lists the Apps every gateway must refuse regardless of its local numbers: Apps with a budget of $0, and Apps whose [team](#team-budgets-enterprise) has spent a blocking team budget. Gateways keep this list across restarts.

5. **LLM budgets (Enterprise):** the pulse also carries the total spend of every LLM with a budget, in that LLM's own budget period, and the LLMs every gateway must refuse: those with a budget of $0 and those whose budget is spent. A gateway refuses a request to an LLM whose budget is spent (spend at or over the budget) (by AI Studio's figure, or by its own spend since that figure if higher) with the same 403 as an App budget refusal, for example `Budget limit exceeded: LLM monthly budget exceeded: current=0.010992, estimated=0.00, limit=0.0005`. A change to an LLM's budget in AI Studio (raised, lowered, set to $0 or removed) reaches the gateways with the next pulse, without a configuration push. Gateways keep the list of refused LLMs across restarts. From 2.4 a restarted gateway also counts on from the spend it has stored (see [After a gateway restart](#after-a-gateway-restart)); a 2.3 gateway re-learns the spend of LLMs still under budget at the next pulse (30 seconds by default). LLM budgets on gateways are Enterprise only, as on AI Studio; Community Edition is unchanged. AI Studio and the gateways must both be on 2.3: an older AI Studio sends no LLM budgets, and the gateway then enforces only what it has learned before. Before its first pulse, a gateway uses the LLM's budget period from its configuration.

6. **Alerts:** each pulse also has AI Studio check the Apps whose spend moved at the gateways against their App, LLM and team budgets, so their [alerts](#alerts) fire for gateway traffic too.

This provides **eventually-accurate** budget control. There may be a slight overrun window under very high concurrent load across multiple gateways, but the system converges quickly and prevents sustained overspending.

> **Note:** Budget *enforcement* (blocking requests at the limit) is an Enterprise Edition feature. In Community Edition, budgets are tracked and visible in dashboards but requests are not blocked.

### After a gateway restart

From 2.4 a Microgateway stores the spend of LLM budgets, and of the [budgets per user and per agent type](#budgets-per-user-and-per-agent-type-enterprise), in its own database, as it already does for Apps. After a restart it counts on from there. This needs a database that survives the restart.

**If AI Studio can't be reached at the restart,** a Microgateway exits by default. With [`EDGE_START_FROM_LAST_KNOWN_GOOD=true`](./edge-gateways.md#starting-without-a-control-plane) it can start and count on, unless it has been without AI Studio for more than 72 hours (the default limit). To also accept App keys then, it needs [full credential sync](./edge-gateways.md#full-credential-sync-enterprise) (`EDGE_CREDENTIAL_SYNC=full`, Enterprise), which works for 24 hours by default. Without it, requests get a 503 until AI Studio is back.

*   **What can be missing:** when the process is killed, the spend since its last write is lost. Writes follow each other within a fraction of a second while there is traffic. A normal shutdown writes everything.
*   **When the stored spend can't be read at the start:** the blocks and limits the gateway has stored still hold, and it counts from zero until the read works or the next budget pulse arrives. It tries again every 5 seconds. If the stored blocks and limits can't be read either, they aren't enforced until they can be read or the next pulse arrives.
*   **When the database refuses to store the spend:** the spend still counts, and the gateway keeps trying to store it.
*   **Gateways that share a database** each count on from the highest spend any of them has stored for the period.

## Team Budgets (Enterprise)

Budgets can also be set per **team**. A team budget is both:

*   **A ceiling:** the most all of the team's Apps may spend together in a budget period (a month unless the team's budget has a weekly or daily [period](#budget-periods)). It can alert only, or also block the team's Apps once it is reached.
*   **An allocation pool:** when an App is created for a member of the team, it gets a default allocation from the pool, capped at what is left. When the pool is empty, the App gets nothing and its requests are refused until an administrator allocates to it. Deleting an App returns its allocation to the pool; the money it already spent this period still counts towards the team.

**Which team an App belongs to.** Users can belong to several teams, so each App is attributed to one team when it is created:

1.  the owner's **budget team**, if one is set on the user and they are still a member;
2.  otherwise their first team other than Default;
3.  otherwise the **Default** team.

Administrators can choose another team on the App form.

**Switching it on.** Team budgets are off until an administrator turns on the **Team budgets** switch on the Teams page. When it is on:

*   the Default team starts with an empty pool (a budget of 0), so Apps that fall through to it get nothing until it is given a budget;
*   Apps created before the switch keep their own budgets;
*   a team without a budget is not affected.

**Seeing what a team costs.** Every team's spend is reported whether or not it has a budget:

*   the **Team Costs** table on the dashboard covers the selected date range;
*   each team's page shows its budget, spend, allocations and the per-App breakdown for the current period.

**Overshoot.** Administrators are notified at 80% and 100% of a team's budget, or at [thresholds of your own](#alerts). The same thresholds publish `budget.team.threshold` events, which can be sent to [webhooks](./webhooks.md), and are recorded in the audit trail. The team page also warns when the App allocations add up to more than the team budget.

Edge gateways receive the list of Apps their team blocks with each budget pulse, so a team block reaches the edges within one sync interval (30 seconds by default).

## Project Budgets (Enterprise)

A [project](./projects-admin.md) has its own budget: a **ceiling** on what all the project's Apps spend together in a period, which can alert only or block, and a **member allocation** that becomes each member App's budget. Allocations may add up to more than the ceiling, with a warning. Project ceilings and team budgets apply independently. See [Budgets and allocations](./projects-admin.md#budgets-and-allocations).

## Budgets per User and per Agent Type (Enterprise)

On the **Identity budgets** page, an administrator can limit what one signed-in user spends across all Apps and projects, and what the agents of one type spend. A budget is an amount per day, week or month; 0 refuses everything. Once it is spent, Microgateways refuse the requests with HTTP 403 until the next period.

**An agent type's budget limits signed-in and registered agents. It is not a limit on everything a tool spends.** The type counts only when it is verified: from a [registered agent](./agent-identity.md#agents) or a [sign-in token](./coding-agent-sign-in.md).

| Request | User's budget | Agent type's budget |
|---|---|---|
| A coding agent signed in to AI Studio, through a hub-managed Microgateway | Counts | Counts |
| A registered agent acting for itself, with its own key, a token or a SPIFFE ID, through a hub-managed Microgateway | Does not count: it names no user | Counts |
| A token from your identity provider with which a person uses their own access, or an agent acts for them, through a hub-managed Microgateway | Counts for the AI Studio user it belongs to | Counts if its client or agent is a registered agent |
| A token from your identity provider through a client bound to an App that is not an agent, with no agent acting | Does not count: it counts for the App only | Does not count |
| A coding agent with a personal key | Counts for the key's owner | Does not count |
| A coding agent with a project member's key | Counts for that member | Does not count |
| A coding agent with the key of another App that is not an agent | Does not count | Does not count |
| Through AI Studio's own gateway | Counts with a personal key or a project member's key, but is not refused | Does not count |
| Chat in AI Studio | Does not count | Does not count |

A request that does not count is not refused by that budget either. A request counts towards a user's budget only if its analytics record names the verified user. A record without one is not assigned to a user later.

**To limit a coding agent that uses such a key,** set the budget of its App. A personal key and a project key spend their owner's [allocation in the project](#project-budgets-enterprise), and count towards that user's own budget too. A Microgateway's refusal says which one is spent: `user monthly budget exceeded` (or weekly, or daily) for the user's budget, `project allocation exceeded` for the allocation.

As with other budgets, requests that run at the same time can pass the limit, and what other gateways spend counts only after the next [budget pulse](#distributed-budget-control-multi-gateway). Microgateways from before AI Studio 2.4 don't enforce these budgets. The page warns when one is connected. Administrators get [alerts](#alerts). If the spend of a period is in more than one currency, it cannot be compared with the budget, and requests are refused until the next period.

You need `users` permissions for the budgets of users, and `agent-types` permissions for those of agent types. The API is `/api/v1/identity-budgets`.

## Integration with Other Systems

*   **[Analytics & Monitoring](./analytics.md):** The Analytics system provides the cost data used to track spending against budgets. The current spent amount for a budget period is derived from aggregated analytics data.
*   **[Model Pricing](./llm-management.md#model-pricing):** The pricing definitions are essential for the Analytics system to calculate costs accurately, which in turn feeds the Budget Control system.
*   **[Notification System](./notifications.md):** Budgets trigger notifications when spending reaches defined thresholds. See [Alerts](#alerts).
*   **[Spend Anomaly Detection](./spend-anomalies.md):** Budgets alert against a fixed limit; anomaly detection alerts when spend runs well above its own usual level, including for Apps with no budget.

## Benefits

*   **Financial Control:** Prevents unexpected high bills from LLM usage.
*   **Resource Management:** Ensures fair distribution of AI resources according to allocated budgets.
*   **Accountability:** Tracks spending against specific configurations or organizational units.

Budget Control is a critical feature for organizations looking to adopt AI technologies responsibly and manage their operational costs effectively.
