---
section: new
group: Console and management API
---
### See tool rule decisions in the agent trace (Enterprise)

An agent trace can now show where your tool rules denied a call or made the agent ask, at the step, the turn or the session it belongs to (TAS-156). Decisions appear only once the `tyk-ai` hook runs on the developer's machine. How exact that is depends on the agent. It needs `tool-decisions` read as well as `traces` read.

Someone with both permissions can connect a pseudonym in a trace to a named user. See [Tool decisions in a trace](docs/site/docs/agent-traces-and-coding-sessions.md#tool-decisions-in-a-trace) and [Privacy](docs/site/docs/agent-traces-and-coding-sessions.md#privacy).
