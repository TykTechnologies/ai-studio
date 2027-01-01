---
section: new
group: Console and management API
---
### See what a tool result cost, at its step in the agent trace (Enterprise)

The details of a tool step in an agent trace now show what the tool's result cost in context: in the call that first sent it, and in all later calls that sent it again (TAS-156). If that is not known, the page says why. It needs the context ledger, and `analytics` read as well as `traces` read. See [Context cost of a tool step](docs/site/docs/agent-traces-and-coding-sessions.md#context-cost-of-a-tool-step).
