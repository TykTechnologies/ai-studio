# Cost Anomaly Subscriber

An AI Studio plugin that reacts to spend anomalies. It subscribes to
`cost.anomaly.opened`, logs each new anomaly and stores a summary in plugin
KV under `anomaly/<event_id>`. Replace the KV write in `handleOpened` with
your own reaction: page an on-call rota, open a ticket, post to a channel.

Spend anomaly detection must be on: it is by default, unless `SPEND_ANOMALIES_ENABLED=false`.

## Build and install

```bash
cd server
go build -o cost-anomaly-subscriber
```

Add it as a plugin with the command `file:///path/to/cost-anomaly-subscriber`
and approve its `kv.readwrite` scope. It declares the `studio_ui` hook, with
no UI, so AI Studio starts it at startup.

## The events

| Topic | Raised when |
|-------|-------------|
| `cost.anomaly.opened` | An anomaly is opened |
| `cost.anomaly.escalated` | An open anomaly gets worse, or a recently resolved one reopens |
| `cost.anomaly.status_changed` | An admin acknowledges it, marks it expected or mutes its scope |
| `cost.anomaly.resolved` | It resolves |

The payload is JSON with a `schema_version` (1); a breaking change raises it.
The plugin decodes only the fields it uses and skips other versions.

Plugins may subscribe to `cost.anomaly.*` but cannot publish it: only AI
Studio raises these events.

With several AI Studio replicas, the plugin on every replica receives each
event. Deduplicate on `event_id` (the same on every copy) when the reaction
must happen once; this plugin writes the same KV key from every copy.
