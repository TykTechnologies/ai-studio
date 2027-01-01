---
section: new
group: Console and management API
---
### Integrity alerts and agent traces link to each other (Enterprise)

An integrity alert now opens the trace at the model call with which a session got the changed tool or file, and says why if there is no trace. The details of that call link back to the alert (TAS-156). You need `agent-integrity` read and `traces` read.

Someone with both permissions can connect a pseudonym in a trace to a user. See [Integrity alerts in a trace](docs/site/docs/agent-traces-and-coding-sessions.md#integrity-alerts-in-a-trace) and [Privacy](docs/site/docs/agent-traces-and-coding-sessions.md#privacy).
