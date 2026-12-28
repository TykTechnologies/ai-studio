# Spend Anomaly Events and Notifications

When [spend anomaly detection](./spend-anomalies.md) opens, escalates,
changes or resolves an anomaly, AI Studio raises an event and notifies the
people concerned. Plugins can subscribe to the events, and Enterprise
webhooks deliver them to your own systems.

Detection must be on: it is by default, unless `SPEND_ANOMALIES_ENABLED=false`
(see [Configuration](./configuration.md)).

## Topics

| Topic | Raised when |
|---|---|
| `cost.anomaly.opened` | An anomaly is opened for a scope. |
| `cost.anomaly.escalated` | An open anomaly's excess reaches twice what was last alerted, or a breach within 24 hours of a resolve reopens the anomaly. |
| `cost.anomaly.status_changed` | An administrator or owner acknowledges the anomaly or marks it expected, or a mute covers its scope. |
| `cost.anomaly.resolved` | The anomaly resolves: three in-band windows in a row, and not while its day is over the daily band (`back_in_band`), an early signal whose day ends in band (`projection_not_met`), by hand (`manual`), its App or Team deleted (`scope_removed`), or a Team anomaly after the license lapses (`edition_changed`). |

An early signal that its completed day confirms becomes the daily anomaly
without a new event. A breach of another granularity or metric while an
anomaly is open raises nothing.

Only AI Studio raises `cost.anomaly.*`. A plugin's publish on these topics is
refused, on AI Studio and on an edge, and the control plane drops any copy an
edge sends. The events are local to AI Studio: gateway plugins do not receive
them.

### Delivery

Each event is written in the same database transaction as the change to the
anomaly, then published by the leader replica in order. With several
replicas, the event is published once and relayed to the others, so a plugin
or subscriber on every replica receives it. Delivery is at least once: if a
replica stops while publishing, the next leader can publish the same event
again. Deduplicate on `event_id`, which is the same on every copy.

## Payload

Every topic carries the same JSON object, version 1. Its schema is
[`cost_anomaly_v1.json`](/schemas/cost_anomaly_v1.json), a copy of the one
AI Studio validates against. A change that could break a consumer raises
`schema_version`. The payload never carries prompt or response content or
credentials.

```json
{
  "schema_version": 1,
  "event_id": "01938f6e-6a3c-7c1e-9a35-2f1d6c0e4b7a",
  "anomaly_id": 42,
  "topic": "cost.anomaly.opened",
  "occurred_at": "2026-03-10T14:05:12Z",
  "type": "hourly",
  "status": "open",
  "scope": { "type": "app", "id": 7, "name": "Support bot", "external_id": "app-support" },
  "window": { "granularity": "hour", "start": "2026-03-10T13:00:00Z", "end": "2026-03-10T14:00:00Z", "early_signal": false },
  "metric": "cost",
  "currency": "USD",
  "expected": 2.1,
  "band_upper": 3.4,
  "actual": 12.5,
  "deviation_pct": 495.2,
  "new_activity": false,
  "excess": 10.4,
  "severity": "high",
  "confidence": "normal",
  "driver": "volume",
  "contributors": [
    { "dimension": "model", "value": "gpt-4o", "expected": 1.2, "actual": 10.8 }
  ],
  "related_scopes": [
    { "type": "llm", "id": 3, "name": "OpenAI" },
    { "type": "org", "id": 0, "name": "Organization" }
  ],
  "budget": { "has_budget": true, "limit": 500, "pct_used": 61.5 },
  "edition": "enterprise",
  "url": "https://studio.example.com/admin/spend-anomalies/42"
}
```

| Field | Meaning |
|---|---|
| `event_id` | Unique per event; the same on every replica's copy. |
| `anomaly_id` | The anomaly. Its events share it. |
| `occurred_at` | When the change was made. |
| `type` | `hourly`, `daily`, `early_signal` or `new_spender`. |
| `status` | `open`, `acknowledged`, `expected` or `resolved`, after the change. |
| `resolve_reason` | On `cost.anomaly.resolved`: `back_in_band`, `projection_not_met`, `manual`, `scope_removed` or `edition_changed`. |
| `scope` | `app`, `team` (Enterprise), `llm` or `org` (id `0`), with the name and external ID at evaluation time. |
| `window` | The evaluated UTC window. `early_signal` marks a day projected before it ended. |
| `metric`, `currency` | `cost` amounts are in `currency` units; `tokens` and `requests` amounts are counts. |
| `expected`, `band_upper`, `actual` | The baseline, the upper edge of the expected range, and the window's amount (so far, for an early signal). |
| `projected` | An early signal's projected day total; absent otherwise. |
| `deviation_pct` | How far `actual` is above `expected`, in percent; `null` when the scope was idle before (`new_activity`). |
| `excess` | `actual` minus `expected` (never negative). |
| `severity`, `confidence` | `medium`, `high` or `critical`; `low` confidence means a short history. |
| `driver` | What moved most against the baseline: `volume` (requests), `size` (tokens per request), `mix` (cost per token), or empty. |
| `contributors` | Up to three dimension values with the largest excess. Empty when detection did not break the anomaly down (many scopes broke out at once). The project and the agent type that AI Studio shows after them are not in the event. For the dimension `on_behalf_of`, `verification` says how the user was established: `verified`, or `declared`, `asserted` or `none` when any of the user's calls in the window was not verified. It is absent when that is not known. |
| `related_scopes` | Parent scopes this anomaly explains (their own anomalies are not raised). |
| `budget` | The scope's budget and how much of it is used, when it has one. |
| `change` | On `status_changed`, and on a resolve made by hand: `action` (`acknowledged`, `expected`, `resolved` or `muted`), `actor_id` (`0` for the system), `reason`, and the mute's `starts_at` and `ends_at`. |
| `edition` | `community` or `enterprise`. |
| `url` | The anomaly's admin page, built from `SITE_URL`; empty when `SITE_URL` is not a valid absolute URL. |

## Subscribing from a plugin

A Studio plugin subscribes to each topic it wants, once its session is
ready. Decode the fields you need and check `schema_version`. This is the
handler of the example plugin
[`examples/plugins/studio/cost-anomaly-subscriber`](https://github.com/TykTechnologies/ai-studio/tree/main/examples/plugins/studio/cost-anomaly-subscriber),
which stores a summary of each new anomaly in plugin KV:

```go
const topicOpened = "cost.anomaly.opened"

func (p *CostAnomalySubscriber) OnSessionReady(ctx plugin_sdk.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.services = ctx.Services
	id, err := ctx.Services.Events().Subscribe(topicOpened, p.handleOpened)
	if err != nil {
		log.Printf("cost-anomaly-subscriber: subscribe to %s: %v", topicOpened, err)
		return
	}
	p.subID = id
}

func (p *CostAnomalySubscriber) handleOpened(ev plugin_sdk.Event) {
	var a anomalyEvent
	if err := json.Unmarshal(ev.Payload, &a); err != nil {
		log.Printf("cost-anomaly-subscriber: bad payload for event %s: %v", ev.ID, err)
		return
	}
	if a.SchemaVersion != schemaVersion {
		log.Printf("cost-anomaly-subscriber: skipping event %s with schema_version %d (want %d)", a.EventID, a.SchemaVersion, schemaVersion)
		return
	}
	// ... store the summary under "anomaly/"+a.EventID
}
```

The plugin declares the `studio_ui` hook, with no UI, so AI Studio starts
it at startup; a plugin that is only started when first used would miss
events. Subscribing needs no service scope. The example's KV writes need
`kv.readwrite`. See the [Service API](./plugins-service-api.md#event-service)
for the event service.

## Notifications

AI Studio notifies on `cost.anomaly.opened`, `escalated` and `resolved`, not
on status changes. Recipients:

- every administrator with notifications enabled;
- the scope's owners: for an App, its owner and the owners of its Team; for
  a Team, the Team's owners (see [Groups](./groups.md)). A deleted App or
  Team has none; the administrators are still told.

Each person is told once per event, and not about a change they made
themselves. Administrators' notifications link to the admin page; owners'
link to **Spend anomalies** in the portal, where they see only their own
scopes and can acknowledge.

Notifications appear in the app, and by email when SMTP is configured and the
user has email delivery on. A deployment can replace the body template,
`templates/spend_anomaly.tmpl`.

To keep a mass event from flooding anyone, each person gets at most **10**
anomaly notifications per UTC hour. After that, one **More spend anomalies**
notification for the hour counts the rest ("N more spend anomalies since
14:00 UTC") and links to the list.

`SPEND_ANOMALIES_NOTIFICATIONS=false` turns notifications off; events are
still raised for plugins and webhooks.

## Webhooks

:::note Enterprise Edition
Webhooks are an Enterprise Edition feature.
:::

The four topics are in the webhook target editor's topic list. Subscribe to
all of them with `cost.anomaly.*`. A delivery maps the event as follows:

| Envelope field | Value |
|---|---|
| `object_type` | `spend_anomaly` |
| `action` | The topic's suffix: `opened`, `escalated`, `status_changed` or `resolved` |
| `object_id` | `anomaly_id` |
| `actor_user_id` | `change.actor_id`, or `0` |
| `object` | The whole payload, as above |

With the **standard** preset:

```json
{
  "id": "01938f8a-...",
  "type": "cost.anomaly.status_changed",
  "created_at": "2026-03-10T15:20:03Z",
  "data": {
    "object_type": "spend_anomaly",
    "action": "status_changed",
    "object_id": 42,
    "actor_user_id": 5,
    "timestamp": "2026-03-10T15:20:03Z",
    "object": {
      "schema_version": 1,
      "event_id": "01938f8a-...",
      "anomaly_id": 42,
      "topic": "cost.anomaly.status_changed",
      "status": "acknowledged",
      "change": { "action": "acknowledged", "actor_id": 5, "reason": "batch job" },
      "...": "the rest of the payload"
    }
  },
  "delivery": { "id": "...", "attempt": 1, "target": "Ops alerts" },
  "studio": { "edition": "enterprise", "version": "2.4.0" }
}
```

The envelope's `id` is the payload's `event_id`, and an event is stored once
by that ID, so relayed copies are not delivered twice. `data.timestamp` is
when the webhook service received the event; the
change's own time is `object.occurred_at`.

The **minimal** preset sends the identifiers only. The **slack** preset
sends a generic message ("Spend Anomaly opened", the actor, and "Spend
Anomaly #42"), without the scope, severity or amounts. For those, use a
custom template, which reads the payload's fields from `.Object`:

```
{
  "text": {{ jsonStr (printf "Spend anomaly %s: %s %s, severity %s" .Action (get .Object "scope.type") (get .Object "scope.name") (get .Object "severity")) }},
  "url": {{ jsonStr (get .Object "url") }}
}
```

which renders, for example:

```json
{
  "text": "Spend anomaly opened: app Support bot, severity high",
  "url": "https://studio.example.com/admin/spend-anomalies/42"
}
```
