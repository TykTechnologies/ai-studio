# Webhooks

:::note Enterprise Edition
Webhooks are an Enterprise Edition feature. In Community Edition the
Governance → Webhooks page shows what the feature offers and the API answers
`403`.
:::

Webhooks push AI Studio events to your own systems: a SIEM, a ticketing tool,
a Slack channel or any HTTPS endpoint you run. Every change made through AI
Studio (LLM, app, user, group, tool, datasource, filter, plugin, model price
and model router create/update/delete, app approvals, and events published by
enterprise plugins such as the asset catalog) is delivered as a signed JSON
document with retries, a dead-letter queue and a full delivery log.

## How approval works

Sending platform data to an arbitrary URL is an exfiltration risk, so a
webhook target goes through an approval step:

1. An administrator creates a target: name, URL, topic filters, payload
   template and optional custom headers (for example an `Authorization`
   value the receiver expects). The signing secret is shown once.
2. The target is **pending**. Nothing is sent. Administrators are notified.
3. Another administrator reviews the URL and approves it. The administrator
   who submitted the target (its creator, or whoever made the edit that sent
   it back to pending) cannot approve it; on an installation with a
   single administrator, set `WEBHOOKS_REQUIRE_DIFFERENT_APPROVER=false` to
   allow it (before 2.4 this was the default). The Webhooks page disables
   Approve for that administrator and says why, and the API shows who submitted a target
   as `submitted_by_user_id`. Header values are stored encrypted and never displayed, only their
   names.

   The URL is shown with its credentials hidden, because a chat webhook URL
   is itself the credential: anyone who has it can post to the channel. The
   target list, the Approve dialog, the edit form, the Deliveries log and
   the API all show the scheme and host but replace the secret part with
   `***`. That covers the path of Slack, Discord, Teams, Google Chat and
   Zapier hooks, any query value, and any token-like path segment. To keep
   the URL when you edit a target, leave the field as it is. To change it,
   enter the whole new URL.
4. Deliveries start. Changing the URL, the headers or the template (preset
   or custom body) of an approved target sends it back to pending, and so do
   topic filters that match more than before (adding a filter, or `*`);
   narrowing the topics or renaming the target does not. Revoking stops it
   and cancels queued deliveries.

Every one of these steps is recorded in the [audit trail](audit-trail.md).
With role-based access control, approving, revoking, testing and replaying
need the `webhooks:execute` permission; viewing the log needs
`webhooks:read`.

## URL policy

Targets on internal networks (loopback, private ranges, link-local and cloud
metadata addresses, `localhost`, `.local`, `.internal`) are rejected unless
`WEBHOOKS_ALLOW_INTERNAL_TARGETS=true`. You can restrict targets to an allow
list (`WEBHOOKS_ALLOWED_HOSTS=hooks.example.com,.partner.example.org`) or
block hosts (`WEBHOOKS_DENIED_HOSTS`). The check runs when a target is
created, edited, approved and again before every send, and the connection is
checked against the resolved IP address, so a hostname later pointed at an
internal address is still blocked. Redirects are never followed.

## Topics

Targets subscribe with glob patterns:

| Pattern | Matches |
|---|---|
| `system.llm.*` | `system.llm.created`, `system.llm.updated`, `system.llm.deleted` |
| `system.*.deleted` | every deletion |
| `*` | everything, except AI Studio's internal events |
| `asset_catalog.*` | topics published by the asset catalog plugin |
| `guardrail.alert.*` | every [guardrail alert](./guardrails.md#alerts-log-and-raise-event) (`guardrail.alert.<name>`) |
| `guardrail.outcome.*` | every [guardrail outcome event](./guardrails.md#outcome-events-blocked-quarantined-softened-by-the-judge): `guardrail.outcome.blocked`, `.quarantined` and `.judge_softened` |
| `cost.anomaly.*` | every [spend anomaly event](./spend-anomaly-events.md): `cost.anomaly.opened`, `.escalated`, `.status_changed` and `.resolved` |
| `agent.governance.*` | every event of coding-agent governance, such as `agent.governance.integrity_alert.opened`: a tool definition or instruction file [needs an administrator's look](./coding-agent-integrity-alerts.md), and `agent.governance.bypass_finding.opened`: somebody seems to use a coding agent [without the gateway or its policy](./coding-agent-bypass-findings.md) |
| `budget.team.*` | every team budget alert: `budget.team.threshold` and `.over_allocated` |
| `budget.project.*` | every project budget alert: `budget.project.threshold`, `.member_threshold` and `.over_allocated` |
| `budget.identity.*` | every alert on the [budget of a user or agent type](./budgeting.md#budgets-per-user-and-per-agent-type-enterprise): `budget.identity.threshold` |

The target editor lists the platform's system topics, the guardrail alert
topics configured on filters and exceptions, the guardrail outcome topics,
the spend anomaly topics, the budget alert topics, and every topic seen on the bus
in the last 30 days. A guardrail's **Create a webhook for this event** link
opens a new target already subscribed to its alert.

A guardrail alert arrives as an event with object type `guardrail_alert`,
action `raised` and the compliance event's id as its object id, so every
preset renders it. Its object carries `name` and `alert` (the alert's name),
`topic`, `filter_id`,
`filter_name`, `app_id`, `app_name`, `detector`, `kinds`, `roles`,
`tool_names`, `max_score`, `action`, `exception_id` (when an exception raised
it), `request_id`, `compliance_event_id`, `timestamp`, `link` and `url`; `excerpts`
only when the filter's alert opts in. Alerts for traffic through edge
gateways are raised when the edge's analytics pulse arrives. Only AI Studio raises
`guardrail.alert.*`: plugins cannot publish those topics.

A guardrail outcome event arrives with object type `guardrail`, the outcome
(`blocked`, `quarantined` or `judge_softened`) as its action and the
compliance event's id as its object id. Its object carries `name` (filter,
detector and App), `outcome`, `topic`, `filter_id`, `filter_name`, `app_id`,
`app_name`, `event_type`, `severity`, `detector` (or `detectors` for a judge
softening), `kinds`, `roles`, `tool_names`, `max_score`, `action` (what the
traffic saw), `reason_code`, `exception_ids`, `request_id`,
`compliance_event_id`, `timestamp`, `link` and `url`, and on a judge softening
`judge` (`verdict`, `reason`, `model`, `prompt_version`, `coverage`,
`softened_from`, `softened_to`). No flagged text. Only AI Studio raises
`guardrail.outcome.*`.

A spend anomaly event arrives with object type `spend_anomaly`, the topic's
suffix (`opened`, `escalated`, `status_changed` or `resolved`) as its action,
the anomaly's id as its object id and the administrator who changed its
status, if any, as the actor. Its object is the event's whole payload; see
[Spend anomaly events](./spend-anomaly-events.md#webhooks) for the fields.
Only AI Studio raises `cost.anomaly.*`.

A budget alert (`budget.team.*` or `budget.project.*`) arrives with object type
`group` for a team or `project`, the topic's last part (`threshold`,
`member_threshold` or `over_allocated`) as its action, and the team's or
project's id as its object id. The actor is set only for
`budget.project.over_allocated`: the user who made the change. Its object is
the event's whole payload:

- Every alert: `team_id` and `team_name`, or `project_id` and `project_name`,
  and `timestamp`.
- `threshold`: the `threshold` in percent, `spent`, `budget`, `period_start` and
  `period_end`. A team's also has `enforcement`; a project's has `hard_block`
  and `period`.
- `member_threshold`: `app_id`, `app_name`, `user_id`, `user_name`, the
  `threshold` in percent, `spent`, `allocation`, `period_start` and `period_end`.
- `over_allocated`: `allocated` and `budget`. A project's also has `user_id`.

An alert on the budget of a user or agent type (`budget.identity.threshold`) has
the `budget_id`, the `scope` (`user` or `agent_type`), the `key` (the user's or
agent type's id), the `name`, the `threshold` in percent, `spent`, `budget`, the
`mode`, `period`, `period_start`, `period_end` and `timestamp`. It never has an
email address. [It can repeat](./budgeting.md#alerts) if no administrator
receives notifications.

`budget.sync`, which AI Studio sends to its Microgateways, is internal. No
webhook gets it, not even one for `*` or `budget.*`.

On a guardrail alert or outcome event, `link` is the Compliance page's path that opens the event
(`/admin/compliance?event=<id>`); `url` is the same link in full, built from
`SITE_URL`, and is left out when `SITE_URL` is not set. The Slack preset adds
an **Open in AI Studio** link to it, so anyone who sees the message can click
through to the event (they still sign in and need permission to read
compliance).

## Payloads

Choose a preset or write a template:

- **standard** – a full envelope: event id, type, timestamps, the object
  (with secrets redacted), the actor and delivery metadata. For a guardrail
  alert whose filter opts in with **include_excerpt**, the object carries
  `excerpts`, the alert's masked excerpts of the flagged text. That is the
  one place flagged text can leave AI Studio in a webhook, and only with the
  standard preset or a custom template that reads it.
- **slack** – a Slack incoming-webhook message that says who, what, where
  and when:
  - For a guardrail alert or outcome: the App; the detector, the kinds of
    finding (labels such as `injection` or `pii.email`), the score, the
    action and any judge verdict; and the filter, the request id and the
    compliance event. It never includes the flagged text or the request's
    content, not even the masked excerpts an alert can carry. It links to
    the event in AI Studio, where reading it needs permission.
  - For a budget alert: the project or team, the member and their App if it is
    about an allocation, the threshold, what was spent of which amount, and the
    period. An over-allocation says what the allocations add up to and the
    budget instead. When `SITE_URL` is set, it links to the project or team.
  - For a change to an object: the user who made it, the change, and the
    object. When `SITE_URL` is set, it links to the object's page (except
    for a deleted object).
- **minimal** – identifiers only. For a budget alert it also has `budget`: whose
  budget it is, the limit, and the threshold and what was spent, or what is
  `allocated`.
- **custom** – a Go `text/template` that must render to JSON. Use
  **Preview** in the editor to render it against a sample event.

**Preview** renders a sample event for one of the target's own topics: the
first one, or the one you pick under **Preview topic** when the target has
several. A guardrail topic gets a sample guardrail alert or outcome,
shaped like a real one and with its **Open in AI Studio** link. A budget topic
gets a sample budget alert. A wildcard gets a sample of a matching topic.

Example custom template:

```
{
  "text": {{ jsonStr (printf "%s %s: %s" (title .ObjectType) .Action (default "-" (get .Object "name"))) }},
  "event_id": {{ jsonStr .Event.ID }},
  "object": {{ toJson .Object }}
}
```

A template can use `.Summary`, the words the Slack preset is built from:
`.Summary.Title`, `.Summary.Who`, `.Summary.What`, `.Summary.Where` and
`.Summary.Link`. In a Slack message, pass names and other free text through
`slackEscape`, which escapes `&`, `<` and `>`, so a name cannot add a link or
an `@channel` mention.

For a budget alert, a template can use `.Budget`, which has the same names for
teams, projects and members: `.Budget.threshold`, `.Budget.spent` and
`.Budget.limit` (the budget, or the member's allocation), or
`.Budget.allocated` and `.Budget.limit` for `over_allocated`. It also has the
id and name of the team or project and, for `member_threshold`, of the member and
their App. It is empty for other events.

A template can use `.StudioLink`: the AI Studio page the event links to, set
only for guardrail alerts and outcome events (topics only AI Studio raises)
and only when it is an `http(s)` URL, so no other event's fields become a
link. For example, in a Slack message:

```
{{ with .StudioLink }}<{{ . }}|Open in AI Studio>{{ end }}
```

Secret-bearing fields (`api_key`, `password`, `token`, `authorization`, ...)
are replaced with `[REDACTED]` before the event is stored and before any
template sees it; add your own key fragments with `WEBHOOKS_REDACT_KEYS`. URLs in any string value, whatever its key, also lose their user and
password and the values of credential-looking query parameters
(`?api_key=`, `?token=`, `?sig=`, ...), which become `REDACTED`.

## Verifying deliveries

Each request carries:

```
X-Webhook-Id            delivery id (same on every retry)
X-Webhook-Event-Id      event id (same across replays)
X-Webhook-Topic         topic
X-Webhook-Timestamp     unix seconds
X-Webhook-Attempt       attempt number
X-Webhook-Signature     v1=<hex HMAC-SHA256(secret, timestamp + "." + body)>
```

Verify by recomputing the HMAC over `timestamp + "." + rawBody` with the
target's signing secret and comparing it, in constant time, with each
comma-separated entry in the header (two entries are sent during a secret
rotation). Reject timestamps older than a few minutes. Return any 2xx status
to acknowledge.

Retries use exponential backoff with jitter (defaults: 10 attempts starting
at 5 s, capped at 1 h); `Retry-After` is honoured. `408`, `425`, `429` and
`5xx` responses and network errors are retried; other `4xx` and `3xx`
responses dead-letter the delivery immediately. Receivers should deduplicate
on `X-Webhook-Event-Id` if they need exactly-once processing.

## The delivery log

Governance → Webhooks → **Deliveries** lists every delivery with its status
(`queued`, `in_flight`, `retrying`, `succeeded`, `dead_lettered`,
`cancelled`), attempt count and last error. Filter by target, topic, status,
kind, date and free text (a delivery or event id, or part of the target URL,
topic or last error; free-text searches cover the last 30 days unless you
set a start date); expand a row to see every attempt (status code,
latency, response snippet), the exact payload that was sent and the redacted
event. Dead letters can be replayed one at a time or in bulk; queued and
retrying deliveries can be cancelled. Export the filtered log as CSV or JSON
(up to 50,000 rows).

Retention: succeeded and cancelled deliveries are kept for
`WEBHOOKS_RETENTION_DAYS` (14), dead letters for
`WEBHOOKS_DEAD_LETTER_RETENTION_DAYS` (30).

## Operations

- **Multiple Studio nodes**: every node ingests the events it emits and
  delivers from the shared database; set `WEBHOOKS_WORKER_ENABLED=false` on
  nodes that should only manage targets. SQLite deployments are single-node.
- **Health**: `GET /api/v1/webhooks/status` reports bus connectivity, queue
  depth, retrying, in-flight and dead-lettered counts and `dropped_events`
  (events this node could not persist), and `require_different_approver`
  (whether a target's submitter is refused as its approver). The Webhooks
  page shows the health fields as a health pill and warning banners, and uses
  `require_different_approver` to disable Approve for the submitter.
- **Secrets at rest**: `TYK_AI_SECRET_KEY` is required; custom header
  values and signing secrets are encrypted with it, and the feature refuses
  to start without it (the Webhooks page explains why).
- **Audit**: dead letters are recorded in the audit trail as `SYSTEM`
  actions; set `WEBHOOKS_AUDIT_DELIVERIES=true` to record successes too.

See `features/Webhooks.md` in the repository for the full configuration
reference and design notes.
